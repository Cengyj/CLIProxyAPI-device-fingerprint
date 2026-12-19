package executor

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const codexRolloutModel = "gpt-5.6-terra"

type codexRolloutProbe struct {
	manager *cliproxyauth.Manager
	bodies  chan []byte
	calls   atomic.Int32
}

func newCodexRolloutProbe(t *testing.T, ws bool) *codexRolloutProbe {
	t.Helper()
	cfg, err := config.ParseConfigBytes([]byte(`proxy-url: direct
oauth:
  providers:
    codex:
      header-defaults:
        user-agent: "  rollout-oauth/1.0  "
`))
	if err != nil {
		t.Fatal(err)
	}
	p := &codexRolloutProbe{manager: cliproxyauth.NewManager(nil, nil, nil), bodies: make(chan []byte, 1)}
	receive := func(body []byte, headers http.Header) []string {
		p.calls.Add(1)
		if strings.EqualFold(headers.Get("Upgrade"), "websocket") != ws {
			t.Error("unexpected Codex transport")
		}
		if headers.Get("Authorization") != "Bearer test-rollout-token" {
			t.Error("unexpected Codex OAuth credential")
		}
		if ua, origin := headers.Get("User-Agent"), headers.Get("Originator"); ua != "rollout-oauth/1.0" || origin != codexOriginator {
			t.Errorf("User-Agent = %q, Originator = %q", ua, origin)
		}
		key := ojson.GetBytesNoCopy(body, "prompt_cache_key")
		if key.Exists() && key.Type != ojson.String {
			t.Errorf("unexpected prompt_cache_key type %v", key.Type)
		}
		if ws {
			if headers.Get("session_id") != key.Str || headers.Get("Conversation_id") != key.Str || ojson.GetBytesNoCopy(body, "type").Str != "response.create" {
				t.Error("inconsistent WebSocket handshake and frame")
			}
		} else if got := headers.Get("Session-Id"); got != key.String() {
			t.Errorf("Session-Id = %q, prompt_cache_key = %q", got, key.String())
		}
		select {
		case p.bodies <- body:
		default:
			t.Error("unexpected extra Codex request")
		}
		return []string{
			codexCreatedEvent, codexOutputAddedEvent,
			`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello"}`,
			codexCompletedEventBody,
		}
	}
	var upgrades atomic.Int32
	server := newCodexCacheServer(t, false, func(http.Header) { upgrades.Add(1) }, receive)
	t.Cleanup(func() {
		if (ws && upgrades.Load() != p.calls.Load()) || (!ws && upgrades.Load() != 0) {
			t.Errorf("unexpected upgrades=%d for %d requests (WebSocket=%t)", upgrades.Load(), p.calls.Load(), ws)
		}
	})
	auth := &cliproxyauth.Auth{
		ID: t.Name(), Provider: "codex", Status: cliproxyauth.StatusActive, ProxyURL: "direct",
		Attributes: map[string]string{"auth_kind": cliproxyauth.AuthKindOAuth, "base_url": server.URL},
		Metadata:   map[string]any{"access_token": "test-rollout-token"},
	}
	p.manager.SetConfig(cfg)
	if ws {
		auth.Attributes["websockets"] = "true"
		auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "true"
		p.manager.RegisterExecutor(NewCodexAutoExecutor(cfg))
	} else {
		p.manager.RegisterExecutor(NewCodexExecutor(cfg))
	}
	if _, errRegister := p.manager.Register(t.Context(), auth); errRegister != nil {
		t.Fatal(errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: codexRolloutModel}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
	return p
}

func (p *codexRolloutProbe) execute(t *testing.T, opts cliproxyexecutor.Options, message string) string {
	t.Helper()
	doc := ojson.NewDocString(`{"messages":[{"role":"user"}],"max_tokens":64}`)
	path, textPath, terminal := "messages.0.content", "content.0.text", "message_stop"
	switch opts.SourceFormat {
	case sdktranslator.FormatOpenAI:
		textPath, terminal = "choices.0.message.content", `"finish_reason":"stop"`
	case sdktranslator.FormatOpenAIResponse:
		doc = ojson.NewDocString(`{}`)
		path, textPath, terminal = "input", "output.0.content.0.text", "response.completed"
	}
	for name, value := range map[string]any{"model": codexRolloutModel, "stream": opts.Stream, path: message} {
		if err := doc.Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	// Let the real Manager enrich the unmodified client payload and select OAuth.
	req := cliproxyexecutor.Request{Model: codexRolloutModel, Payload: doc.Bytes()}
	ctx := t.Context()
	if opts.WebsocketCallerScope != nil {
		// Downstream WebSocket sends raw Responses events. Messages and Chat
		// keep their HTTP response dialect while using WebSocket upstream.
		if opts.SourceFormat == sdktranslator.FormatOpenAIResponse {
			ctx = cliproxyexecutor.WithDownstreamWebsocket(ctx)
		}
		ctx = usage.WithCapturedIdentity(ctx, "test-frontend", "test")
		usage.SetCapturedAPIKey(ctx, "test-metering")
	}
	if opts.Stream {
		result, err := p.manager.ExecuteStream(ctx, []string{"codex"}, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		output, errDrain := drainChunks(result)
		if errDrain != nil || !strings.Contains(output, "hello") || !strings.Contains(output, terminal) {
			t.Fatalf("incomplete translated stream: %q, err = %v", output, errDrain)
		}
	} else {
		response, err := p.manager.Execute(ctx, []string{"codex"}, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := ojson.GetBytes(response.Payload, textPath).String(); got != "hello" {
			t.Fatalf("translated response text = %q, want hello", got)
		}
	}
	select {
	case body := <-p.bodies:
		root := ojson.ParseBytes(body)
		if got := root.Get(`input.#(role=="user").content.0.text`).String(); got != message || !root.Get("stream").Bool() || root.Get("model").String() != codexRolloutModel {
			t.Fatalf("incorrect Codex translation for %q: %s", message, body)
		}
		return root.Get("prompt_cache_key").String()
	default:
		t.Fatal("missing Codex upstream request")
		return ""
	}
}

func TestCodexRolloutManagerProbe(t *testing.T) {
	runCodexRolloutMatrix(t, false)
}

func TestCodexHeaderCacheManagerWebsocket(t *testing.T) {
	runCodexRolloutMatrix(t, true)
}

func runCodexRolloutMatrix(t *testing.T, ws bool) {
	t.Helper()
	probe := newCodexRolloutProbe(t, ws)
	turns := []struct {
		caller, session, parent, agent string
		stream                         bool
		want                           string
	}{
		{"A", "S1", "", "", false, "K1"},
		{"A", "S1", "", "", true, "K1"},
		{"B", "S1", "", "", false, "K2"},
		{"A", "S2", "", "", true, "K3"},
		{"A", "S1", "P1", "Agent-A", false, "K4"},
		{"A", "S1", "P1", "Agent-A", true, "K4"},
		{"A", "S1", "P1", "Agent-B", false, "K5"},
		{"A", "S1", "P2", "Agent-A", true, "K6"},
	}
	// A given session source and caller have the same identity across all three protocols.
	keys, owners := map[string]string{}, map[string]string{}
	for _, format := range []sdktranslator.Format{sdktranslator.FormatClaude, sdktranslator.FormatOpenAI, sdktranslator.FormatOpenAIResponse} {
		for _, header := range []string{"X-Session-ID", "X-Session-Affinity"} {
			t.Run(format.String()+"/"+header, func(t *testing.T) {
				before := probe.calls.Load()
				prefix := "header:"
				if header == "X-Session-Affinity" {
					prefix = "affinity:"
				}
				for i, turn := range turns {
					headers := http.Header{"User-Agent": {"rollout-client"}, "Originator": {"rollout-client"}}
					headers.Set(header, turn.session)
					if turn.parent != "" {
						headers.Set("X-Parent-Session-ID", turn.parent)
						headers.Set("X-Agent-Id", turn.agent)
					}
					opts := cliproxyexecutor.Options{
						SourceFormat: format, Headers: headers, Stream: turn.stream,
						Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: session.CallerScope(turn.caller)},
					}
					if ws {
						// The frontend identity survives Home supplying a shared metering key.
						scope := session.CallerScope(turn.caller)
						opts.WebsocketCallerScope = &scope
						opts.Metadata[cliproxyexecutor.CallerScopeMetadataKey] = session.CallerScope("test-metering")
					}
					got := probe.execute(t, opts, fmt.Sprintf("turn-%d", i+1))
					if _, err := uuid.Parse(got); err != nil {
						t.Fatalf("turn %d: invalid cache UUID %q", i+1, got)
					}
					kind := "header-session-v1"
					parts := []string{session.CallerScope(turn.caller), prefix + turn.session}
					if turn.parent != "" {
						kind = "header-subagent-v1"
						parts = append(parts, prefix+turn.parent, turn.agent)
					}
					want := uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api\x00codex\x00"+kind+"\x00"+strings.Join(parts, "\x00"))).String()
					if got != want {
						t.Fatalf("turn %d: cache key %q, want frontend identity %q", i+1, got, want)
					}
					identity := header + "/" + turn.want
					if previous := keys[identity]; previous != "" && previous != got {
						t.Fatalf("turn %d: %s changed from %q to %q", i+1, identity, previous, got)
					}
					if owner := owners[got]; owner != "" && owner != identity {
						t.Fatalf("turn %d: %s and %s share cache key %q", i+1, identity, owner, got)
					}
					keys[identity], owners[got] = got, identity
				}
				if n := probe.calls.Load() - before; n != 8 {
					t.Fatalf("upstream calls = %d, want 8", n)
				}
				t.Logf("4 Execute + 4 ExecuteStream, 8 upstream calls, K1–K6 distinct, K1 and K4 reused, K1=%s K4=%s", keys[header+"/K1"], keys[header+"/K4"])
			})
		}
	}
	if n := probe.calls.Load(); n != 48 || len(owners) != 12 {
		t.Fatalf("upstream calls = %d, distinct identities = %d, want 48 and 12", n, len(owners))
	}
	t.Logf("upstream calls = %d, distinct identities across protocols = %d, collisions = 0", probe.calls.Load(), len(owners))
}

func TestCodexHeaderCacheManagerInterceptor(t *testing.T) {
	probe := newCodexRolloutProbe(t, false)
	opts := cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Session-Id": {"new"}},
		Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: session.CallerScope("A")},
	}
	want := probe.execute(t, opts, "reference")
	opts.Headers.Set("X-Session-ID", "old")
	old := probe.execute(t, opts, "original")
	if want == "" || old == "" || old == want {
		t.Fatalf("invalid reference keys: new = %q, old = %q", want, old)
	}
	for _, replace := range []bool{false, true} {
		opts.RequestAfterAuthInterceptor = func(_ context.Context, in cliproxyexecutor.RequestAfterAuthInterceptRequest) cliproxyexecutor.RequestAfterAuthInterceptResponse {
			if in.Metadata[cliproxyexecutor.CanonicalSessionIDMetadataKey] != "header:old" {
				t.Error("expected the original session to be enriched before interception")
			}
			if replace {
				return cliproxyexecutor.RequestAfterAuthInterceptResponse{Headers: http.Header{"X-Session-Id": {"new"}}}
			}
			return cliproxyexecutor.RequestAfterAuthInterceptResponse{ClearHeaders: []string{"X-Session-ID"}}
		}
		got := probe.execute(t, opts, "intercepted")
		if (!replace && got != "") || (replace && got != want) {
			t.Errorf("replace = %t: cache key = %q, old = %q, new = %q", replace, got, old, want)
		}
		if opts.Headers.Get("X-Session-ID") != "old" {
			t.Error("interception mutated the caller's headers")
		}
	}
}

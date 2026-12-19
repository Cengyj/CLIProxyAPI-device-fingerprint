package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type codexCacheTransmission struct {
	headers http.Header
	body    []byte
}

// Record upgrade attempts separately: a rejected handshake sends no business frame.
func newCodexCacheUpstream(t *testing.T, reject bool) (*cliproxyauth.Auth, <-chan http.Header, <-chan codexCacheTransmission) {
	t.Helper()
	handshakes := make(chan http.Header, 4)
	requests := make(chan codexCacheTransmission, 4)
	server := newCodexCacheServer(t, reject, func(h http.Header) {
		handshakes <- h.Clone()
	}, func(body []byte, h http.Header) []string {
		requests <- codexCacheTransmission{h.Clone(), body}
		frames := standardCodexWSFrames("cache-transport-ok")
		model := ojson.GetBytesNoCopy(body, "model").Str
		for _, i := range []int{0, len(frames) - 1} {
			event := ojson.NewDocString(frames[i])
			if helps.SetStringIfDifferentDoc(event, "response.model", model) {
				frames[i] = event.String()
			}
		}
		return frames
	})
	auth := codexOAuthTestAuth(server.URL)
	auth.ID, auth.ProxyURL = t.Name(), "direct"
	auth.Attributes["websockets"] = "true"
	auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "true"
	return auth, handshakes, requests
}

// Keep the peer open until the executor closes it, including on reused connections.
func newCodexCacheServer(t *testing.T, reject bool, onUpgrade func(http.Header), receive func([]byte, http.Header) []string) *httptest.Server {
	t.Helper()
	var sockets sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" || (!websocket.IsWebSocketUpgrade(r) && r.Method != http.MethodPost) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if !websocket.IsWebSocketUpgrade(r) {
			body, errRead := io.ReadAll(r.Body)
			if errRead != nil {
				t.Error(errRead)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, frame := range receive(body, r.Header) {
				if _, errWrite := fmt.Fprintf(w, "data: %s\n\n", frame); errWrite != nil {
					t.Error(errWrite)
					return
				}
			}
			return
		}
		onUpgrade(r.Header)
		if reject {
			http.Error(w, "upgrade rejected", http.StatusUpgradeRequired)
			return
		}
		sockets.Add(1)
		defer sockets.Done()
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if errClose := conn.Close(); errClose != nil {
				t.Error(errClose)
			}
		}()
		for {
			kind, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			if kind != websocket.TextMessage {
				t.Errorf("websocket message type = %d, want text", kind)
			}
			for _, frame := range receive(body, r.Header) {
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(frame)); errWrite != nil {
					t.Error(errWrite)
					return
				}
			}
		}
	}))
	t.Cleanup(func() {
		server.Close()
		sockets.Wait()
	})
	return server
}

func runCodexCacheTurn(t *testing.T, ctx context.Context, exec *CodexAutoExecutor, auth *cliproxyauth.Auth, opts core.Options, payload string, requests <-chan codexCacheTransmission) codexCacheTransmission {
	t.Helper()
	req := core.Request{Payload: []byte(payload)}
	req.Model = ojson.GetBytesNoCopy(req.Payload, "model").String()
	var output bytes.Buffer
	if opts.Stream {
		result, err := exec.ExecuteStream(ctx, auth, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
			output.Write(chunk.Payload)
		}
	} else {
		result, err := exec.Execute(ctx, auth, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		output.Write(result.Payload)
	}
	if !bytes.Contains(output.Bytes(), []byte("cache-transport-ok")) || len(requests) != 1 {
		t.Fatalf("stream=%t, business requests=%d, response=%s", opts.Stream, len(requests), output.Bytes())
	}
	return <-requests
}

func TestCodexHeaderCacheWebsocketTransport(t *testing.T) {
	for _, tc := range []struct {
		name                                          string
		downstreamWS, native, lite, reject, filterKey bool
	}{
		{name: "http_to_websocket"},
		{name: "websocket", downstreamWS: true},
		{name: "native_codex", downstreamWS: true, native: true, lite: true},
		{name: "native_responses_lite", downstreamWS: true, lite: true},
		{name: "426_fallback", reject: true},
		{name: "426_filtered", reject: true, filterKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, handshakes, requests := newCodexCacheUpstream(t, tc.reject)
			cfg := &config.Config{CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: "  cache-probe/1  "}}
			models := []config.PayloadModelRule{{Name: "*"}}
			cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "service_tier": "priority"}}}
			filter := []string{"instructions"}
			wantAgent := "cache-probe/1"
			if tc.filterKey {
				filter = append(filter, "prompt_cache_key")
				cfg.CodexHeaderDefaults.UserAgent = ""
				wantAgent = codexUserAgent
			}
			cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: filter}}
			exec := NewCodexAutoExecutor(cfg)
			ctx := t.Context()
			if tc.downstreamWS {
				ctx = core.WithDownstreamWebsocket(ctx)
			}
			scope := session.CallerScope("transport-caller")
			opts := core.Options{
				SourceFormat: sdktranslator.FormatOpenAIResponse,
				Metadata:     map[string]any{core.CallerScopeMetadataKey: scope},
				Headers:      http.Header{"User-Agent": {"client"}, "X-Session-Affinity": {"thread"}},
			}
			if tc.filterKey {
				opts.Headers.Del("User-Agent")
			}
			inferred := uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api\x00codex\x00header-session-v1\x00"+scope+"\x00affinity:thread")).String()
			want := inferred
			wantSession, wantConversation := want, want
			if tc.lite || tc.filterKey {
				want, wantSession, wantConversation = "", "", ""
			}
			if tc.lite {
				opts.Headers.Set(codexResponsesLiteHeader, "true")
			}
			if tc.native {
				opts.SourceFormat = sdktranslator.FormatCodex
				opts.Headers.Set("Session-Id", "native-id")
				wantSession = "native-id"
			}
			for _, stream := range []bool{false, true} {
				opts.Stream = stream
				payload := fmt.Sprintf(`{"model":"gpt-6.3-astra","instructions":"remove me","input":[{"role":"user","content":"turn %t"}]}`, stream)
				before := helps.PayloadConfigEvaluationCount()
				got := runCodexCacheTurn(t, ctx, exec, auth, opts, payload, requests)
				wantDocuments := int64(1)
				if tc.reject {
					// The finalized handshake candidate sends no frame. HTTP builds
					// its own document from the original input, with different rules.
					wantDocuments++
				}
				evaluations := helps.PayloadConfigEvaluationCount() - before
				if evaluations != wantDocuments {
					t.Errorf("payload evaluations=%d for %d business documents", evaluations, wantDocuments)
				}
				if tc.reject {
					t.Logf("stream=%t: handshake attempts=%d, payload evaluations=%d, HTTP sends=1, WebSocket frames=0", stream, len(handshakes), evaluations)
				}
				if len(handshakes) != 1 {
					t.Fatalf("stream=%t: got %d upgrades, want 1", stream, len(handshakes))
				}
				hs := <-handshakes
				if hs.Get("OpenAI-Beta") != codexResponsesWebsocketBetaHeaderValue || (hs.Get(codexResponsesLiteHeader) == "true") != tc.lite {
					t.Errorf("unexpected handshake beta=%q lite=%q", hs.Get("OpenAI-Beta"), hs.Get(codexResponsesLiteHeader))
				}
				for _, h := range []http.Header{hs, got.headers} {
					if h.Get("User-Agent") != wantAgent || h.Get("Originator") != codexOriginator || h.Get(codexRoutingHintHeader) != "model=gpt-6.3-astra;tier=priority" {
						t.Errorf("unexpected user-agent=%q originator=%q hint=%q", h.Get("User-Agent"), h.Get("Originator"), h.Get(codexRoutingHintHeader))
					}
				}
				if tc.filterKey {
					// The default Mac OS user agent still needs its own handshake session.
					fallback := hs.Get("Session_id")
					if _, errParse := uuid.Parse(fallback); errParse != nil || fallback == inferred || hs.Get("Conversation_id") != "" {
						t.Errorf("filtered cache key retained or invalid protocol fallback: session=%q conversation=%q", fallback, hs.Get("Conversation_id"))
					}
				} else if hs.Get("Session_id") != wantSession || hs.Get("Conversation_id") != wantConversation {
					t.Errorf("websocket session=%q conversation=%q, want %q and %q", hs.Get("Session_id"), hs.Get("Conversation_id"), wantSession, wantConversation)
				}
				body := ojson.GetBytesNoCopy(got.body, "@this")
				key := body.Get("prompt_cache_key")
				if key.Exists() != (want != "") || key.String() != want || body.Get("audit").Raw != `["once"]` || body.Get("instructions").Exists() {
					t.Fatalf("stream=%t: want key %q and a single payload pass, got %s", stream, want, got.body)
				}
				if tc.reject {
					if got.headers.Get("Session-Id") != want || got.headers.Get("Upgrade") != "" || got.headers.Get("OpenAI-Beta") != "" || body.Get("type").Exists() {
						t.Errorf("invalid HTTP fallback: session=%q body=%s", got.headers.Get("Session-Id"), got.body)
					}
				} else if body.Get("type").String() != "response.create" {
					t.Errorf("expected websocket create, got %s", got.body)
				}
			}
		})
	}
}

func TestCodexHeaderCacheWebsocketReloadAndContinuation(t *testing.T) {
	auth, handshakes, requests := newCodexCacheUpstream(t, false)
	newExecutor := func(agent string) *CodexAutoExecutor {
		cfg, err := config.ParseConfigBytes([]byte("oauth: {providers: {codex: {header-defaults: {user-agent: " + agent + "}}}}"))
		if err != nil {
			t.Fatal(err)
		}
		return NewCodexAutoExecutor(cfg)
	}
	ctx := core.WithDownstreamWebsocket(t.Context())
	opts := core.Options{
		SourceFormat: sdktranslator.FormatOpenAIResponse,
		Headers:      http.Header{"X-Session-Id": {"generic"}},
		Metadata:     map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: "caller"},
	}
	want := helps.ProviderSessionUUID("codex", opts.Metadata)
	const initial = `{"model":"gpt-6.3-astra","input":[{"role":"user","content":"first"}]}`
	const followup = `{"model":"gpt-6.3-astra","previous_response_id":"resp_ws_1","prompt_cache_key":"turn-key","input":[{"role":"user","content":"next"}]}`
	first := newExecutor("before-update")
	t.Cleanup(func() { first.CloseExecutionSession(t.Name()) })
	httpAuth := auth.Clone()
	httpAuth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "false"
	checkFresh := func(exec *CodexAutoExecutor, agent string) {
		t.Helper()
		httpTurn := runCodexCacheTurn(t, t.Context(), exec, httpAuth, opts, initial, requests)
		if len(handshakes) != 0 || httpTurn.headers.Get("User-Agent") != agent || httpTurn.headers.Get("Session-Id") != want || ojson.GetBytesNoCopy(httpTurn.body, "prompt_cache_key").Str != want {
			t.Fatalf("HTTP user-agent=%q session=%q, want %q and %q, body=%s", httpTurn.headers.Get("User-Agent"), httpTurn.headers.Get("Session-Id"), agent, want, httpTurn.body)
		}
		got := runCodexCacheTurn(t, ctx, exec, auth, opts, initial, requests)
		if len(handshakes) != 1 {
			t.Fatalf("new handshakes = %d, want 1", len(handshakes))
		}
		hs := <-handshakes
		if hs.Get("User-Agent") != agent || hs.Get("Session_id") != want || hs.Get("Conversation_id") != want || ojson.GetBytesNoCopy(got.body, "prompt_cache_key").String() != want {
			t.Fatalf("new handshake agent=%q session=%q conversation=%q, want %q and %q, frame=%s", hs.Get("User-Agent"), hs.Get("Session_id"), hs.Get("Conversation_id"), agent, want, got.body)
		}
	}
	checkFresh(first, "before-update")
	reloaded := newExecutor("after-update")
	opts.Stream = true
	got := runCodexCacheTurn(t, core.WithRequiredUpstreamWebsocket(ctx), reloaded, auth, opts, followup, requests)
	if len(handshakes) != 0 || got.headers.Get("User-Agent") != "before-update" || ojson.GetBytesNoCopy(got.body, "previous_response_id").String() != "resp_ws_1" || ojson.GetBytesNoCopy(got.body, "prompt_cache_key").String() != "turn-key" {
		t.Fatalf("continuation changed connection or lost current identity: upgrades=%d frame=%s", len(handshakes), got.body)
	}
	reloaded.CloseExecutionSession(t.Name())
	checkFresh(reloaded, "after-update")
}

func TestCodexHeaderCacheModelOverride(t *testing.T) {
	const ua = "codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)"
	const payload = `{"model":"gpt-5.6-luna","input":"test"}`
	auth, handshakes, requests := newCodexCacheUpstream(t, false)
	exec := NewCodexAutoExecutor(&config.Config{CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: "oauth-test"}})
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Session-Id": {"thread"}},
		Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}}
	for _, transport := range []string{"http", "ws", "native-ws"} {
		auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "false"
		ctx := t.Context()
		if transport != "http" {
			ctx = core.WithDownstreamWebsocket(ctx)
		}
		if transport == "native-ws" {
			opts.Headers.Set(codexResponsesLiteHeader, "true")
			opts.Headers.Set("Session-Id", "native")
		}
		for _, stream := range []bool{false, true} {
			opts.Stream = stream
			got := runCodexCacheTurn(t, ctx, exec, auth, opts, payload, requests)
			if (len(handshakes) == 1) != (transport != "http") {
				t.Fatalf("unexpected number of upgrades for %s: %d", transport, len(handshakes))
			}
			if transport != "http" {
				<-handshakes
			}
			if h := got.headers; h.Get("User-Agent") != ua || h.Get("Originator") != "codex-tui" {
				t.Errorf("%s stream=%t: model override lost: UA=%q originator=%q", transport, stream, h.Get("User-Agent"), h.Get("Originator"))
			}
			key := ojson.GetBytesNoCopy(got.body, "prompt_cache_key")
			id := codexSessionHeaderValue(got.headers)
			if transport == "native-ws" {
				if key.Exists() || id != "native" {
					t.Errorf("native session changed: key=%s session=%q", key.Raw, id)
				}
			} else if key.Str == "" || key.Str != id {
				t.Errorf("model replaced cache binding: key=%s session=%q", key.Raw, id)
			}
		}
	}
}

func TestCodexHeaderCacheImageIsolation(t *testing.T) {
	calls := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if ojson.GetBytesNoCopy(body, "prompt_cache_key").Exists() || codexSessionHeaderValue(r.Header) != "" {
			t.Error("generic session was promoted on an image request")
		}
		if ojson.GetBytesNoCopy(body, "audit").Raw != `["once"]` || r.UserAgent() != "image-test/1" {
			t.Errorf("image payload rules or OAuth header changed: agent=%q body=%s", r.UserAgent(), body)
		}
		calls <- r.URL.Path
		output := "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\",\"output_format\":\"png\"}]}}\n\n"
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Path == codexDirectImagesGenerations {
			if ojson.GetBytesNoCopy(body, "stream").Bool() {
				output = "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n\n"
			} else {
				w.Header().Set("Content-Type", "application/json")
				output = `{"data":[{"b64_json":"AA=="}]}`
			}
		}
		if _, errWrite := io.WriteString(w, output); errWrite != nil {
			t.Error(errWrite)
		}
	}))
	t.Cleanup(server.Close)
	auth := codexOAuthTestAuth(server.URL)
	auth.ProxyURL = "direct"
	cfg := &config.Config{CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: "image-test/1"}}
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
	exec := NewCodexExecutor(cfg)
	for _, tc := range []struct{ model, path string }{{"gpt-image-2", codexDirectImagesGenerations}, {"custom-image", "/responses"}} {
		for _, stream := range []bool{false, true} {
			req := core.Request{Model: tc.model, Payload: []byte(`{"model":"` + tc.model + `","prompt":"a cat"}`)}
			opts := codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
			opts.Metadata[core.CallerScopeMetadataKey] = "scope"
			opts.Headers = http.Header{"X-Session-Id": {"thread"}}
			var output string
			if stream {
				result, err := exec.ExecuteStream(t.Context(), auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				var errDrain error
				if output, errDrain = drainChunks(result); errDrain != nil {
					t.Fatal(errDrain)
				}
			} else {
				result, err := exec.Execute(t.Context(), auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				output = string(result.Payload)
			}
			if len(calls) != 1 || <-calls != tc.path || !strings.Contains(output, "AA==") {
				t.Fatalf("unexpected %s image response (stream=%t): %s", tc.path, stream, output)
			}
		}
	}
}

func TestCodexHeaderCacheCompactFinalModel(t *testing.T) {
	const ua = "codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)"
	const model = "gpt-5.6-luna"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		doc := ojson.ParseBytes(raw)
		if r.URL.Path != "/responses/compact" || doc.Get("model").Str != model || doc.Get("audit").Raw != `["once"]` || doc.Get("prompt_cache_key").Str != "compact-client" || r.Header.Get("Session-Id") != "compact-client" {
			t.Errorf("invalid Compact request: path=%s body=%s", r.URL.Path, raw)
		}
		if r.UserAgent() != ua || r.Header.Get("Originator") != "codex-tui" || r.Header.Get(codexRoutingHintHeader) != "model="+model+";tier=priority" {
			t.Errorf("final model %q got user-agent=%q originator=%q hint=%q", model, r.UserAgent(), r.Header.Get("Originator"), r.Header.Get(codexRoutingHintHeader))
		}
		w.Header().Set("Content-Type", "application/json")
		if _, errWrite := io.WriteString(w, `{"id":"cmp_1","object":"response.compaction","output":[]}`); errWrite != nil {
			t.Error(errWrite)
		}
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: "configured-ua"}}
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}},
		Params: map[string]any{"model": model, "service_tier": "priority", "audit.-1": "once"}}}
	req := core.Request{Model: "gpt-6.3-astra", Payload: []byte(`{"model":"gpt-6.3-astra","prompt_cache_key":"compact-client","input":"hello"}`)}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Alt: "responses/compact"}
	result, err := NewCodexExecutor(cfg).Execute(t.Context(), codexOAuthTestAuth(server.URL), req, opts)
	if err != nil || ojson.GetBytesNoCopy(result.Payload, "id").Str != "cmp_1" {
		t.Fatalf("Compact result = %s, err = %v", result.Payload, err)
	}
}

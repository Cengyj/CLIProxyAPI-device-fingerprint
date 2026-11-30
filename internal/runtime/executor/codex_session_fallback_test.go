package executor

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexSessionCompressionReceiver(t *testing.T) {
	server, captured := fingerprintHTTPServer(t, true)
	destination, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		mapped := req.Clone(req.Context())
		mapped.URL.Scheme, mapped.URL.Host, mapped.Host = destination.Scheme, destination.Host, destination.Host
		return http.DefaultTransport.RoundTrip(mapped)
	})
	ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", transport)
	cfg := codexCompressionConfig()
	cfg.Codex.DeviceFingerprintMode = "session"
	cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata.x-codex-window-id"}}}
	auth := fingerprintHTTPAuth("https://chatgpt.com/backend-api/codex")
	auth.Metadata["plan_type"] = "plus"
	headers := http.Header{"Session-Id": {"header-root"}, "X-Codex-Turn-Metadata": {`{"session_id":"header-turn"}`}, "X-Client-Request-Id": {"fallback-request"}}
	opts := core.Options{Headers: headers, Metadata: map[string]any{core.CallerScopeMetadataKey: "synthetic-caller"}, SourceFormat: sdktranslator.FormatOpenAIResponse}
	doc := ojson.NewDocString(`{"model":"gpt-5.4","input":"","prompt_cache_key":"cache-original","client_metadata":{"session_id":"flat-root","x-codex-turn-metadata":"{\"session_id\":\"body-turn\",\"exact\":900719925474099312345}"}}`)
	_ = doc.Set("input", strings.Repeat("compressible ", 1000))
	fingerprintRunHTTP(t, ctx, NewCodexExecutor(cfg), auth, core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}, opts, false)
	first, second := <-captured, <-captured
	if !bytes.Equal(first.body, second.body) || first.headers.Get("Content-Encoding") != "zstd" || second.headers.Get("Content-Encoding") != "" {
		t.Fatal("expected identical final JSON after zstd rejection")
	}
	for _, attempt := range []fingerprintHTTPCapture{first, second} {
		bodyTurn := ojson.GetBytes(attempt.body, "client_metadata.x-codex-turn-metadata").String()
		headerTurn := attempt.headers.Get("X-Codex-Turn-Metadata")
		t.Logf("path=%s encoding=%q request=%q bodyTurn=%s headerTurn=%s", attempt.path, attempt.headers.Get("Content-Encoding"), attempt.headers.Get("X-Client-Request-Id"), bodyTurn, headerTurn)
		if attempt.headers.Get("X-Client-Request-Id") != attempt.headers.Get("Thread-Id") || attempt.headers.Get("Thread-Id") == "" || ojson.GetBytes(attempt.body, "client_metadata.turn_id").Str != ojson.Get(bodyTurn, "turn_id").Str || ojson.GetBytes(attempt.body, "client_metadata.x-codex-window-id").Exists() || ojson.Get(bodyTurn, "exact").Raw != "900719925474099312345" {
			t.Error("request identity, filter or precise integer changed")
		}
		for _, field := range []string{"session_id", "thread_id", "turn_id", "turn_started_at_unix_ms"} {
			if key := ojson.Get(bodyTurn, field); !key.Exists() || key.Raw != ojson.Get(headerTurn, field).Raw {
				t.Errorf("receiver field %s differs or missing", field)
			}
		}
	}
	if first.headers.Get("X-Codex-Turn-Metadata") != second.headers.Get("X-Codex-Turn-Metadata") {
		t.Fatal("fallback changed turn header")
	}
}

// The interceptor replaces both OriginalRequest and the headers passed to each
// selected executor. Identity must still refer to the call that entered CPA.
func TestCodexSessionReselectionUsesOriginalTurn(t *testing.T) {
	for _, nextMode := range []string{"session", "full", "off"} {
		t.Run(nextMode, func(t *testing.T) {
			captured := make(chan fingerprintHTTPCapture, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				captured <- fingerprintHTTPCapture{body, r.Header.Clone(), r.URL.Path}
				if r.Header.Get("Chatgpt-Account-Id") == "account-a" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+codexCompletedEventBody+"\n\n")
			}))
			defer server.Close()
			model := "session-reselection-" + nextMode
			manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}}
			manager.SetConfig(cfg)
			manager.SetRetryConfig(1, 0, 2)
			manager.RegisterExecutor(NewCodexExecutor(cfg))
			for index, account := range []string{"account-a", "account-b"} {
				auth := fingerprintHTTPAuth(server.URL)
				auth.ID = t.Name() + "/" + account
				auth.Status = cliproxyauth.StatusActive
				auth.Metadata["account_id"] = account
				auth.Metadata["plan_type"] = "plus"
				auth.Metadata["codex_installation_id"] = fingerprintOperatorID
				if index == 1 {
					auth.Metadata["codex_device_fingerprint"] = nextMode
				}
				if _, err := manager.Register(t.Context(), auth); err != nil {
					t.Fatal(err)
				}
				registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model, Type: "codex", Object: "model", OwnedBy: "openai"}})
				t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
			}
			req := core.Request{Model: model, Payload: []byte(`{"input":"original","prompt_cache_key":"original-root","client_metadata":{"session_id":"original-root","x-codex-turn-metadata":"{\"turn_id\":\"original-turn\"}"}}`)}
			opts := core.Options{OriginalRequest: req.Payload, SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"original-header"}, "X-Codex-Turn-Metadata": {`{}`}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "authenticated-scope"}, RequestAfterAuthInterceptor: func(context.Context, core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
				return core.RequestAfterAuthInterceptResponse{Headers: http.Header{"Session-Id": {"intercepted-header"}}, Body: []byte(`{"input":"replacement","prompt_cache_key":"original-root","client_metadata":{"session_id":"intercepted-root","x-codex-turn-metadata":"{\"turn_id\":\"intercepted-turn\"}"}}`)}
			}}
			if _, err := manager.Execute(t.Context(), []string{"codex"}, req, opts); err != nil {
				t.Fatal(err)
			}
			if len(captured) != 2 {
				t.Fatalf("receiver attempts=%d", len(captured))
			}
			first, second := <-captured, <-captured
			if first.headers.Get("Chatgpt-Account-Id") != "account-a" || second.headers.Get("Chatgpt-Account-Id") != "account-b" {
				t.Fatal("unexpected credential sequence")
			}
			bodyTurn := func(attempt fingerprintHTTPCapture) ojson.Result {
				return ojson.Parse(ojson.GetBytes(attempt.body, "client_metadata.x-codex-turn-metadata").String())
			}
			a, b := bodyTurn(first), bodyTurn(second)
			t.Logf("first=%s second=%s", a.Raw, b.Raw)
			outbound, err := uuid.Parse(a.Get("turn_id").Str)
			if err != nil || outbound.Version() != 7 || ojson.GetBytes(first.body, "prompt_cache_key").Str != a.Get("session_id").Str || first.headers.Get("X-Client-Request-Id") != a.Get("thread_id").Str || a.Get("turn_started_at_unix_ms").Int() <= 0 {
				t.Fatal("first attempt did not publish a fresh logical turn")
			}
			if nextMode == "off" {
				if ojson.GetBytes(second.body, "prompt_cache_key").Str != "original-root" || second.headers.Get("X-Client-Request-Id") != "" || b.Get("turn_id").String() != "intercepted-turn" || b.Get("turn_started_at_unix_ms").Exists() || second.headers.Get("X-Codex-Installation-Id") != "" {
					t.Fatal("off attempt inherited fingerprint fields")
				}
				return
			}
			if ojson.GetBytes(second.body, "prompt_cache_key").Str != b.Get("session_id").Str || second.headers.Get("X-Client-Request-Id") != b.Get("thread_id").Str || a.Get("installation_id").String() != fingerprintOperatorID || b.Get("installation_id").String() != fingerprintOperatorID || a.Get("session_id").Str == b.Get("session_id").Str || a.Get("thread_id").Str == b.Get("thread_id").Str || a.Get("turn_id").Str != b.Get("turn_id").Str || a.Get("turn_started_at_unix_ms").Raw != b.Get("turn_started_at_unix_ms").Raw {
				t.Fatal("credential selection did not separate send identity from logical turn")
			}
		})
	}
}

func TestCodexSessionChatRootIgnoresCacheAndRequestID(t *testing.T) {
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAI, Headers: http.Header{"X-Client-Request-Id": {"one-request"}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "chat-caller"}}
	root := func(raw string) helps.CodexSessionRoot {
		return codexFrameLogicalTurn(t.Context(), core.Request{Payload: []byte(raw)}, opts).Root
	}
	parent := root(`{"session_id":"initial","prompt_cache_key":"cache"}`)
	if parent != root(`{"session_id":"child","parent_session_id":"initial","prompt_cache_key":"other"}`) || parent == root(`{"session_id":"separate","prompt_cache_key":"cache"}`) {
		t.Fatal("explicit chat roots did not follow original session hierarchy")
	}
	if root(`{"prompt_cache_key":"cache"}`) == root(`{"prompt_cache_key":"cache"}`) {
		t.Fatal("cache or request id joined two anonymous calls")
	}
}

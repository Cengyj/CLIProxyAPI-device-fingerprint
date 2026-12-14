package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func isolationAuth(base string) *cliproxyauth.Auth {
	a := fingerprintExecutorAuth(base)
	delete(a.Metadata["codex_fingerprint"].(map[string]any), "identity_profile")
	return a
}

func isolationCaller(t *testing.T, caller string) context.Context {
	t.Helper()
	g, _ := gin.CreateTestContext(httptest.NewRecorder())
	g.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	g.Set("userApiKey", caller)
	return context.WithValue(t.Context(), "gin", g)
}

// These assertions target independent capability relations. They also run
// against the frozen previous source through the lab overlay reproduction.
func TestCodexFingerprintIsolationCapabilities(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			captures := make(chan fingerprintRequestCapture, 1)
			server := fingerprintCaptureServer(t, captures)
			defer server.Close()
			cfg := fingerprintWebsocketConfig(mode)
			exec := NewCodexExecutor(cfg)
			auth := isolationAuth(server.URL)
			body := []byte(`{"model":"gpt-6-astra","input":[],"prompt_cache_key":"shared-cache","client_metadata":{"session_id":"source-s","thread_id":"source-t","window_id":"source-t:0","turn_id":"source-u","x-client-request-id":"source-r","x-codex-turn-metadata":"{\"thread_id\":\"source-t\",\"custom\":9007199254740993}","custom":9007199254740993},"custom":{"session_id":"business"}}`)
			headers := http.Header{"Session-Id": {"source-s"}, "Thread-Id": {"source-t"}, "X-Client-Request-Id": {"source-r"}, "X-Codex-Window-Id": {"source-t:0"}}
			send := func(ctx context.Context, a *cliproxyauth.Auth, input []byte) fingerprintRequestCapture {
				t.Helper()
				_, err := exec.Execute(ctx, a, core.Request{Model: "gpt-6-astra", Payload: input}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers, OriginalRequest: input})
				if err != nil {
					t.Fatal(err)
				}
				return <-captures
			}
			a := send(isolationCaller(t, "caller-a"), auth, body)
			b := send(isolationCaller(t, "caller-b"), auth, body)
			repeat := send(isolationCaller(t, "caller-a"), auth, body)
			cache := func(c fingerprintRequestCapture) string { return ojson.GetBytes(c.body, "prompt_cache_key").String() }
			if cache(a) == "shared-cache" || cache(a) == cache(b) || cache(a) != cache(repeat) {
				t.Fatal("explicit cache lacks stable caller isolation")
			}
			if a.headers.Get("Conversation_id") == "" || a.headers.Get("Conversation_id") == b.headers.Get("Conversation_id") || a.headers.Get("Conversation_id") != repeat.headers.Get("Conversation_id") {
				t.Fatal("HTTP association lacks stable caller isolation")
			}
			other := auth.Clone()
			other.ID = "second-account"
			other.Metadata["account_id"] = "other-account"
			account := send(isolationCaller(t, "caller-a"), other, body)
			if cache(account) == cache(a) {
				t.Fatal("same input and seed crossed account namespace")
			}
			thread := func(c fingerprintRequestCapture) string {
				return ojson.GetBytes(c.body, "client_metadata.thread_id").String()
			}
			if mode != config.CodexFingerprintFull && thread(a) == thread(b) {
				t.Fatal("distinct callers merged their source thread")
			}
			if mode == config.CodexFingerprintFull && thread(a) != thread(b) {
				t.Fatal("full did not retain declared credential convergence")
			}
			if mode == config.CodexFingerprintDevice && (a.headers.Get("Session-Id") != "" || a.headers.Get("Thread-Id") != "" || a.headers.Get("X-Client-Request-Id") != "") {
				t.Fatal("ordinary HTTP kept legacy identity carriers")
			}
			for _, c := range []fingerprintRequestCapture{a, b, repeat, account} {
				if ojson.GetBytes(c.body, "client_metadata.custom").Raw != "9007199254740993" || ojson.Get(ojson.GetBytes(c.body, "client_metadata.x-codex-turn-metadata").String(), "custom").Raw != "9007199254740993" || ojson.GetBytes(c.body, "custom.session_id").String() != "business" {
					t.Fatal("identity projection changed unrelated business tokens")
				}
				if ojson.GetBytes(c.body, "client_metadata.window_id").String() != thread(c)+":0" {
					t.Fatal("window/thread relation differs")
				}
			}
			operation := &core.CodexFingerprintOperation{}
			ctx := core.WithCodexFingerprintOperation(isolationCaller(t, "caller-a"), operation)
			first, retry := send(ctx, auth, body), send(ctx, auth, body)
			if mode != config.CodexFingerprintDevice && ojson.GetBytes(first.body, "client_metadata.turn_id").String() != ojson.GetBytes(retry.body, "client_metadata.turn_id").String() {
				t.Fatal("same operation retry changed turn")
			}
		})
	}
}

func TestCodexFingerprintIsolationNoSourceAndFinalRules(t *testing.T) {
	captures := make(chan fingerprintRequestCapture, 1)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		cfg := fingerprintWebsocketConfig(mode)
		a := isolationAuth(server.URL)
		exec := NewCodexExecutor(cfg)
		body := []byte(`{"model":"gpt-6-astra","input":[],"client_metadata":{"session_id":null,"thread_id":17}}`)
		if _, err := exec.Execute(isolationCaller(t, "a"), a, core.Request{Model: "gpt-6-astra", Payload: body}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body}); err != nil {
			t.Fatal(err)
		}
		got := <-captures
		if mode == config.CodexFingerprintDevice {
			if ojson.GetBytes(got.body, "client_metadata.session_id").Type != ojson.Null || ojson.GetBytes(got.body, "client_metadata.thread_id").Raw != "17" || ojson.GetBytes(got.body, "client_metadata.turn_id").Exists() {
				t.Fatal("device invented source identity")
			}
		}
	}
}

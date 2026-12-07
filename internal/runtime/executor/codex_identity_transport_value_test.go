package executor

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityOpaqueTransportActualSends(t *testing.T) {
	const expected = "codex-opaque-31b838fa4d28c46c663d232227f7bc1044f93d328a3b27526d36fe6f04de4690"
	const completed = `{"type":"response.completed","response":{"id":"opaque-complete","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`
	for _, protocol := range []string{"http", "sse", "compact", "ws", "ws_stream"} {
		for _, final := range []string{"normal", "override", "delete"} {
			t.Run(protocol+"/"+final, func(t *testing.T) {
				captures := make(chan codexIdentityIntegrationCapture, 2)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if websocket.IsWebSocketUpgrade(r) {
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close opaque identity fixture: %v", errClose)
							}
						}()
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captures <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone(), path: r.URL.Path}
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(completed)); errWrite != nil {
							t.Error(errWrite)
						}
						return
					}
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						return
					}
					captures <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
					if strings.HasSuffix(r.URL.Path, "/compact") {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, ojson.Get(completed, "response").Raw)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprint(w, "data: "+completed+"\n\n")
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				if final != "normal" {
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{
						"prompt_cache_key": "configured\ncache", "client_metadata.session_id": "configured\nsession", "audit.-1": "once",
					}}}
					if final == "delete" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"prompt_cache_key", "client_metadata.thread_id"}}}
					}
				}
				var exec coreauth.ProviderExecutor = NewCodexExecutor(cfg)
				if strings.HasPrefix(protocol, "ws") {
					wsExec := NewCodexWebsocketsExecutor(cfg)
					wsExec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer wsExec.CloseExecutionSession(t.Name())
					exec = wsExec
				}
				auth := codexIdentityIntegrationAuth(server.URL)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
					Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				if protocol == "compact" {
					opts.Alt = "responses/compact"
				}
				raw := []byte(`{"model":"gpt-5.4","input":"legal JSON identity","prompt_cache_key":"a\u001fb","client_metadata":{"session_id":"a\u001fb","thread_id":"a\u001fb","x-codex-window-id":"a\u001fb","x-codex-turn-metadata":"{\"session_id\":\"a\\u001fb\",\"turn_id\":\"unchanged\",\"turn_started_at_unix_ms\":9007199254740993}"}}`)
				output := codexIdentityIntegrationRun(t, exec, t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts, protocol == "sse" || protocol == "ws_stream")
				if !bytes.Contains(output, []byte(`"completed"`)) {
					t.Fatalf("client lost terminal: %s", output)
				}
				captured := <-captures
				for _, name := range []string{"Session_id", "Conversation_id"} {
					if got := captured.headers.Get(name); got != expected {
						t.Errorf("actual %s=%q, want %q", name, got, expected)
					}
				}
				cache := ojson.GetBytes(captured.body, "prompt_cache_key")
				session := ojson.GetBytes(captured.body, "client_metadata.session_id").String()
				thread := ojson.GetBytes(captured.body, "client_metadata.thread_id")
				if final == "normal" && (cache.String() != expected || session != expected || thread.String() != expected) {
					t.Fatalf("opaque mapping differs between header and body carriers: %s", captured.body)
				}
				if final != "normal" {
					if session != "configured\nsession" || ojson.GetBytes(captured.body, "audit").Raw != `["once"]` {
						t.Fatalf("final configured identity or exactly-once rule changed: %s", captured.body)
					}
					if final == "override" && cache.String() != "configured\ncache" || final == "delete" && (cache.Exists() || thread.Exists()) {
						t.Fatalf("final cache or identity deletion did not remain final: %s", captured.body)
					}
				}
				inner := ojson.Parse(ojson.GetBytes(captured.body, "client_metadata.x-codex-turn-metadata").String())
				if inner.Get("session_id").String() != expected || inner.Get("turn_id").String() != "unchanged" || inner.Get("turn_started_at_unix_ms").Raw != "9007199254740993" {
					t.Fatalf("embedded identity or preserved turn/time changed: %s", inner.Raw)
				}
				t.Logf("protocol=%s header_cache=%s body=%s terminal=%s", protocol, captured.headers.Get("Session_id"), captured.body, output)
			})
		}
	}
}

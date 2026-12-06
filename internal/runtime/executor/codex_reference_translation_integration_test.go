package executor

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Literal vectors come from the reference Chat/Claude translators. Capture at
// the receiver checks late preparation and the final user payload barrier too.
func TestCodexReferenceTranslationActualSends(t *testing.T) {
	for _, route := range []string{"http", "sse", "ws", "ws_stream"} {
		for _, scope := range []string{"default", "off", "device", "credential_on", "credential_off", "api_key", "siwc", "siwc_oauth"} {
			for _, format := range []sdktranslator.Format{sdktranslator.FormatOpenAI, sdktranslator.FormatClaude, sdktranslator.FormatOpenAIResponse} {
				for _, rule := range []string{"builtin", "override", "filter"} {
					t.Run(fmt.Sprintf("%s/%s/%s/%s", route, scope, format, rule), func(t *testing.T) {
						ws := strings.HasPrefix(route, "ws")
						captured := make(chan []byte, 1)
						const terminal = `{"type":"response.completed","response":{"id":"translation-vector","status":"completed","output":[]}}`
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if ws {
								conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
								if err != nil {
									t.Error(err)
									return
								}
								defer func() { _ = conn.Close() }()
								_, raw, errRead := conn.ReadMessage()
								if errRead != nil {
									t.Error(errRead)
									return
								}
								captured <- raw
								_ = conn.WriteMessage(websocket.TextMessage, []byte(terminal))
								return
							}
							raw, errRead := io.ReadAll(r.Body)
							if errRead != nil {
								t.Error(errRead)
								return
							}
							captured <- raw
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: "+terminal+"\n\n")
						}))
						defer server.Close()
						cfg, auth := codexIdentityIntegrationConfig(), codexIdentityIntegrationAuth(server.URL)
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
						switch scope {
						case "default":
							cfg.Codex.IdentityConvergence.Mode = ""
						case "off":
							cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
						case "credential_on":
							cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
							auth.Metadata[config.CodexConvergenceMetadataKey] = "device"
						case "credential_off":
							auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
						case "api_key":
							auth.Attributes["api_key"] = "synthetic-key"
						case "siwc", "siwc_oauth":
							auth.Metadata["use_siwc"] = true
							auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc", "client_id": "oaiapp_fixture"}
						}
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						if rule == "override" {
							cfg.Payload.Override[0].Params["reasoning.summary"] = "detailed"
						}
						if rule == "filter" {
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"reasoning.summary"}}}
						}
						body := `{"input":[{"role":"user","content":"hello"}]}`
						if format == sdktranslator.FormatOpenAI {
							body = `{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_own","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_own","content":"ok"}]}`
						} else if format == sdktranslator.FormatClaude {
							body = `{"messages":[{"role":"user","content":"hello"}]}`
						}
						opts := core.Options{SourceFormat: format, Headers: make(http.Header)}
						if scope == "siwc_oauth" {
							opts.Headers.Set("User-Agent", "codex_cli_rs/0.155.0")
						}
						var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
						if ws {
							exec = NewCodexWebsocketsExecutor(cfg)
						}
						codexIdentityIntegrationRun(t, exec, t.Context(), auth, core.Request{Model: "gpt-reference-translation-test", Payload: []byte(body)}, opts, route == "sse" || route == "ws_stream")
						wire := ojson.ParseBytes(<-captured)
						enabled := scope == "device" || scope == "credential_on" || scope == "siwc_oauth"
						want := ""
						if enabled && format != sdktranslator.FormatOpenAIResponse {
							want = `"auto"`
						}
						if rule == "override" {
							want = `"detailed"`
						}
						if rule == "filter" {
							want = ""
						}
						if got := wire.Get("reasoning.summary"); got.Raw != want || got.Exists() != (want != "") {
							t.Errorf("summary=%s, want %s; body=%s", got.Raw, want, wire.Raw)
						}
						if got := wire.Get("audit").Raw; got != `["once"]` {
							t.Errorf("final rules applied incorrectly: %s", wire.Raw)
						}
						if format == sdktranslator.FormatOpenAI {
							emptyMessages, calls, outputs := 0, 0, 0
							for _, item := range wire.Get("input").Array() {
								if item.Get("type").String() == "message" && item.Get("role").String() == "assistant" && item.Get("content").Raw == "[]" {
									emptyMessages++
								}
								if item.Get("type").String() == "function_call" && item.Get("call_id").String() == "call_own" {
									calls++
								}
								if item.Get("type").String() == "function_call_output" && item.Get("call_id").String() == "call_own" && item.Get("output").String() == "ok" {
									outputs++
								}
							}
							wantEmpty := 0
							if enabled {
								wantEmpty = 1
							}
							if emptyMessages != wantEmpty || calls != 1 || outputs != 1 {
								t.Errorf("message/call/output=%d/%d/%d; body=%s", emptyMessages, calls, outputs, wire.Raw)
							}
						}
					})
				}
			}
		}
	}
}

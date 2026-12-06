package executor

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Capture the real HTTP payload after the new 0.7 history passes. A later
// sanitizer would erase the final data URLs or restore a deleted input, while
// a repeated finalizer would append a second audit marker.
func TestCodexReference070HistoryPayloadBarrierActualSends(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, format := range []sdktranslator.Format{sdktranslator.FormatOpenAI, sdktranslator.FormatOpenAIResponse} {
			for _, stream := range []bool{false, true} {
				for _, rule := range []string{"builtin", "override", "filter"} {
					t.Run(fmt.Sprintf("%s/%s/stream=%t/%s", mode, format, stream, rule), func(t *testing.T) {
						assistantPixels := "data:image/png;base64," + strings.Repeat("A", 400)
						toolPixels := "data:image/png;base64," + strings.Repeat("B", 400)
						finalPixels := "data:image/png;base64," + strings.Repeat("C", 400)
						const upload = "https://example.invalid/user-upload.png"
						input := ojson.NewDocString(`{"input":[{"role":"assistant","content":""},{"type":"function_call","call_id":"owned-history-call","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"owned-history-call","output":[{"type":"input_text","text":""},{"type":"input_image","image_url":"https://example.invalid/user-upload.png"}]},{"role":"user","content":"continue"}],"client_metadata":{"session_id":"history-client-session","turn_id":"caller-turn","turn_started_at_unix_ms":1796160000123}}`)
						assistantPath := "input.0.content"
						if format == sdktranslator.FormatOpenAI {
							input = ojson.NewDocString(`{"messages":[{"role":"assistant","content":"","tool_calls":[{"id":"owned-history-call","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"owned-history-call","content":[{"type":"text","text":""},{"type":"image_url","image_url":{"url":"https://example.invalid/user-upload.png"}}]},{"role":"user","content":"continue"}],"client_metadata":{"session_id":"history-client-session","turn_id":"caller-turn","turn_started_at_unix_ms":1796160000123}}`)
							assistantPath = "input.0.content.0.text"
							if errSet := input.Set("messages.0.content", assistantPixels); errSet != nil {
								t.Fatal(errSet)
							}
							if errSet := input.Set("messages.1.content.0.text", toolPixels); errSet != nil {
								t.Fatal(errSet)
							}
						} else {
							if errSet := input.Set("input.0.content", assistantPixels); errSet != nil {
								t.Fatal(errSet)
							}
							if errSet := input.Set("input.2.output.0.text", toolPixels); errSet != nil {
								t.Fatal(errSet)
							}
						}
						payload := input.Bytes()
						original := bytes.Clone(payload)
						var sends atomic.Int32
						captured := make(chan []byte, 1)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							sends.Add(1)
							raw, errRead := io.ReadAll(r.Body)
							if errRead != nil {
								t.Error(errRead)
								w.WriteHeader(http.StatusBadRequest)
								return
							}
							captured <- raw
							w.Header().Set("Content-Type", "text/event-stream")
							if _, errWrite := io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"history-final\",\"status\":\"completed\",\"output\":[]}}\n\n"); errWrite != nil {
								t.Error(errWrite)
							}
						}))
						defer server.Close()
						cfg := codexIdentityIntegrationConfig()
						cfg.Codex.IdentityConvergence.Mode = mode
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						if rule == "override" {
							cfg.Payload.Override[0].Params[assistantPath] = finalPixels
							cfg.Payload.Override[0].Params["input.2.output.0.text"] = finalPixels
						} else if rule == "filter" {
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"input"}}}
						}
						beforeRules := helps.PayloadConfigEvaluationCount()
						codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), t.Context(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-history-final-test", Payload: payload}, core.Options{SourceFormat: format, Headers: make(http.Header)}, stream)
						wire := <-captured
						body := ojson.ParseBytes(wire)
						if sends.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 || body.Get("audit").Raw != `["once"]` {
							t.Fatalf("sends=%d evaluations=%d audit=%s", sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules, body.Get("audit").Raw)
						}
						if !bytes.Equal(payload, original) {
							t.Error("history preparation mutated the caller payload")
						}
						if format == sdktranslator.FormatOpenAI {
							// The reference Chat translator does not create client_metadata;
							// convergence must not manufacture it from the raw source.
							if body.Get("client_metadata").Exists() {
								t.Error("Chat translation manufactured client metadata")
							}
						} else if body.Get("client_metadata.turn_id").String() != "caller-turn" || body.Get("client_metadata.turn_started_at_unix_ms").Int() != 1796160000123 {
							t.Error("0.7 compatibility mode changed the caller turn or time")
						}
						if rule == "filter" {
							if body.Get("input").Exists() {
								t.Fatalf("history restored input after the final filter: %s", wire)
							}
							return
						}
						wantAssistant, wantTool := "![generated image](cliproxy-image:1)", "![generated image](cliproxy-image:2)"
						if rule == "override" {
							wantAssistant, wantTool = finalPixels, finalPixels
						}
						for path, want := range map[string]string{
							assistantPath:                 wantAssistant,
							"input.2.output.0.text":       wantTool,
							"input.1.call_id":             "owned-history-call",
							"input.2.call_id":             "owned-history-call",
							"input.2.output.1.image_url":  upload,
							"input.3.content.1.image_url": assistantPixels,
						} {
							if got := body.Get(path).String(); got != want {
								t.Errorf("%s=%q, want %q", path, got, want)
							}
						}
						if body.Get("input.3.content.2").Exists() {
							t.Error("history added a second image to the current user")
						}
					})
				}
			}
		}
	}
}

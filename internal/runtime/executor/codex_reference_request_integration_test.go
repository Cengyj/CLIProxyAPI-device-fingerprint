package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Expected fields follow the reference translator and actual executor branch,
// including intentional absence. This is receiver-level component evidence;
// public-entry deployment is recorded separately by the comparison harness.
func TestCodexReferenceRequestActualSends(t *testing.T) {
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream"} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, sample := range []string{"missing", "explicit", "null", "lite", "override", "filter", "history_array", "history_string"} {
				t.Run(fmt.Sprintf("%s/%s/%s", route, mode, sample), func(t *testing.T) {
					isWS := strings.HasPrefix(route, "ws")
					captured := make(chan []byte, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if isWS {
							conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if errUpgrade != nil {
								t.Error(errUpgrade)
								return
							}
							defer func() { _ = conn.Close() }()
							_, body, errRead := conn.ReadMessage()
							if errRead != nil {
								t.Error(errRead)
								return
							}
							captured <- body
							_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"r-fields","status":"completed","output":[]}}`))
							return
						}
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- body
						if route == "compact" {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"r-fields","object":"response.compaction","output":[]}`)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r-fields\",\"status\":\"completed\",\"output\":[]}}\n\n")
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					input := ojson.NewDocString(`{"input":[{"role":"user","content":"hello"}]}`)
					if sample != "missing" {
						_ = input.SetRaw("include", `[" custom.value ","web_search_call.results","custom.value",null,4,""]`)
						_ = input.Set("max_output_tokens", 2)
						_ = input.Set("max_completion_tokens", 3)
						_ = input.Set("max_tokens", 4)
						_ = input.Set("parallel_tool_calls", false)
						_ = input.Set("generate", false)
						_ = input.SetRaw("stream_options", `{"include_usage":true,"reasoning_summary_delivery":"inline"}`)
						_ = input.Set("instructions", "caller")
					}
					if strings.HasPrefix(sample, "history_") {
						cfg.DisableImageGeneration = config.DisableImageGenerationOff
						_ = input.Set("store", false)
						_ = input.SetRaw("tools", `[{"type":"image_generation","size":"1024x1024"}]`)
						text := "look data:image/png;base64," + strings.Repeat("A", 256) + " end"
						if sample == "history_string" {
							_ = input.Set("input", text)
						} else {
							_ = input.SetRaw("input", `[{"type":"message","role":"user","id":"raw/client/id","content":[{"type":"input_text"}]}]`)
							_ = input.Set("input.0.content.0.text", text)
						}
					}
					if sample == "null" {
						_ = input.SetRaw("instructions", "null")
					}
					fields := []string{"include", "max_output_tokens", "max_completion_tokens", "max_tokens", "parallel_tool_calls", "instructions", "generate", "stream_options"}
					if sample == "override" {
						for _, field := range fields {
							cfg.Payload.Override[0].Params[field] = "final-user-value"
						}
					} else if sample == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: fields}}
					}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: make(http.Header)}
					if sample == "lite" {
						opts.Headers.Set(codexResponsesLiteHeader, "true")
					}
					if route == "compact" {
						opts.Alt = "responses/compact"
					}
					var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if isWS {
						executor = NewCodexWebsocketsExecutor(cfg)
					}
					codexIdentityIntegrationRun(t, executor, context.Background(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-reference-fields-test", Payload: input.Bytes()}, opts, route == "sse" || route == "ws_stream")
					wire := ojson.ParseBytes(<-captured)
					assertRaw := func(field, want string) {
						t.Helper()
						got := wire.Get(field)
						if got.Raw != want || got.Exists() != (want != "") {
							t.Errorf("%s=%s (present=%t), want raw %s; wire=%s", field, got.Raw, got.Exists(), want, wire.Raw)
						}
					}
					assertRaw("audit", `["once"]`)
					if sample == "override" || sample == "filter" {
						for _, field := range fields {
							want := `"final-user-value"`
							if sample == "filter" {
								want = ""
							}
							assertRaw(field, want)
						}
						return
					}
					if strings.HasPrefix(sample, "history_") {
						if mode == config.CodexConvergenceDevice && route != "ws_stream" {
							assertRaw("tools.0.size", "")
							assertRaw("input.0.id", "")
							text := wire.Get("input.0.content.0.text").String()
							if route == "compact" && sample == "history_string" {
								text = wire.Get("input").String()
							}
							if text != "look ![generated image](cliproxy-image:1) end\n\nPreferred image size: 1024x1024." {
								t.Errorf("history text/hint differs: %q", text)
							}
							wantImage := sample == "history_array" || route == "ws"
							if got := wire.Get("input.0.content.1.image_url"); got.Exists() != wantImage || (wantImage && got.String() != "data:image/png;base64,"+strings.Repeat("A", 256)) {
								t.Errorf("history attachment presence/value differs: %s", wire.Raw)
							}
						} else if mode == config.CodexConvergenceDevice {
							assertRaw("input", input.Get("input").Raw)
							assertRaw("tools.0.size", `"1024x1024"`)
						} else if !strings.Contains(wire.Get("input").Raw, "data:image/png;base64,") {
							t.Error("off unexpectedly stripped historical image data")
						}
						return
					}
					if mode == config.CodexConvergenceDevice {
						rawPath := route == "compact" || route == "ws_stream"
						for _, field := range []string{"max_output_tokens", "max_completion_tokens", "max_tokens"} {
							want := ""
							if route == "ws_stream" {
								want = input.Get(field).Raw
							}
							assertRaw(field, want)
						}
						include := `["reasoning.encrypted_content"]`
						parallel := "true"
						if sample != "missing" {
							include = `["reasoning.encrypted_content","custom.value","web_search_call.results"]`
						}
						if rawPath {
							include, parallel = input.Get("include").Raw, input.Get("parallel_tool_calls").Raw
						}
						assertRaw("include", include)
						assertRaw("parallel_tool_calls", parallel)
						instructions := input.Get("instructions").Raw
						if instructions == "" && !rawPath {
							instructions = `""`
						}
						assertRaw("instructions", instructions)
						assertRaw("generate", input.Get("generate").Raw)
						assertRaw("stream_options", input.Get("stream_options").Raw)
					} else if sample != "missing" {
						// The pre-feature translator retains the output budget and
						// imposes a minimum outside compact; its include is a whitelist.
						if route == "compact" {
							assertRaw("max_output_tokens", "2")
						} else {
							assertRaw("max_output_tokens", "16")
							assertRaw("include", `["reasoning.encrypted_content","web_search_call.results"]`)
						}
					}
				})
			}
		}
	}
}

func TestCodexReferenceCompactOwnershipBeforeReasoningCleanup(t *testing.T) {
	for _, target := range []string{"chatgpt", "custom"} {
		t.Run(target, func(t *testing.T) {
			var sends, refreshes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := sends.Add(1)
				if attempt == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"invalid or expired token"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"id":"unexpected-second-send","object":"response.compaction","output":[]}`)
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			auth := codexIdentityIntegrationAuth(server.URL)
			if target == "chatgpt" {
				// A local HTTP proxy preserves the target hostname without external
				// traffic. This exercises the cleanup guard, not TLS behavior.
				cfg.ProxyURL = server.URL
				auth.Attributes["base_url"] = "http://chatgpt.com/backend-api/codex"
			}
			auth.ID = t.Name()
			auth.Metadata["refresh_token"] = "synthetic-refresh"
			observer := &codexIdentityIsolationObserver{ProviderExecutor: NewCodexExecutor(cfg)}
			observer.refresh = func(_ context.Context, selected *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
				refreshes.Add(1)
				updated := selected.Clone()
				updated.Metadata["access_token"] = "rotated-synthetic"
				updated.Metadata["account_id"] = "other-account"
				updated.RejectedAccessToken = ""
				return updated, nil
			}
			manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
			manager.SetConfig(cfg)
			manager.SetRetryConfig(0, 0, 1)
			manager.RegisterExecutor(observer)
			codexIdentityIsolationRegister(t, manager, auth, "gpt-5.4")
			_, errExecute := manager.Execute(t.Context(), []string{"codex"}, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[{"type":"reasoning","encrypted_content":"foreign","summary":[]},{"role":"user","content":"continue"}]}`)}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Alt: "responses/compact"})
			if errExecute == nil || !strings.Contains(errExecute.Error(), "subject changed") || sends.Load() != 1 || refreshes.Load() != 1 {
				t.Fatalf("cleanup bypassed ownership: error=%v model_sends=%d refresh_methods=%d", errExecute, sends.Load(), refreshes.Load())
			}
		})
	}
}

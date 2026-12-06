package executor

import (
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

func TestCodexReferenceThinkingActualSends(t *testing.T) {
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream"} {
		for _, scope := range []string{"default", "off", "device", "credential_on", "credential_off", "api_key", "siwc", "siwc_oauth"} {
			for _, sample := range []struct{ name, effort, suffix, rule string }{
				{"false", "false", "", ""}, {"null", "null", "", ""}, {"object", `{}`, "", ""}, {"array", `[]`, "", ""},
				{"empty", `""`, "", ""}, {"spaced", `" high "`, "", ""}, {"uppercase", `"HIGH"`, "", ""},
				{"suffix_wins", "false", "(high)", ""}, {"filter", `"high"`, "", "filter"}, {"override", `"high"`, "", "override"},
			} {
				t.Run(fmt.Sprintf("%s/%s/%s", route, scope, sample.name), func(t *testing.T) {
					ws := strings.HasPrefix(route, "ws")
					var sends atomic.Int64
					captured := make(chan []byte, 1)
					const terminal = `{"type":"response.completed","response":{"id":"thinking-vector","status":"completed","output":[]}}`
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sends.Add(1)
						if ws {
							conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if errUpgrade != nil {
								t.Error(errUpgrade)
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
						if route == "compact" {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"thinking-vector","object":"response.compaction","output":[]}`)
							return
						}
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
					if sample.rule == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"reasoning.effort"}}}
					} else if sample.rule == "override" {
						cfg.Payload.Override[0].Params["reasoning.effort"] = false
					}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: make(http.Header)}
					if route == "compact" {
						opts.Alt = "responses/compact"
					}
					if scope == "siwc_oauth" {
						opts.Headers.Set("User-Agent", "codex_cli_rs/0.155.0")
					}
					var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if ws {
						executor = NewCodexWebsocketsExecutor(cfg)
					}
					req := core.Request{Model: "gpt-5.6-sol" + sample.suffix, Payload: []byte(`{"model":"gpt-5.6-sol` + sample.suffix + `","input":[{"role":"user","content":"hello"}],"reasoning":{"effort":` + sample.effort + `,"summary":"concise"}}`)}
					var err error
					if route == "sse" || route == "ws_stream" {
						var stream *core.StreamResult
						stream, err = executor.ExecuteStream(t.Context(), auth, req, opts)
						if err == nil {
							for chunk := range stream.Chunks {
								if chunk.Err != nil {
									err = chunk.Err
								}
							}
						}
					} else {
						_, err = executor.Execute(t.Context(), auth, req, opts)
					}
					enabled := scope == "device" || scope == "credential_on" || scope == "siwc_oauth"
					reject := enabled && route != "compact" && sample.suffix == "" && sample.rule == "" && sample.name != "uppercase"
					if reject {
						if err == nil || !strings.Contains(err.Error(), "not supported") || sends.Load() != 0 {
							t.Fatalf("expected reference validation before sending, error=%v sends=%d", err, sends.Load())
						}
						return
					}
					if err != nil || sends.Load() != 1 {
						t.Fatalf("expected one successful send, error=%v sends=%d", err, sends.Load())
					}
					wire := ojson.ParseBytes(<-captured)
					if wire.Get("audit").Raw != `["once"]` {
						t.Fatalf("final rule was not applied exactly once: %s", wire.Raw)
					}
					if sample.rule == "filter" && wire.Get("reasoning.effort").Exists() {
						t.Fatalf("filtered effort restored: %s", wire.Raw)
					}
					if sample.rule == "override" && wire.Get("reasoning.effort").Raw != "false" {
						t.Fatalf("explicit final effort changed: %s", wire.Raw)
					}
					if enabled && sample.name == "uppercase" && wire.Get("reasoning.effort").Raw != `"HIGH"` {
						t.Fatalf("reference spelling not preserved: %s", wire.Raw)
					}
					if enabled && route == "compact" && sample.rule == "" && sample.suffix == "" && wire.Get("reasoning.effort").Raw != sample.effort {
						t.Fatalf("reference compact passthrough changed effort: %s", wire.Raw)
					}
					if sample.suffix != "" && wire.Get("reasoning.effort").Raw != `"high"` {
						t.Fatalf("suffix did not override body: %s", wire.Raw)
					}
					wantModel := "gpt-5.6-sol"
					if wire.Get("model").String() != wantModel {
						t.Fatalf("model=%s want=%q", wire.Get("model").Raw, wantModel)
					}
				})
			}
		}
	}
}

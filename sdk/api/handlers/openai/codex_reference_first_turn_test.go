package openai

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The real handler must select the request's OAuth policy before applying the
// legacy first-turn array restriction or the HTTP fallback tool repair.
func TestCodexReferenceFirstTurnPublicWebsocket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, branch := range []string{"device", "credential_on", "off", "default", "credential_off", "api_key", "siwc"} {
		for _, upstreamWS := range []bool{false, true} {
			for _, sample := range []struct {
				name, input string
				prewarm     bool
				orphan      bool
			}{
				{"string", `"caller text"`, false, false},
				{"null", `null`, false, false},
				{"object", `{"opaque":9007199254740993}`, false, false},
				{"number", `42`, false, false},
				{"bool", `false`, false, false},
				{"prewarm_string", `"warm text"`, true, false},
				{"orphan_missing", `[{"type":"function_call_output","output":"unknown"}]`, false, true},
				{"orphan_null", `[{"type":"function_call_output","call_id":null,"output":"unknown"}]`, false, true},
				{"orphan_empty", `[{"type":"function_call_output","call_id":"","output":"unknown"}]`, false, true},
				{"orphan_unknown", `[{"type":"function_call_output","call_id":"unknown","output":"unknown"}]`, false, true},
				{"missing_output_id_after_call", `[{"type":"function_call","call_id":"call-a","name":"lookup","arguments":"{}"},{"type":"function_call_output","output":"unknown"}]`, false, true},
			} {
				if sample.orphan && !upstreamWS {
					continue
				}
				t.Run(fmt.Sprintf("%s/ws=%t/%s", branch, upstreamWS, sample.name), func(t *testing.T) {
					var sends atomic.Int32
					frames := make(chan []byte, 8)
					respond := func(body []byte) []byte {
						n := sends.Add(1)
						frames <- body
						if sample.orphan && ojson.GetBytes(body, "input.#").Int() > 0 {
							return []byte(`{"type":"error","status":400,"error":{"code":"unknown_tool_call","message":"unknown tool call in fixture"}}`)
						}
						return []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"real-%d","object":"response","status":"completed","output":[]}}`, n))
					}
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if websocket.IsWebSocketUpgrade(r) {
							conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if err != nil {
								t.Error(err)
								return
							}
							defer func() { _ = conn.Close() }()
							for {
								_, body, err := conn.ReadMessage()
								if err != nil {
									return
								}
								_ = conn.WriteMessage(websocket.TextMessage, respond(body))
							}
						}
						body, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: %s\n\n", respond(body))
					}))
					defer upstream.Close()
					cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
					if branch == "off" || branch == "credential_on" {
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					} else if branch == "default" {
						cfg.Codex.IdentityConvergence.Mode = ""
					}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					manager := coreauth.NewManager(nil, nil, nil)
					manager.SetConfig(cfg)
					executor := runtimeexecutor.NewCodexAutoExecutor(cfg)
					manager.RegisterExecutor(executor)
					defer executor.CloseAuthExecutionSessions(t.Name())
					auth := &coreauth.Auth{ID: t.Name(), Provider: "codex", Status: coreauth.StatusActive, Attributes: map[string]string{"base_url": upstream.URL, "websockets": fmt.Sprint(upstreamWS)}, Metadata: map[string]any{"access_token": "fixture", "account_id": "first-turn-account"}}
					referenceScope := branch == "device" || branch == "credential_on"
					switch branch {
					case "credential_on":
						auth.Metadata["codex_convergence_mode"] = "device"
					case "credential_off":
						auth.Metadata["codex_convergence_mode"] = "off"
					case "api_key":
						auth.Attributes["api_key"] = "fixture-key"
					case "siwc":
						auth.Metadata["use_siwc"] = true
						auth.Metadata["siwc"] = map[string]any{"access_token": "siwc", "account_id": "siwc-account"}
					}
					if _, err := manager.Register(context.Background(), auth); err != nil {
						t.Fatal(err)
					}
					const model = "reference-first-turn-model"
					registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model}})
					defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
					h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
					router := gin.New()
					router.GET("/v1/responses", h.ResponsesWebsocket)
					downstream := httptest.NewServer(router)
					defer downstream.Close()
					client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(downstream.URL, "http")+"/v1/responses", http.Header{"Session-Id": {t.Name()}})
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = client.Close() }()
					// Bound only the test client so a broken terminal cannot hang CI.
					_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
					send := func(payload []byte) ojson.Result {
						t.Helper()
						if err := client.WriteMessage(websocket.TextMessage, payload); err != nil {
							t.Fatal(err)
						}
						for {
							_, body, err := client.ReadMessage()
							if err != nil {
								t.Fatal(err)
							}
							value := ojson.ParseBytes(body)
							if kind := value.Get("type").String(); kind == "error" || kind == "response.failed" || kind == "response.completed" {
								return value
							}
						}
					}
					doc := ojson.NewDocString(`{"type":"response.create","model":"` + model + `"}`)
					_ = doc.SetRaw("input", sample.input)
					if sample.prewarm {
						_ = doc.Set("generate", false)
					}
					result := send(doc.Bytes())
					if !referenceScope && !sample.orphan {
						if result.Get("type").String() != "error" || !strings.Contains(result.Raw, "websocket request requires array field: input") || sends.Load() != 0 {
							t.Fatalf("outside-scope root changed: %s, sends=%d", result.Raw, sends.Load())
						}
					} else if sample.prewarm {
						if result.Get("type").String() != "response.completed" || !strings.HasPrefix(result.Get("response.id").String(), "resp_prewarm_") || sends.Load() != 0 {
							t.Fatalf("reference root prewarm failed: %s, sends=%d", result.Raw, sends.Load())
						}
					} else {
						if sends.Load() != 1 {
							t.Fatalf("expected one real model send: %s sends=%d", result.Raw, sends.Load())
						}
						body := ojson.ParseBytes(<-frames)
						if referenceScope && upstreamWS && body.Get("input").Raw != sample.input {
							t.Fatalf("native input changed: %s, want %s", body.Get("input").Raw, sample.input)
						}
						if body.Get("audit").Raw != `["once"]` {
							t.Fatalf("payload rules did not execute exactly once: %s", body.Raw)
						}
						if referenceScope && sample.orphan {
							if result.Get("type").String() != "error" || !strings.Contains(result.Raw, "unknown_tool_call") {
								t.Fatalf("missing real upstream rejection: %s", result.Raw)
							}
						} else if result.Get("type").String() != "response.completed" {
							t.Fatalf("missing completed terminal: %s", result.Raw)
						}
					}
					if !sample.orphan {
						before := sends.Load()
						result = send([]byte(`{"type":"response.create","model":"` + model + `","input":[]}`))
						if referenceScope && !upstreamWS && !sample.prewarm && sample.input != "null" {
							// The reference HTTP fallback attempts array history merge,
							// which rejects the prior non-array input before sending.
							if result.Get("type").String() != "error" || !strings.Contains(result.Raw, "invalid previous request input") || sends.Load() != before {
								t.Fatalf("non-array fallback history was accepted: %s sends=%d", result.Raw, sends.Load())
							}
							return
						}
						if result.Get("type").String() != "response.completed" || sends.Load() != before+1 {
							t.Fatalf("next root did not recover: %s sends=%d before=%d", result.Raw, sends.Load(), before)
						}
					}
				})
			}
		}
	}
}

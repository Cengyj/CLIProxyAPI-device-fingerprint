package openai

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// This runs the public handler, credential manager, translator and real HTTP
// executor against a receiver. The separately deployed harness covers the server.
func TestCodexReferenceToolsPublicHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, route := range []string{"http", "sse", "compact"} {
			for _, rules := range []string{"default", "override", "filter"} {
				t.Run(fmt.Sprintf("%s/%s/%s", mode, route, rules), func(t *testing.T) {
					wire := make(chan []byte, 1)
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						wire <- body
						if strings.HasSuffix(r.URL.Path, "/compact") {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"tools-ok","object":"response.compaction","output":[]}`)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"tools-ok\",\"status\":\"completed\",\"output\":[]}}\n\n")
					}))
					defer upstream.Close()
					cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
					cfg.Codex.IdentityConvergence.Mode = mode
					params := map[string]any{"audit.-1": "once"}
					if rules == "override" {
						params["input"] = []any{map[string]any{"role": "user", "content": "FINAL"}}
						params["tools"] = []any{map[string]any{"type": "function", "name": "FINAL"}}
					}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: params}}
					if rules == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"input", "tools"}}}
					}
					manager := coreauth.NewManager(nil, nil, nil)
					manager.SetConfig(cfg)
					manager.RegisterExecutor(runtimeexecutor.NewCodexExecutor(cfg))
					auth := &coreauth.Auth{ID: t.Name(), Provider: "codex", Status: coreauth.StatusActive, Attributes: map[string]string{"base_url": upstream.URL}, Metadata: map[string]any{"access_token": "fixture", "account_id": "tools-account"}}
					if _, err := manager.Register(context.Background(), auth); err != nil {
						t.Fatal(err)
					}
					const model = "codex-reference-tools-model"
					registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model}})
					defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
					handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
					router := gin.New()
					router.POST("/v1/responses", handler.Responses)
					router.POST("/v1/responses/compact", handler.Compact)
					doc := ojson.NewDocString(`{"model":"` + model + `","input":[{"role":"system","content":"SYSTEM"},{"type":"function_call_output","output":"ORPHAN"}],"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","$id":"schema-id","properties":{"q":{"type":"string","minLength":2}}}}]}`)
					_ = doc.Set("stream", route == "sse")
					path := "/v1/responses"
					if route == "compact" {
						path += "/compact"
					}
					recorder := httptest.NewRecorder()
					router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(doc.String())))
					if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "tools-ok") {
						t.Fatalf("missing terminal result: %d %s", recorder.Code, recorder.Body.String())
					}
					got := ojson.ParseBytes(<-wire)
					if got.Get("audit").Raw != `["once"]` {
						t.Fatalf("final rules did not run once: %s", got.Raw)
					}
					if rules == "filter" {
						if got.Get("input").Exists() || got.Get("tools").Exists() {
							t.Fatalf("filtered tool/input restored: %s", got.Raw)
						}
						return
					}
					if rules == "override" {
						if got.Get("input.0.content").String() != "FINAL" || got.Get("tools.0.name").String() != "FINAL" {
							t.Fatalf("final tool/input override lost: %s", got.Raw)
						}
						return
					}
					wantType := "message"
					if mode == config.CodexConvergenceDevice {
						wantType = "function_call_output"
						if got.Get("tools.0.parameters").Raw != doc.Get("tools.0.parameters").Raw {
							t.Errorf("reference tool schema modified: %s", got.Raw)
						}
					}
					if got.Get("input.1.type").String() != wantType {
						t.Errorf("wrong orphan handling: %s", got.Raw)
					}
					if route != "compact" && got.Get("input.0.role").String() != "developer" {
						t.Errorf("restoration bypassed translator: %s", got.Raw)
					}
				})
			}
		}
	}
}

package openai

import (
	"context"
	"fmt"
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

func TestCodexReferencePrewarmPolicyChange(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, change := range []string{"global_off", "credential_off", "api_key", "siwc", "subject", "token"} {
		t.Run(change, func(t *testing.T) {
			var sends atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = conn.Close() }()
				for {
					_, _, err := conn.ReadMessage()
					if err != nil {
						return
					}
					n := sends.Add(1)
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":"real-%d","status":"in_progress"}}`, n)))
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"real-%d","status":"completed","output":[]}}`, n)))
				}
			}))
			defer upstream.Close()
			cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			manager := coreauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			executor := runtimeexecutor.NewCodexAutoExecutor(cfg)
			manager.RegisterExecutor(executor)
			defer executor.CloseAuthExecutionSessions(t.Name())
			auth := &coreauth.Auth{ID: t.Name(), Provider: "codex", Status: coreauth.StatusActive, Attributes: map[string]string{"base_url": upstream.URL, "websockets": "true"}, Metadata: map[string]any{"access_token": "fixture", "account_id": "original-account"}}
			if _, err := manager.Register(context.Background(), auth); err != nil {
				t.Fatal(err)
			}
			const model = "reference-prewarm-policy-model"
			registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model}})
			defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
			h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
			router := gin.New()
			router.GET("/v1/responses", h.ResponsesWebsocket)
			downstream := httptest.NewServer(router)
			defer downstream.Close()
			client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(downstream.URL, "http")+"/v1/responses", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
			send := func(payload string) ojson.Result {
				t.Helper()
				if err := client.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
					t.Fatal(err)
				}
				for {
					_, body, err := client.ReadMessage()
					if err != nil {
						t.Fatal(err)
					}
					result := ojson.ParseBytes(body)
					switch result.Get("type").String() {
					case "error", "response.failed", "response.completed":
						return result
					}
				}
			}
			first := send(`{"type":"response.create","model":"` + model + `","generate":false,"instructions":"OLD","input":[]}`)
			if !strings.HasPrefix(first.Get("response.id").String(), "resp_prewarm_") || sends.Load() != 0 {
				t.Fatalf("prewarm not local: %s", first.Raw)
			}
			nextAuth := auth.Clone()
			switch change {
			case "global_off":
				nextCfg := *cfg
				nextCfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
				manager.SetConfig(&nextCfg)
				nextExecutor := runtimeexecutor.NewCodexAutoExecutor(&nextCfg)
				manager.RegisterExecutor(nextExecutor)
				defer nextExecutor.CloseAuthExecutionSessions(t.Name())
			case "credential_off":
				nextAuth.Metadata["codex_convergence_mode"] = "off"
			case "api_key":
				nextAuth.Attributes["api_key"] = "test-key"
			case "siwc":
				nextAuth.Metadata["use_siwc"] = true
				nextAuth.Metadata["siwc"] = map[string]any{"access_token": "siwc", "account_id": "siwc-account"}
			case "subject":
				nextAuth.Metadata["account_id"] = "replacement-account"
			case "token":
				nextAuth.Metadata["access_token"] = "rotated-fixture"
			}
			if change != "global_off" {
				if _, err := manager.Update(context.Background(), nextAuth); err != nil {
					t.Fatal(err)
				}
			}
			rejected := send(`{"type":"response.create","input":[]}`)
			if rejected.Get("type").String() != "error" || sends.Load() != 0 {
				t.Fatalf("prewarm data crossed policy/auth boundary: %s sends=%d", rejected.Raw, sends.Load())
			}
			if change == "token" {
				if !strings.Contains(rejected.Raw, "missing model") {
					t.Fatalf("token-only rotation changed owner: %s", rejected.Raw)
				}
			} else if !strings.Contains(rejected.Raw, "previous_response_not_found") {
				t.Fatalf("policy change silently used previous validation: %s", rejected.Raw)
			}
			recovered := send(`{"type":"response.create","model":"` + model + `","input":[]}`)
			if recovered.Get("type").String() != "response.completed" || sends.Load() != 1 {
				t.Fatalf("new root did not recover: %s sends=%d", recovered.Raw, sends.Load())
			}
		})
	}
}

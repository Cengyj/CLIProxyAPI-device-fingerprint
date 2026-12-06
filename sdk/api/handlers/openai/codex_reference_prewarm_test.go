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

func TestCodexReferencePrewarmPublicWebsocket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, branch := range []string{"device", "off", "api_key", "siwc"} {
		for _, generate := range []string{"false", "null", "0", `"false"`, "{}", "true"} {
			t.Run(branch+"/"+generate, func(t *testing.T) {
				var sends, handshakes atomic.Int32
				frames := make(chan []byte, 8)
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					handshakes.Add(1)
					defer func() { _ = conn.Close() }()
					for {
						_, body, err := conn.ReadMessage()
						if err != nil {
							return
						}
						n := sends.Add(1)
						frames <- body
						if strings.HasPrefix(ojson.GetBytesNoCopy(body, "previous_response_id").String(), "resp_prewarm_") {
							_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status":400,"error":{"code":"previous_response_not_found","message":"local ID escaped upstream"}}`))
							continue
						}
						_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":"up-%d","status":"in_progress"}}`, n)))
						_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"up-%d","status":"completed","output":[]}}`, n)))
					}
				}))
				defer upstream.Close()
				cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
				if branch == "off" {
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
				}
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				manager := coreauth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				executor := runtimeexecutor.NewCodexAutoExecutor(cfg)
				manager.RegisterExecutor(executor)
				defer executor.CloseAuthExecutionSessions(t.Name())
				auth := &coreauth.Auth{ID: t.Name(), Provider: "codex", Status: coreauth.StatusActive, Attributes: map[string]string{"base_url": upstream.URL, "websockets": "true"}, Metadata: map[string]any{"access_token": "fixture", "account_id": "prewarm-account"}}
				if branch == "api_key" {
					auth.Attributes["api_key"] = "fixture-key"
				}
				if branch == "siwc" {
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "siwc", "account_id": "siwc-account"}
				}
				if _, err := manager.Register(context.Background(), auth); err != nil {
					t.Fatal(err)
				}
				const model = "reference-prewarm-model"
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
				// A diagnostic bound prevents a broken test from hanging the suite.
				_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
				send := func(parent, text, generateValue string, instructions ...string) ojson.Result {
					t.Helper()
					doc := ojson.NewDocString(`{"type":"response.create","model":"` + model + `","input":[{"role":"user","content":""}]}`)
					_ = doc.Set("input.0.content", text)
					if len(instructions) > 0 {
						_ = doc.SetRaw("instructions", instructions[0])
					}
					if parent != "" {
						_ = doc.Set("previous_response_id", parent)
					}
					if generateValue != "" {
						_ = doc.SetRaw("generate", generateValue)
					}
					if err := client.WriteMessage(websocket.TextMessage, doc.Bytes()); err != nil {
						t.Fatal(err)
					}
					created := ""
					for {
						_, payload, err := client.ReadMessage()
						if err != nil {
							t.Fatal(err)
						}
						event := ojson.ParseBytes(payload)
						switch event.Get("type").String() {
						case "error", "response.failed":
							t.Fatalf("unexpected terminal error: %s", payload)
						case "response.created":
							created = event.Get("response.id").String()
						case "response.completed":
							if created == "" || event.Get("response.id").String() != created {
								t.Fatalf("created/completed association lost: %s", payload)
							}
							return event.Get("response")
						}
					}
				}
				warmup := send("", "WARM", generate)
				if branch != "device" || generate == "true" {
					if warmup.Get("id").String() != "up-1" || sends.Load() != 1 || handshakes.Load() != 1 {
						t.Fatal("outside-scope/true generate no longer uses original upstream behavior")
					}
					return
				}
				assertWarm := func(response ojson.Result, expectedSends int32) string {
					t.Helper()
					id := response.Get("id").String()
					if !strings.HasPrefix(id, "resp_prewarm_") || sends.Load() != expectedSends || response.Get("usage.total_tokens").Raw != "0" {
						t.Fatalf("prewarm was not local with zero usage: %s sends=%d", response.Raw, sends.Load())
					}
					return id
				}
				id := assertWarm(warmup, 0)
				if handshakes.Load() != 0 {
					t.Fatal("first local prewarm established an upstream connection")
				}
				first := send(id, "NEXT", "")
				body := ojson.ParseBytes(<-frames)
				if body.Get("previous_response_id").Exists() || body.Get("input.#").Int() != 2 || body.Get("input.0.content").String() != "WARM" || body.Get("input.1.content").String() != "NEXT" || body.Get("audit").Raw != `["once"]` {
					t.Fatalf("first prewarm input was not materialized exactly once: %s", body.Raw)
				}
				id = assertWarm(send(first.Get("id").String(), "DELTA-WARM", "false"), 1)
				second := send(first.Get("id").String(), "DELTA-NEXT", "")
				body = ojson.ParseBytes(<-frames)
				if body.Get("previous_response_id").String() != first.Get("id").String() || body.Get("input.#").Int() != 1 || body.Get("input.0.content").String() != "DELTA-NEXT" || body.Get("audit").Raw != `["once"]` || handshakes.Load() != 1 {
					t.Fatalf("direct continuation lost real parent/input/socket: %s", body.Raw)
				}
				assertWarm(send(second.Get("id").String(), "ABANDON-DELTA", "false", `"WARM-INSTRUCTIONS"`), 2)
				_ = send(second.Get("id").String(), "DIRECT-PARENT", "")
				body = ojson.ParseBytes(<-frames)
				if body.Get("previous_response_id").String() != second.Get("id").String() || body.Get("input.#").Int() != 1 || body.Get("input.0.content").String() != "DIRECT-PARENT" || body.Get("instructions").String() != "WARM-INSTRUCTIONS" {
					t.Fatalf("direct real parent lost reference last-request instructions or inherited buffered input: %s", body.Raw)
				}
				assertWarm(send("", "ABANDON", "false", `"WARM-INSTRUCTIONS"`), 3)
				_ = send("", "NEW-ROOT", "")
				body = ojson.ParseBytes(<-frames)
				if body.Get("previous_response_id").Exists() || body.Get("input.#").Int() != 1 || body.Get("input.0.content").String() != "NEW-ROOT" || body.Get("instructions").Exists() {
					t.Fatalf("new root inherited abandoned prewarm data: %s", body.Raw)
				}
				// A real completed turn must not make a later root inherit model.
				for _, invalid := range []struct {
					payload string
					status  int
				}{
					{`{"type":"response.create","input":[]}`, 400},
					{`{"type":"response.create","model":"` + model + `","previous_response_id":"up-4","input":null}`, 400},
					{`{"type":"response.create","model":"` + model + `","previous_response_id":"up-4","input":"text"}`, 400},
					{`{"type":"response.create","model":"` + model + `","previous_response_id":"up-4"}`, 400},
					{`{"type":"response.create","model":null,"previous_response_id":"up-4","input":[]}`, 502},
				} {
					if err := client.WriteMessage(websocket.TextMessage, []byte(invalid.payload)); err != nil {
						t.Fatal(err)
					}
					_, response, err := client.ReadMessage()
					if err != nil || ojson.GetBytesNoCopy(response, "type").String() != "error" || ojson.GetBytesNoCopy(response, "status").Int() != int64(invalid.status) || sends.Load() != 4 {
						t.Fatalf("reference ingress validation did not reject without a send: %s err=%v sends=%d", response, err, sends.Load())
					}
				}
				if err := client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"`+model+`"}`)); err != nil {
					t.Fatal(err)
				}
				for {
					_, response, err := client.ReadMessage()
					if err != nil {
						t.Fatal(err)
					}
					if ojson.GetBytesNoCopy(response, "type").String() == "response.completed" {
						break
					}
					if ojson.GetBytesNoCopy(response, "type").String() == "error" {
						t.Fatalf("missing input new root rejected: %s", response)
					}
				}
				body = ojson.ParseBytes(<-frames)
				if body.Get("input").Raw != "[]" {
					t.Fatalf("new root did not fill missing input: %s", body.Raw)
				}
				assertWarm(send("", "ABANDON-MODEL", "false", `"WARM-INSTRUCTIONS"`), 5)
				if err := client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","input":[{"role":"user","content":"missing model"}]}`)); err != nil {
					t.Fatal(err)
				}
				_, rejected, err := client.ReadMessage()
				if err != nil || ojson.GetBytesNoCopy(rejected, "type").String() != "error" || sends.Load() != 5 {
					t.Fatalf("new root reused abandoned model: err=%v result=%s sends=%d", err, rejected, sends.Load())
				}
				assertWarm(send("", "APPEND-WARM", "false"), 5)
				if err := client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.append","input":[{"role":"user","content":"APPEND-NEXT"}]}`)); err != nil {
					t.Fatal(err)
				}
				for {
					_, response, err := client.ReadMessage()
					if err != nil {
						t.Fatal(err)
					}
					if ojson.GetBytesNoCopy(response, "type").String() == "response.completed" {
						break
					}
					if ojson.GetBytesNoCopy(response, "type").String() == "error" {
						t.Fatalf("implicit append after prewarm rejected: %s", response)
					}
				}
				body = ojson.ParseBytes(<-frames)
				if body.Get("previous_response_id").Exists() || body.Get("input.#").Int() != 2 || body.Get("input.0.content").String() != "APPEND-WARM" || body.Get("input.1.content").String() != "APPEND-NEXT" || body.Get("audit").Raw != `["once"]` || sends.Load() != 6 {
					t.Fatalf("implicit append did not materialize only prewarm+current input: %s sends=%d", body.Raw, sends.Load())
				}
				// Once pinned, preserve the synthetic parent and send only the
				// current delta. It is an upstream rejection, never a fake success.
				id = assertWarm(send("up-6", "LAST-WARM", "false"), 6)
				if err := client.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":%q,"input":[{"role":"user","content":"SYNTHETIC-DELTA"}]}`, model, id))); err != nil {
					t.Fatal(err)
				}
				_, rejectedSynthetic, err := client.ReadMessage()
				if err != nil || ojson.GetBytesNoCopy(rejectedSynthetic, "type").String() != "error" || !strings.Contains(string(rejectedSynthetic), "previous_response_not_found") || sends.Load() != 7 || handshakes.Load() != 1 {
					t.Fatalf("synthetic parent did not reach upstream rejection: %s err=%v sends=%d", rejectedSynthetic, err, sends.Load())
				}
				body = ojson.ParseBytes(<-frames)
				if body.Get("previous_response_id").String() != id || body.Get("input.#").Int() != 1 || body.Get("input.0.content").String() != "SYNTHETIC-DELTA" || body.Get("audit").Raw != `["once"]` {
					t.Fatalf("pinned prewarm remapped or merged the caller delta: %s", body.Raw)
				}
			})
		}
	}
}

package convergence_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Exercise the public route through selection, transcript repair and the real
// transport. A completed response is the barrier for each manager publication.
func TestCodexOAuthRouteRecovery(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, ws := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ws=%t", mode, ws), func(t *testing.T) {
				type receipt struct {
					account string
					input   []byte
				}
				wire := make(chan receipt, 8)
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					account := r.Header.Get("ChatGPT-Account-ID")
					done := ojson.NewDocString(`{"type":"response.completed","response":{"status":"completed","object":"response","output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":"answer"}]}]}}`)
					_ = done.Set("response.id", "resp_"+account)
					if websocket.IsWebSocketUpgrade(r) {
						c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if err != nil {
							return
						}
						defer func() { _ = c.Close() }()
						for {
							_, b, errRead := c.ReadMessage()
							if errRead != nil {
								return
							}
							wire <- receipt{account, b}
							if c.WriteMessage(websocket.TextMessage, done.Bytes()) != nil {
								return
							}
						}
					}
					b, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						return
					}
					wire <- receipt{account, b}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", done.Bytes())
				}))
				defer up.Close()
				cfg := &config.Config{}
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.IdentityConvergence.InstallationID = "fixed"
				manager := auth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				manager.RegisterExecutor(executor.NewCodexAutoExecutor(cfg))
				a, err := manager.Register(t.Context(), &auth.Auth{ID: t.Name(), Provider: "codex", Status: auth.StatusActive,
					Attributes: map[string]string{"base_url": up.URL, "websockets": strconv.FormatBool(ws)},
					Metadata:   map[string]any{"type": "codex", "account_id": "first", "chatgpt_user_id": "user", "access_token": "local-only", "websockets": ws}})
				if err != nil {
					t.Fatal(err)
				}
				reg := registry.GetGlobalRegistry()
				reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: "gpt-5.5"}})
				defer reg.UnregisterClient(a.ID)
				h := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
				router := gin.New()
				router.GET("/v1/responses", func(c *gin.Context) { c.Set("apiKey", "local-caller"); h.ResponsesWebsocket(c) })
				proxy := httptest.NewServer(router)
				defer proxy.Close()
				conn, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http")+"/v1/responses", http.Header{"Session-Id": []string{t.Name()}})
				if errDial != nil {
					t.Fatal(errDial)
				}
				defer func() { _ = conn.Close() }()
				send := func(raw, want string) {
					t.Helper()
					if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(raw)); errWrite != nil {
						t.Fatal(errWrite)
					}
					for {
						_, b, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Fatal(errRead)
						}
						v := ojson.ParseBytes(b)
						switch v.Get("type").String() {
						case "error", "response.failed":
							if want != "" || v.Get("status").Int() != 409 || v.Get("error.code").String() != "previous_response_not_found" || len(wire) != 0 {
								t.Fatalf("expected %q, got %s (arrivals %d)", want, b, len(wire))
							}
							return
						case "response.completed":
							if want == "" || v.Get("response.id").String() != "resp_"+want {
								t.Fatalf("unexpected completion %s", b)
							}
							got := <-wire
							if got.account != want || want == "second" && (bytes.Contains(got.input, []byte("first-turn")) || bytes.Contains(got.input, []byte("answer")) || !bytes.Contains(got.input, []byte("fresh"))) {
								t.Fatalf("invalid transcript on %s", got.account)
							}
							return
						}
					}
				}
				send(`{"type":"response.create","model":"gpt-5.5","input":[{"role":"user","content":"first-turn"}]}`, "first")
				changed := a.Clone()
				changed.Metadata["account_id"] = "second"
				if _, errUpdate := manager.Update(t.Context(), changed); errUpdate != nil {
					t.Fatal(errUpdate)
				}
				if live, ok := manager.GetByID(a.ID); !ok || live.Metadata["account_id"] != "second" {
					t.Fatal("missing replacement")
				}
				send(`{"type":"response.create","model":"gpt-5.5","previous_response_id":"resp_first","input":[{"role":"user","content":"next"}]}`, "")
				send(`{"type":"response.create","model":"gpt-5.5","input":[{"type":"function_call_output","call_id":"old-call","output":"old-result"}]}`, "")
				send(`{"type":"response.create","model":"gpt-5.5","input":[{"role":"user","content":"fresh"}]}`, "second")
			})
		}
	}
}

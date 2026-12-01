package executor

import (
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
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// Exercise the public handler, Manager, and built-in executor together. A
// delayed old terminal must remain visible without consuming B's interrupt,
// tool output, or instruction receipt.
func TestCodexPublicDuplexLateTerminal(t *testing.T) {
	cases := []struct{ mode, lateKind string }{{"off", ""}, {"device", ""}, {"device", "response.created"}}
	for _, mode := range []string{"session", "full"} {
		for _, kind := range []string{"response.created", "response.completed", "response.done", "response.incomplete", "response.failed", "error", "response.output_item.done", "response.output_item.added", "response.output_text.delta", "response.in_progress", "response.queued"} {
			cases = append(cases, struct{ mode, lateKind string }{mode, kind})
		}
	}
	for _, tc := range cases {
		mode, lateKind := tc.mode, tc.lateKind
		t.Run(mode+"/"+lateKind, func(t *testing.T) {
			var capture *captureAnyProviderUsagePlugin
			if lateKind == "response.output_text.delta" || lateKind == "response.in_progress" {
				capture = &captureAnyProviderUsagePlugin{provider: "codex", records: make(chan usage.Record, 16)}
				usage.RegisterNamedPlugin(t.Name(), capture)
				defer usage.RegisterNamedPlugin(t.Name(), noopClaudeUsagePlugin{})
			}
			var frames, connections atomic.Int32
			peerDone := make(chan struct{})
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(peerDone)
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				connections.Add(1)
				_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
				read := func() ojson.Result {
					t.Helper()
					_, raw, err := conn.ReadMessage()
					if err != nil {
						return ojson.Result{}
					}
					frames.Add(1)
					return ojson.ParseBytes(raw)
				}
				write := func(raw string) {
					if err := conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
						t.Error(err)
					}
				}
				read()
				write(`{"type":"response.created","response":{"id":"A"}}`)
				write(`{"type":"response.completed","response":{"id":"A","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
				if req := read(); req.Get("previous_response_id").Str != "A" {
					t.Errorf("B lost actual parent: %s", req.Raw)
				}
				write(`{"type":"response.created","response":{"id":"B","model":"public-late-terminal-model"}}`)
				call := `{"type":"function_call","call_id":"B-call","name":"lookup","arguments":"{\"number\":9007199254740993}","status":"completed"}`
				if lateKind != "response.output_text.delta" {
					write(`{"type":"response.output_item.done","response_id":"B","output_index":0,"item":` + call + `}`)
				}
				if lateKind == "response.output_text.delta" {
					write(`{"type":"response.output_text.delta","response_id":"A","delta":"late","extension":9007199254740993}`)
				} else if lateKind == "response.in_progress" || lateKind == "response.queued" {
					write(fmt.Sprintf(`{"type":%q,"sequence_number":3,"response":{"id":"A","model":"old-response-model","status":%q,"output":[{"type":"function_call","call_id":"A-call","name":"lookup","arguments":"{}","status":"completed"}]},"extension":9007199254740993}`, lateKind, strings.TrimPrefix(lateKind, "response.")))
				} else if lateKind == "response.output_item.done" || lateKind == "response.output_item.added" {
					write(fmt.Sprintf(`{"type":%q,"response_id":"A","output_index":0,"extension":9007199254740993,"item":{"type":"function_call","call_id":"A-call","name":"lookup","arguments":"{}","status":"completed"}}`, lateKind))
				} else if lateKind == "error" {
					write(`{"type":"error","response_id":"A","status":400,"extension":9007199254740993,"error":{"type":"invalid_request_error","message":"old response rejected"}}`)
				} else if lateKind == "response.failed" {
					write(`{"type":"response.failed","extension":9007199254740993,"response":{"id":"A","status":"failed","error":{"type":"invalid_request_error","message":"old response rejected"}}}`)
				} else if lateKind != "" {
					write(fmt.Sprintf(`{"type":%q,"extension":9007199254740993,"response":{"id":"A","status":"completed","output":[],"usage":{"input_tokens":91,"output_tokens":92,"total_tokens":183}}}`, lateKind))
				}
				if req := read(); req.Get("type").Str != "response.interrupt" || req.Get("response_id").Str != "B" {
					t.Errorf("late A terminal changed active interrupt: %s", req.Raw)
				}
				if lateKind == "response.output_text.delta" {
					// Receipt of the interrupt proves the client observed the stale
					// delta. B's first actual token comes strictly after this delay.
					time.Sleep(60 * time.Millisecond)
					write(`{"type":"response.output_item.done","response_id":"B","output_index":0,"item":` + call + `}`)
				}
				write(`{"type":"response.completed","response":{"id":"B","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}`)
				if req := read(); req.Get("previous_response_id").Str != "B" || req.Get("input.#(type==function_call_output).call_id").Str != "B-call" {
					t.Errorf("C lost B's real tool receipt: %s", req.Raw)
				}
				write(`{"type":"response.created","response":{"id":"C"}}`)
				write(`{"type":"response.completed","response":{"id":"C","status":"completed","output":[]}}`)
				_, _, _ = conn.ReadMessage()
			}))
			defer peer.Close()
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}}
			cfg.CodexResponseSteering = true
			manager := coreauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			manager.RegisterExecutor(NewCodexAutoExecutor(cfg))
			auth := codexDeviceWSAuth(peer.URL)
			auth.ID = t.Name()
			auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
			auth.Attributes["websockets"] = "true"
			if _, err := manager.Register(t.Context(), auth); err != nil {
				t.Fatal(err)
			}
			const model = "public-late-terminal-model"
			registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model}})
			defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
			h := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
			router := gin.New()
			router.GET("/v1/responses", func(c *gin.Context) {
				c.Set("userApiKey", "verified-late-terminal-fixture")
				h.ResponsesWebsocket(c)
			})
			service := httptest.NewServer(router)
			defer service.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(service.URL, "http")+"/v1/responses", http.Header{"Session-Id": {t.Name()}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = conn.Close()
				select {
				case <-peerDone:
				case <-time.After(10 * time.Second):
					t.Error("upstream connection was not released")
				}
			}()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			send := func(raw string) {
				t.Helper()
				if err := conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
					t.Fatal(err)
				}
			}
			read := func(kind, id string) ojson.Result {
				t.Helper()
				_, raw, err := conn.ReadMessage()
				got := ojson.ParseBytes(raw)
				responseID := got.Get("response.id").Str
				if responseID == "" {
					responseID = got.Get("response_id").Str
				}
				if err != nil || got.Get("type").Str != kind || responseID != id {
					t.Fatalf("want %s/%s, got %s, err=%v", kind, id, raw, err)
				}
				return got
			}
			send(`{"type":"response.create","model":"public-late-terminal-model","input":[{"role":"user","content":"first"}],"instructions":"baseline","client_metadata":{"cpa_session_instructions":"start"}}`)
			read("response.created", "A")
			read("response.completed", "A")
			send(`{"type":"response.create","previous_response_id":"A","input":[{"role":"user","content":"second"}],"client_metadata":{"cpa_session_instructions":"reuse"}}`)
			read("response.created", "B")
			if lateKind == "response.output_text.delta" {
				late := read(lateKind, "A")
				if late.Get("delta").Str != "late" || late.Get("extension").Raw != "9007199254740993" {
					t.Fatalf("old delta changed: %s", late.Raw)
				}
				send(`{"type":"response.interrupt","response_id":"B"}`)
			}
			_, output, err := conn.ReadMessage()
			if err != nil || ojson.GetBytes(output, "item.call_id").Str != "B-call" {
				t.Fatalf("missing actual B tool: %s %v", output, err)
			}
			wantLate := lateKind
			if wantLate == "response.done" {
				wantLate = "response.completed"
			}
			if lateKind != "" && lateKind != "response.output_text.delta" {
				late := read(wantLate, "A")
				wantOutputCount := int64(0)
				if lateKind == "response.in_progress" || lateKind == "response.queued" {
					wantOutputCount = 1
					if late.Get("response.output.0.call_id").Str != "A-call" {
						t.Fatalf("old lifecycle output changed: %s", late.Raw)
					}
				}
				if late.Get("response.output.#").Int() != wantOutputCount || late.Get("extension").Raw != "9007199254740993" {
					t.Fatalf("old terminal mixed with current B output: %s", late.Raw)
				}
			}
			if lateKind != "response.output_text.delta" {
				send(`{"type":"response.interrupt","response_id":"B"}`)
			}
			completed := read("response.completed", "B")
			if completed.Get("response.usage.total_tokens").Int() != 7 || completed.Get("response.output.0.call_id").Str != "B-call" {
				t.Fatalf("B output/usage changed by A: %s", completed.Raw)
			}
			send(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[{"type":"function_call_output","call_id":%q,"output":"verified"}],"client_metadata":{"cpa_session_instructions":"reuse"}}`, completed.Get("response.id").Str, completed.Get("response.output.0.call_id").Str))
			read("response.created", "C")
			read("response.completed", "C")
			if frames.Load() != 4 || connections.Load() != 1 {
				t.Fatalf("unexpected sends/connections %d/%d", frames.Load(), connections.Load())
			}
			if capture != nil {
				deadline := time.After(3 * time.Second)
				for {
					select {
					case record := <-capture.records:
						if record.AuthID != auth.ID || record.Detail.TotalTokens != 7 {
							continue
						}
						if record.ResponseModel != model {
							t.Fatalf("late event changed B's usage model: %q", record.ResponseModel)
						}
						if lateKind == "response.output_text.delta" && record.TTFT < 60*time.Millisecond {
							t.Fatalf("old delta claimed B's first token: TTFT=%s", record.TTFT)
						}
						return
					case <-deadline:
						t.Fatal("B usage was not published")
					}
				}
			}
		})
	}
}

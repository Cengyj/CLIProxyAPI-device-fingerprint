package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexDuplexExpiredTerminalKeepsCurrentInstructionReceipt(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		for _, lateKind := range []string{"response.completed", "response.done", "response.incomplete", "response.failed", "error"} {
			for _, beforeCreated := range []bool{false, true} {
				for _, lateOnFrame := range []int32{17, 65} {
					t.Run(fmt.Sprintf("%s/%s/before_created=%t/frame=%d", mode, lateKind, beforeCreated, lateOnFrame), func(t *testing.T) {
						var frames atomic.Int32
						peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if err != nil {
								t.Error(err)
								return
							}
							defer conn.Close()
							var firstID string
							for {
								_, _, err := conn.ReadMessage()
								if err != nil {
									return
								}
								n := frames.Add(1)
								id := fmt.Sprintf("response-%d", n)
								if n == 1 {
									firstID = id
								}
								send := func(kind, responseID string) {
									event := map[string]any{"type": kind, "response": map[string]any{"id": responseID, "status": "completed", "output": []any{}}}
									if kind == "error" {
										event = map[string]any{"type": kind, "response_id": responseID, "status": 400, "error": map[string]any{"type": "invalid_request_error", "message": "old response rejected"}}
									} else if kind == "response.failed" {
										event["response"].(map[string]any)["status"] = "failed"
										event["response"].(map[string]any)["error"] = map[string]any{"type": "invalid_request_error", "message": "old response rejected"}
									}
									if err := conn.WriteJSON(event); err != nil {
										t.Error(err)
									}
								}
								if n == lateOnFrame && beforeCreated {
									send(lateKind, firstID)
								}
								send("response.created", id)
								if n == lateOnFrame && !beforeCreated {
									// A terminal belonging to the prior response must not finish
									// this response or consume its instruction-chain receipt.
									send(lateKind, firstID)
								}
								send("response.completed", id)
							}
						}))
						defer peer.Close()
						exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}})
						exec.store = &codexWebsocketSessionStore{}
						defer exec.CloseExecutionSession(t.Name())
						auth := codexDeviceWSAuth(peer.URL)
						auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
						opts := managedInstructionsOptions(t)
						ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
						defer cancel()
						input := make(chan core.WebsocketInput, 1)
						ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
						result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"first","instructions":"baseline","client_metadata":{"session_id":"root","cpa_session_instructions":"start"}}`)}, opts)
						if err != nil {
							t.Fatal(err)
						}
						defer func() {
							cancel()
							for range result.Chunks {
							}
						}()
						wait := func(skipID string) string {
							t.Helper()
							for chunk := range result.Chunks {
								if chunk.Err != nil {
									t.Fatal(chunk.Err)
								}
								kind := ojson.GetBytes(chunk.Payload, "type").Str
								if kind == "error" && ojson.GetBytes(chunk.Payload, "response_id").Str != skipID {
									t.Fatalf("valid continuation rejected after a prior response's terminal: %s", chunk.Payload)
								}
								id := ojson.GetBytes(chunk.Payload, "response.id").Str
								if kind == "response.completed" && id != skipID {
									return id
								}
							}
							t.Fatal("stream ended before current completion")
							return ""
						}
						firstID := wait("")
						parentID := firstID
						for n := int32(2); n <= lateOnFrame+1; n++ {
							input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":"followup","client_metadata":{"cpa_session_instructions":"reuse"}}`, parentID))}
							parentID = wait(firstID)
							if parentID != fmt.Sprintf("response-%d", n) || frames.Load() != n {
								t.Fatalf("missing response %d, id=%q sent=%d", n, parentID, frames.Load())
							}
						}
					})
				}
			}
		}
	}
}

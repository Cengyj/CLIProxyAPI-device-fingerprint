package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexDuplexLateTerminalKeepsCurrentInstructionReceipt(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		for _, lateKind := range []string{"response.created", "response.completed", "response.done", "response.incomplete", "response.failed", "error"} {
			for _, beforeCreated := range []bool{false, true} {
				for _, lateOnFrame := range []int32{2, 3} {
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

// Response-local isolation must not hide a credential-wide rejection from the
// Manager, even when it names a retained response that has already completed.
func TestCodexDuplexLateTerminalCredentialFailure(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		for _, kind := range []string{"error", "response.failed"} {
			for _, status := range []int{401, 403, 429} {
				t.Run(fmt.Sprintf("%s/%s/%d", mode, kind, status), func(t *testing.T) {
					var connections, frames atomic.Int32
					done := make(chan struct{})
					peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						defer close(done)
						conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if err != nil {
							t.Error(err)
							return
						}
						defer conn.Close()
						connections.Add(1)
						_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
						for _, id := range []string{"old", "current"} {
							_, payload, err := conn.ReadMessage()
							if err != nil {
								t.Error(err)
								return
							}
							frames.Add(1)
							if id := ojson.GetBytes(payload, "client_metadata.session_id").Str; id == "" || id == "raw-session" {
								t.Error("positive convergence did not execute")
							}
							_ = conn.WriteJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": id}})
							if id == "old" {
								_ = conn.WriteJSON(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "output": []any{}}})
							}
						}
						errType := map[int]string{401: "authentication_error", 403: "permission_error", 429: "usage_limit_reached"}[status]
						errBody := map[string]any{"type": errType, "status": status, "message": "old credential rejection", "resets_in_seconds": 3600}
						payload := map[string]any{"type": kind, "response_id": "old", "status": status, "error": errBody}
						if kind == "response.failed" {
							payload = map[string]any{"type": kind, "response": map[string]any{"id": "old", "error": errBody}}
						}
						_ = conn.WriteJSON(payload)
						_, _, _ = conn.ReadMessage()
					}))
					defer peer.Close()
					cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}}
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{}
					manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
					manager.SetConfig(cfg)
					manager.SetRetryConfig(3, 30*time.Second, 0)
					manager.RegisterExecutor(exec)
					auth := codexDeviceWSAuth(peer.URL)
					auth.ID = t.Name()
					auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
					if _, err := manager.Register(t.Context(), auth); err != nil {
						t.Fatal(err)
					}
					const model = "late-terminal-credential-model"
					registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model}})
					defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					input := make(chan core.WebsocketInput, 1)
					ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
					result, err := manager.ExecuteStream(ctx, []string{"codex"}, core.Request{Model: model, Payload: []byte(`{"input":[],"client_metadata":{"session_id":"raw-session"}}`)}, managedInstructionsOptions(t))
					if err != nil {
						t.Fatal(err)
					}
					payloadSeen, terminalSeen := false, false
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							terminalSeen = true
							var coded interface{ StatusCode() int }
							var scoped interface{ IsRequestScoped() bool }
							if !errors.As(chunk.Err, &coded) || coded.StatusCode() != status || !payloadSeen {
								t.Errorf("original error/classification missing: %v, payload=%t", chunk.Err, payloadSeen)
							}
							if errors.As(chunk.Err, &scoped) && scoped.IsRequestScoped() {
								t.Error("credential error became request-scoped")
							}
							continue
						}
						event := ojson.GetBytes(chunk.Payload, "type").Str
						if event == "response.completed" {
							input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","previous_response_id":"old","input":[],"client_metadata":{"session_id":"raw-session"}}`)}
						}
						if event == kind {
							payloadSeen = true
						}
					}
					current, _ := manager.GetByID(auth.ID)
					state := current.ModelStates[model]
					if !terminalSeen || state == nil || state.LastError == nil || state.LastError.HTTPStatus != status || !state.Unavailable {
						t.Fatalf("credential failure not recorded: terminal=%t state=%+v", terminalSeen, state)
					}
					select {
					case <-done:
					case <-time.After(3 * time.Second):
						t.Fatal("upstream socket not released")
					}
					if connections.Load() != 1 || frames.Load() != 2 {
						t.Fatalf("unexpected replay/connections: sends=%d connections=%d", frames.Load(), connections.Load())
					}
				})
			}
		}
	}
}

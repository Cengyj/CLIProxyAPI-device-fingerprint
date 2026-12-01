package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestCodexNonduplexLateResponse(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		for _, path := range []string{"sync", "sse", "sse_buffered", "ws", "ws_buffered"} {
			for _, late := range []string{"failed", "item", "completed", "unauthorized", "forbidden", "quota"} {
				for _, before := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/%s/%s/before=%t", mode, path, late, before), func(t *testing.T) {
						var connections, frames atomic.Int32
						peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if err != nil {
								return
							}
							defer c.Close()
							connections.Add(1)
							send := func(s string) { _ = c.WriteMessage(websocket.TextMessage, []byte(s)) }
							for {
								if _, _, err = c.ReadMessage(); err != nil {
									return
								}
								n := frames.Add(1)
								lateEvent := ""
								switch late {
								case "unauthorized", "forbidden", "quota":
									code := map[string]int{"unauthorized": 401, "forbidden": 403, "quota": 429}[late]
									lateEvent = fmt.Sprintf(`{"type":"error","response_id":"A","status":%d,"error":{"type":"invalid_request_error","message":"old credential health"}}`, code)
								case "failed":
									lateEvent = `{"type":"response.failed","response":{"id":"A","status":"failed","error":{"type":"invalid_request_error","message":"old A failure"}}}`
								case "item":
									lateEvent = `{"type":"response.output_item.done","response_id":"A","output_index":0,"item":{"id":"old-item","type":"function_call","call_id":"old-call","name":"old_A_tool","arguments":"{}"}}`
								case "completed":
									lateEvent = `{"type":"response.completed","response":{"id":"A","status":"completed","output":[]}}`
								}
								id := "A"
								if n > 1 {
									id = "B"
								}
								if n == 2 && before {
									send(lateEvent)
								}
								send(fmt.Sprintf(`{"type":"response.created","response":{"id":%q}}`, id))
								if n == 2 && !before {
									send(lateEvent)
								}
								send(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","output":[]}}`, id))
							}
						}))
						defer peer.Close()
						cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, StreamBootstrapBuffering: strings.Contains(path, "buffered")}}
						e := NewCodexWebsocketsExecutor(cfg)
						e.store = &codexWebsocketSessionStore{}
						defer e.CloseExecutionSession(t.Name())
						auth := codexDeviceWSAuth(peer.URL)
						auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
						ctx, cancel := context.WithTimeout(usage.WithAPIKey(t.Context(), "nonduplex-probe"), 5*time.Second)
						defer cancel()
						if strings.HasPrefix(path, "ws") {
							ctx = core.WithDownstreamWebsocket(ctx)
						}
						opts := managedInstructionsOptions(t)
						opts.Metadata[core.CallerScopeMetadataKey] = session.CallerScope("nonduplex-probe")
						run := func(n int) (string, string, error) {
							req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"next","client_metadata":{"session_id":"root"}}`)}
							if path == "sync" {
								r, err := e.Execute(ctx, auth, req, opts)
								return ojson.GetBytes(r.Payload, "id").Str, string(r.Payload), err
							}
							r, err := e.ExecuteStream(ctx, auth, req, opts)
							if err != nil {
								return "", "", err
							}
							var final, all string
							for chunk := range r.Chunks {
								if chunk.PriorResponse {
									if !strings.HasPrefix(path, "ws") {
										t.Fatal("HTTP response contained an earlier exchange")
									}
									continue
								}
								if chunk.Err != nil {
									return final, all, chunk.Err
								}
								for _, line := range strings.Split(string(chunk.Payload), "\n") {
									line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
									if ojson.Get(line, "type").Str == "response.completed" {
										final = ojson.Get(line, "response.id").Str
										all = line
									}
								}
							}
							return final, all, nil
						}
						if id, _, err := run(1); err != nil || id != "A" {
							t.Fatalf("setup A: id=%s err=%v", id, err)
						}
						id, final, err := run(2)
						if connections.Load() != 1 || frames.Load() != 2 {
							t.Fatalf("did not reuse actual WS: connections=%d frames=%d", connections.Load(), frames.Load())
						}
						t.Logf("OBSERVED final_id=%q err=%v old_item_in_final=%t connections=%d frames=%d", id, err, strings.Contains(final, "old_A_tool"), connections.Load(), frames.Load())
						if late == "unauthorized" || late == "forbidden" || late == "quota" {
							var status interface{ StatusCode() int }
							want := map[string]int{"unauthorized": 401, "forbidden": 403, "quota": 429}[late]
							if !errors.As(err, &status) || status.StatusCode() != want {
								t.Fatalf("lost old credential health: %v want=%d", err, want)
							}
							return
						}
						if err != nil || id != "B" || strings.Contains(final, "old_A_tool") {
							t.Fatalf("late A polluted B: final_id=%q err=%v final=%s", id, err, final)
						}
					})
				}
			}
		}
	}
}

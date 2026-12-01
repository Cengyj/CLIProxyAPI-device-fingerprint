package openai

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
)

func TestResponsesWebsocketToolPendingIgnoresOldResponseEvent(t *testing.T) {
	for _, private := range []bool{false, true} {
		for _, kind := range []string{"error", "response.failed", "response.output_item.added", "response.output_item.done", "response.in_progress", "response.queued"} {
			for _, identified := range []bool{true, false} {
				t.Run(fmt.Sprintf("private=%t/%s/identified=%t", private, kind, identified), func(t *testing.T) {
					result := make(chan error, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						conn, err := responsesWebsocketUpgrader.Upgrade(w, r, nil)
						if err != nil {
							result <- err
							return
						}
						defer conn.Close()
						ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
						ctx.Request = r
						plan := &responsesWebsocketToolPlan{}
						attempt := &responsesWebsocketToolAttempt{turn: newResponsesWebsocketToolCacheTurn("current")}
						if private {
							attempt.owner = "actual-converged-owner"
						}
						plan.active.Store(attempt)
						data := make(chan []byte, 4)
						data <- []byte(`{"type":"response.created","response":{"id":"current"}}`)
						data <- []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"current-call","name":"lookup","arguments":"{}"}}`)
						id := ""
						if identified {
							id = "old"
						}
						if strings.HasPrefix(kind, "response.output_item.") {
							data <- []byte(fmt.Sprintf(`{"type":%q,"response_id":%q,"output_index":0,"item":{"type":"function_call","call_id":"old-call","name":"lookup","arguments":"{}"}}`, kind, id))
						} else if kind == "response.in_progress" || kind == "response.queued" {
							data <- []byte(fmt.Sprintf(`{"type":%q,"response":{"id":%q,"status":%q,"output":[{"type":"function_call","call_id":"old-call","name":"lookup","arguments":"{}"}]}}`, kind, id, strings.TrimPrefix(kind, "response.")))
						} else {
							data <- []byte(fmt.Sprintf(`{"type":%q,"status":400,"error":{"type":"invalid_request_error","message":"old failure"},"response":{"id":%q,"output":[{"type":"function_call","call_id":"old-call","name":"lookup","arguments":"{}"}]}}`, kind, id))
						}
						data <- []byte(`{"type":"response.completed","response":{"id":"current","output":[]}}`)
						close(data)
						errs := make(chan *interfaces.ErrorMessage)
						close(errs)
						_, completedID, pending, errMsg, err := (*OpenAIResponsesAPIHandler)(nil).forwardResponsesWebsocket(
							ctx, newResponsesWebsocketWriter(conn), func(...interface{}) {}, data, errs,
							newInMemoryWebsocketTimelineLog(), "socket", responsesWebsocketForwardOptions{
								toolPlan: plan, duplexStream: func() bool { return true },
							})
						want := []string{"current-call"}
						if !private || !identified {
							want = append(want, "old-call") // Preserve the unqualified legacy path.
						}
						if errMsg != nil || !errors.Is(err, websocket.ErrCloseSent) || completedID != "current" || !slices.Equal(pending, want) {
							result <- fmt.Errorf("completion=%q pending=%v want=%v errMsg=%v err=%v", completedID, pending, want, errMsg, err)
							return
						}
						result <- nil
					}))
					defer server.Close()
					conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					for range 4 {
						if _, _, err := conn.ReadMessage(); err != nil {
							t.Fatal(err)
						}
					}
					if err := <-result; err != nil {
						t.Fatal(err)
					}
				})
			}
		}
	}
}

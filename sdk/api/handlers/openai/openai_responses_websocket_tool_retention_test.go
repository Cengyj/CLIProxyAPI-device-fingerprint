package openai

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
)

func TestResponsesWebsocketDuplexReleasesFallbackToolTurn(t *testing.T) {
	for _, private := range []bool{false, true} {
		for _, duplex := range []bool{false, true} {
			for _, created := range []bool{false, true} {
				t.Run(fmt.Sprintf("private=%t/duplex=%t/created=%t", private, duplex, created), func(t *testing.T) {
					const rounds = 128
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
						attempt := &responsesWebsocketToolAttempt{turn: newResponsesWebsocketToolCacheTurn("fallback")}
						attempt.turn.recordRawItem("function_call_output", "input-call", []byte(`{"type":"function_call_output","call_id":"input-call","output":"ok"}`))
						if private {
							attempt.owner = "selected-private-owner"
						}
						plan.active.Store(attempt)
						data := make(chan []byte, rounds*2)
						for n := range rounds {
							if created {
								data <- []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":"r-%d"}}`, n))
							}
							data <- []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"r-%d","output":[{"type":"function_call","call_id":"call-%d","name":"lookup","arguments":"{}"}]}}`, n, n))
						}
						close(data)
						errs := make(chan *interfaces.ErrorMessage)
						close(errs)
						_, completedID, _, errMsg, err := (*OpenAIResponsesAPIHandler)(nil).forwardResponsesWebsocket(
							ctx, newResponsesWebsocketWriter(conn), func(...interface{}) {}, data, errs,
							newInMemoryWebsocketTimelineLog(), "socket", responsesWebsocketForwardOptions{
								toolPlan: plan, duplexStream: func() bool { return duplex },
							})
						if errMsg != nil || duplex && !errors.Is(err, websocket.ErrCloseSent) || !duplex && err != nil || completedID != fmt.Sprintf("r-%d", rounds-1) {
							result <- fmt.Errorf("completion=%q errMsg=%v err=%v", completedID, errMsg, err)
							return
						}
						if duplex {
							if attempt.turn != nil {
								result <- fmt.Errorf("duplex retained fallback turn with %d calls", len(attempt.turn.calls))
								return
							}
						} else if attempt.turn == nil || len(attempt.turn.calls) != rounds || len(attempt.turn.outputs) != 1 {
							result <- errors.New("fallback or legacy tool repair state was discarded")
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
					_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
					frames := rounds
					if created {
						frames *= 2
					}
					for range frames {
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

package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// Both messages fit individually but not together in the read budget. Pings
// are parser barriers: observing the second ping proves both messages were
// consumed from the wire. With no downstream consumption that must wait.
func TestConvergedWebsocketReadQueueBackpressure(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		enabled, cancel, oversized, whitespace bool
	}{
		{name: "off"},
		{name: "bounded", enabled: true},
		{name: "cancel_full", enabled: true, cancel: true},
		{name: "oversized", enabled: true, oversized: true},
		{name: "leading_whitespace", enabled: true, whitespace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			size := 3 << 20
			if tc.oversized {
				size = 6 << 20
			}
			payload := []byte(`{"type":"response.output_text.delta","extension":9007199254740993,"delta":"` + strings.Repeat("x", size) + `"}`)
			if tc.whitespace {
				payload = []byte(strings.Repeat(" ", size) + `{"type":"response.output_text.delta","delta":"small"}`)
			}
			firstPing, secondPing, secondSent := make(chan struct{}), make(chan struct{}), make(chan struct{})
			peerDone := make(chan struct{})
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(peerDone)
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				for n := 1; n <= 2; n++ {
					if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
						return
					}
					if n == 2 {
						close(secondSent)
					}
					if err := conn.WriteControl(websocket.PingMessage, []byte(fmt.Sprint(n)), time.Now().Add(3*time.Second)); err != nil {
						return
					}
				}
				_, _, _ = conn.ReadMessage()
			}))
			defer peer.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(peer.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			exec := NewCodexWebsocketsExecutor(nil)
			sess := &codexWebsocketSession{conn: conn, connCloser: newWebsocketConnectionCloser(conn), device: codexWebsocketDeviceSnapshot{policy: helps.CodexDevicePolicy{Enabled: tc.enabled}}}
			sess.configureConn(conn)
			conn.SetPingHandler(func(data string) error {
				if data == "1" {
					close(firstPing)
				} else {
					close(secondPing)
				}
				return nil
			})
			readCh := sess.activate(conn)
			loopDone := make(chan struct{})
			go func() { defer close(loopDone); exec.readUpstreamLoop(sess, conn) }()
			defer func() {
				sess.clearActive(conn, readCh)
				_ = conn.Close()
				select {
				case <-loopDone:
				case <-time.After(3 * time.Second):
					t.Error("read loop did not exit")
				}
				select {
				case <-peerDone:
				case <-time.After(3 * time.Second):
					t.Error("peer did not exit")
				}
			}()
			await := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Fatal("wire barrier not reached")
				}
			}
			await(firstPing)
			await(secondSent)
			if tc.enabled {
				select {
				case <-secondPing:
					t.Error("read queue retained two 3 MiB payloads without consumption")
				case <-time.After(100 * time.Millisecond): // Prove backpressure while the consumer is deliberately paused.
				}
			} else {
				await(secondPing) // Off retains its established buffering contract.
			}
			if tc.cancel {
				return
			} // The deferred shutdown must release the budget wait without draining.
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			for range 2 {
				_, got, err := readCodexWebsocketMessage(ctx, sess, conn, readCh)
				if err != nil || !bytes.Equal(got, bytes.TrimSpace(payload)) {
					t.Fatalf("large event changed or failed: bytes=%d err=%v", len(got), err)
				}
			}
			await(secondPing)
		})
	}
}

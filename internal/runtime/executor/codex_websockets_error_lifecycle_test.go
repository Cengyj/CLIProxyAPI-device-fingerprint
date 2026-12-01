package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/gorilla/websocket"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexDeliveryLifecycle struct {
	cancel           context.CancelFunc
	ended, preserved bool
}

func (*codexDeliveryLifecycle) Bind(func() error) error { return nil }
func (l *codexDeliveryLifecycle) End(string) {
	l.ended = true
	l.cancel()
}
func (l *codexDeliveryLifecycle) EndWebsocketTurn(context.Context, string) {
	l.ended, l.preserved = true, true
}

func TestCodexWebsocketErrorPreservesDeliveringLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		downstream, notify, wantPreserved bool
		err                               error
	}{
		{name: "public upstream failure", downstream: true, err: errors.New("upstream rejected"), wantPreserved: true},
		{name: "public idle notification", downstream: true, notify: true, err: errors.New("disconnected")},
		{name: "normal local compaction", downstream: true},
		{name: "direct executor failure", err: errors.New("upstream rejected")},
		{name: "transport failure", notify: true, err: &cliproxyexecutor.UpstreamWebsocketTurnError{}, wantPreserved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.downstream {
				ctx = cliproxyexecutor.WithDownstreamWebsocket(ctx)
			}
			lifecycle := &codexDeliveryLifecycle{cancel: cancel}
			conn := &websocket.Conn{}
			sess := &codexWebsocketSession{conn: conn, lifecycle: lifecycle, turnContext: ctx}
			NewCodexWebsocketsExecutor(nil).invalidateUpstreamConnWithNotify(sess, conn, tc.name, tc.err, tc.notify)
			if !lifecycle.ended || lifecycle.preserved != tc.wantPreserved {
				t.Fatalf("ended=%t preserved=%t, want preserved=%t", lifecycle.ended, lifecycle.preserved, tc.wantPreserved)
			}
			if (ctx.Err() == nil) != tc.wantPreserved {
				t.Fatalf("context error=%v, want preserved=%t", ctx.Err(), tc.wantPreserved)
			}
			if sess.conn != nil || sess.lifecycle != nil || sess.turnContext != nil {
				t.Fatal("closed connection retained lifecycle ownership")
			}
		})
	}
}

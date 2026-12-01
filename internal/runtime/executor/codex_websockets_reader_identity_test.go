package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// A success event's response_id alias can identify a late frame for the
// convergence observer, but it has never established the active control ID.
// In particular, enabling that observer must not change the off contract.
func TestCodexOffReaderSuccessAliasCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, event, wantID string
		created, terminal   bool
	}{
		{name: "created_alias", event: `{"type":"response.created","response_id":"r1"}`},
		{name: "completed_alias", event: `{"type":"response.completed","response_id":"r1","response":{"output":[]}}`, created: true, wantID: "r1"},
		{name: "done_alias", event: `{"type":"response.done","response_id":"r1"}`, created: true, wantID: "r1"},
		{name: "incomplete_alias", event: `{"type":"response.incomplete","response_id":"r1"}`, created: true, wantID: "r1"},
		{name: "failed_alias", event: `{"type":"response.failed","response_id":"r1"}`, created: true, wantID: "r1", terminal: true},
		{name: "error_alias", event: `{"type":"error","response_id":"r1"}`, created: true, wantID: "r1", terminal: true},
		{name: "completed_nested", event: `{"type":"response.completed","response":{"id":"r1","output":[]}}`, created: true, wantID: "r1", terminal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := []string{tc.event}
			if tc.created {
				messages = append([]string{`{"type":"response.created","response":{"id":"r1"}}`}, messages...)
			}
			sess, events := runCodexReaderIdentityMessages(t, false, messages)
			for _, event := range events {
				if event.outcome != nil {
					t.Fatal("off reader allocated a convergence observation")
				}
			}
			sess.activeMu.Lock()
			gotID, terminal := sess.activeResponseID, sess.activeResponseTerminal
			sess.activeMu.Unlock()
			if gotID != tc.wantID || terminal != tc.terminal {
				t.Fatalf("active=%q terminal=%t, want active=%q terminal=%t", gotID, terminal, tc.wantID, tc.terminal)
			}
		})
	}
}

func TestConvergedReaderObservesPriorAliasWithoutChangingActiveResponse(t *testing.T) {
	for _, kind := range []string{"response.created", "response.output_text.delta", "response.completed"} {
		t.Run(kind, func(t *testing.T) {
			sess, events := runCodexReaderIdentityMessages(t, true, []string{
				`{"type":"response.created","response":{"id":"r1"}}`,
				`{"type":"response.completed","response":{"id":"r1","output":[]}}`,
				`{"type":"response.created","response":{"id":"r2"}}`,
				`{"type":"` + kind + `","response_id":"r1"}`,
			})
			if !events[len(events)-1].previouslyTerminal() {
				t.Fatal("late alias lost its read-time terminal observation")
			}
			if events[1].previouslyTerminal() {
				t.Fatal("first terminal was observed after its history update")
			}
			sess.activeMu.Lock()
			gotID, terminal := sess.activeResponseID, sess.activeResponseTerminal
			sess.activeMu.Unlock()
			if gotID != "r2" || terminal {
				t.Fatalf("late alias changed active response: id=%q terminal=%t", gotID, terminal)
			}
		})
	}
}

func TestConvergedReaderRetainsTerminalAliasObservation(t *testing.T) {
	for _, kind := range []string{"response.completed", "response.done", "response.incomplete"} {
		for _, intervening := range []int{0, 65, codexTerminalHistoryEntries} {
			t.Run(fmt.Sprintf("%s/intervening=%d", kind, intervening), func(t *testing.T) {
				messages := []string{
					`{"type":"response.created","response":{"id":"r1"}}`,
					`{"type":"` + kind + `","response_id":"r1"}`,
				}
				for n := range intervening {
					messages = append(messages,
						fmt.Sprintf(`{"type":"response.created","response":{"id":"between-%d"}}`, n),
						fmt.Sprintf(`{"type":"response.completed","response":{"id":"between-%d","output":[]}}`, n),
					)
				}
				messages = append(messages,
					`{"type":"response.created","response":{"id":"r2"}}`,
					`{"type":"response.output_text.delta","response_id":"r1","delta":"late"}`,
				)
				sess, events := runCodexReaderIdentityMessages(t, true, messages)
				created, late := events[len(events)-2], events[len(events)-1]
				if intervening < codexTerminalHistoryEntries {
					if !late.previouslyTerminal() {
						t.Fatal("terminal alias no longer protects the next response from late frames")
					}
				} else if late.previouslyTerminal() || !late.historyIncomplete() {
					t.Fatal("expired terminal alias did not preserve incomplete-history evidence")
				}
				owner := codexWebsocketResponseOwner{enabled: true}
				if owner.observe(created) != codexCurrentResponse || owner.observe(late) != codexPriorResponse {
					t.Fatal("late alias was assigned to the current response")
				}
				sess.activeMu.Lock()
				gotID, terminal := sess.activeResponseID, sess.activeResponseTerminal
				sess.activeMu.Unlock()
				if gotID != "r2" || terminal {
					t.Fatalf("late alias changed active response: id=%q terminal=%t", gotID, terminal)
				}
			})
		}
	}
}

func runCodexReaderIdentityMessages(t *testing.T, protected bool, messages []string) (*codexWebsocketSession, []codexWebsocketRead) {
	t.Helper()
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		for _, payload := range messages {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, _ = conn.ReadMessage()
	}))
	t.Cleanup(peer.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(peer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := NewCodexWebsocketsExecutor(nil)
	sess := &codexWebsocketSession{conn: conn, connCloser: newWebsocketConnectionCloser(conn)}
	sess.device.policy.Enabled = protected
	sess.configureConn(conn)
	ch := sess.activate(conn)
	done := make(chan struct{})
	go func() { defer close(done); exec.readUpstreamLoop(sess, conn) }()
	t.Cleanup(func() {
		sess.clearActive(conn, ch)
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("reader did not exit")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	events := make([]codexWebsocketRead, 0, len(messages))
	for range messages {
		event := readCodexWebsocketEvent(ctx, sess, conn, ch)
		if err := event.err(); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return sess, events
}

//go:build linux && codexdeviceaudit && codexdeviceisolation

package serviceaudit

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The upstream cannot see downstream keys. Pair the peer's own response IDs
// with what each authenticated client received, then verify each continuation
// on that same upstream socket with its client-specific tool output.
func TestRunningServiceConcurrentCallers(t *testing.T) {
	const secondKey = "audit-local-client-v2"
	const session = "shared-incoming-session"
	const endpoint = "ws://127.0.0.1:8317/v1/responses"
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 10 * time.Second}}
	t.Cleanup(a.client.CloseIdleConnections)
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	credential := object{"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a", "chatgpt_user_id": "member-one", "plan_type": "self_serve_business_prolite", "prefix": "one", "expired": "2099-01-01T00:00:00Z", "websockets": true}
	check(t, os.WriteFile(filepath.Join(dir, "one.json"), jsonBytes(credential), 0600))
	a.config("off", secondKey)
	a.start()
	defer a.stop()
	if socket, response, err := websocket.DefaultDialer.Dial(endpoint, nil); err == nil {
		_ = socket.Close()
		t.Fatal("unauthenticated probe unexpectedly obtained a public WebSocket")
	} else if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("public WebSocket authentication check: %v", err)
	} else {
		_ = response.Body.Close()
	}
	for _, phase := range []struct{ name, mode string }{{"off", "off"}, {"device", "device"}, {"rollback", "off"}} {
		t.Run(phase.name, func(t *testing.T) {
			a.config(phase.mode, secondKey)
			isolationReady(t, a, phase.mode)
			var conversations []*isolationConversation
			for caller, apiKey := range []string{key, secondKey} {
				for socketIndex := range 2 {
					h := headers(session)
					h.Set("Authorization", "Bearer "+apiKey)
					socket, _, err := websocket.DefaultDialer.Dial(endpoint, h)
					check(t, err)
					t.Cleanup(func() { _ = socket.Close() })
					conversations = append(conversations, &isolationConversation{
						session: session, callerMarker: fmt.Sprintf("caller-%d/socket-%d", caller+1, socketIndex+1),
						credential: isolationAccounts[0], ws: true, socket: socket,
					})
				}
			}
			a.peer.Lock()
			before := len(a.peer.records)
			a.peer.Unlock()
			handshakes := a.peer.handshakes.Load()
			runIsolationRound(t, a, conversations, 0)
			clients := make(map[string]*isolationConversation)
			calls := make(map[string]bool)
			for _, c := range conversations {
				c.parent, _ = c.first["id"].(string)
				item := output(t, c.first)
				c.call, _ = item["call_id"].(string)
				if c.parent == "" || clients[c.parent] != nil || item["type"] != "function_call" || c.call == "" || calls[c.call] {
					t.Fatalf("%s did not receive a distinct parent and call", c.callerMarker)
				}
				clients[c.parent], calls[c.call] = c, true
			}
			runIsolationRound(t, a, conversations, 1)
			a.peer.Lock()
			records := append([]trace(nil), a.peer.records[before:]...)
			a.peer.Unlock()
			if len(records) != len(conversations)*2 || a.peer.handshakes.Load()-handshakes != int64(len(conversations)) {
				t.Fatalf("frames=%d new handshakes=%d", len(records), a.peer.handshakes.Load()-handshakes)
			}
			sockets := make(map[int64]*isolationConversation)
			completed := make(map[*isolationConversation]bool)
			finalIDs := make(map[string]bool)
			for _, tr := range records {
				if tr.Rejection != "" || len(tr.Events) == 0 {
					t.Fatalf("peer rejected frame on %d: %s", tr.Connection, tr.Rejection)
				}
				response := tr.Events[len(tr.Events)-1]["response"].(object)
				id, _ := response["id"].(string)
				c, turn := clients[id], 0
				if c == nil {
					c, turn = sockets[tr.Connection], 1
				}
				if c == nil {
					t.Fatalf("orphan response %s on %d", id, tr.Connection)
				}
				b := isolationFields(t, tr, c, phase.mode)
				if b["prompt_cache_key"] != session {
					t.Fatalf("%s unexpectedly changed cache key", c.callerMarker)
				}
				items := asList(b["input"])
				if len(items) != 1 {
					t.Fatalf("%s expected one item for turn %d, got %d", c.callerMarker, turn, len(items))
				}
				item := items[0].(object)
				if turn == 0 {
					issued, _ := response["output"].([]object)
					if sockets[tr.Connection] != nil || item["content"] != c.callerMarker || b["previous_response_id"] != nil ||
						len(issued) != 1 || issued[0]["type"] != "function_call" || issued[0]["call_id"] != c.call {
						t.Fatalf("%s mismatched initial input, socket or issued call", c.callerMarker)
					}
					sockets[tr.Connection] = c
				} else {
					if id == "" || id != c.second["id"] || completed[c] || finalIDs[id] || output(t, c.second)["type"] != "message" ||
						b["previous_response_id"] != c.parent || item["type"] != "function_call_output" || item["call_id"] != c.call || item["output"] != c.callerMarker {
						t.Fatalf("%s mismatched continuation, tool output or delivery", c.callerMarker)
					}
					completed[c], finalIDs[id] = true, true
				}
				entry := object{"phase": phase.name, "mode": phase.mode, "downstream": c.callerMarker, "credential": c.credential.alias, "turn": turn + 1, "inbound_session": session, "inbound_request_id": headers(session).Get("X-Client-Request-Id"), "issued_parent": c.parent, "issued_call": c.call, "input": c.inputs[turn], "client_events": c.events[turn], "wire": tr}
				writeJSON(t, "/evidence/caller-wire.jsonl", entry)
			}
			if len(sockets) != len(conversations) || len(completed) != len(conversations) {
				t.Fatalf("expected %d independent completed conversations, got sockets=%d completed=%d", len(conversations), len(sockets), len(completed))
			}
		})
	}
}

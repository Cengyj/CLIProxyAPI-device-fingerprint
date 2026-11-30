//go:build linux && codexdeviceaudit && codexdeviceisolation

package serviceaudit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const secondCallerKey = "audit-local-client-v2"

func newCallerAudit(t *testing.T) *audit {
	t.Helper()
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 10 * time.Second}}
	t.Cleanup(a.client.CloseIdleConnections)
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	credential := object{"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a", "chatgpt_user_id": "member-one", "plan_type": "self_serve_business_prolite", "prefix": "one", "expired": "2099-01-01T00:00:00Z", "websockets": true}
	check(t, os.WriteFile(filepath.Join(dir, "one.json"), jsonBytes(credential), 0600))
	return a
}

// The upstream cannot see downstream keys. Pair the peer's own response IDs
// with what each authenticated client received, then verify each continuation
// on that same upstream socket with its client-specific tool output.
func TestRunningServiceConcurrentCallers(t *testing.T) {
	const session = "shared-incoming-session"
	const endpoint = "ws://127.0.0.1:8317/v1/responses"
	a := newCallerAudit(t)
	a.config("off", secondCallerKey)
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
			a.config(phase.mode, secondCallerKey)
			isolationReady(t, a, phase.mode)
			var conversations []*isolationConversation
			for caller, apiKey := range []string{key, secondCallerKey} {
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

const collidingCallID = "call_shared_by_all_sockets"

type activeCallerTurn struct {
	marker, responseID string
}

// After issuing a tool call on each socket, keep all tool-output turns active.
// The output marker must belong to the socket that received the initial call.
func callerOwnershipPeer(peer *receiver) func(owner, object) ([]object, string) {
	active := make(map[int64]activeCallerTurn)
	return func(who owner, body object) ([]object, string) {
		turn := active[who.socket]
		if body["type"] == "response.interrupt" {
			if turn.responseID == "" || body["response_id"] != turn.responseID || body["event_id"] != turn.marker {
				return nil, "interrupt targeted a different caller or response"
			}
			delete(active, who.socket)
			return []object{{"type": "response.incomplete", "response": object{
				"id": turn.responseID, "status": "incomplete", "incomplete_details": object{"reason": "interrupted"}, "output": []object{},
			}}}, ""
		}

		items := asList(body["input"])
		if len(items) != 1 {
			return nil, "expected one input item"
		}
		item, _ := items[0].(object)
		events, rejection := peer.reply(who, body)
		if rejection != "" {
			return nil, rejection
		}
		response := events[len(events)-1]["response"].(object)
		id := response["id"].(string)
		if item["type"] == "function_call_output" {
			if turn.marker == "" || item["output"] != turn.marker || body["previous_response_id"] != turn.responseID {
				return nil, "tool output belongs to a different caller or parent"
			}
			turn.responseID = id
			active[who.socket] = turn
			return events[:1], "" // wait for the owner's interrupt
		}
		marker, _ := item["content"].(string)
		exchange := peer.responses[id]
		if marker == "" || exchange == nil || turn.marker != "" {
			return nil, "unexpected initial tool request"
		}
		exchange.call = collidingCallID
		call := response["output"].([]object)[0]
		call["call_id"] = collidingCallID
		call["arguments"] = string(jsonBytes(object{"owner": marker}))
		active[who.socket] = activeCallerTurn{marker: marker, responseID: id}
		return events, ""
	}
}

func readCallerEvent(t *testing.T, socket *websocket.Conn, want string) string {
	t.Helper()
	check(t, socket.SetReadDeadline(time.Now().Add(5*time.Second)))
	var event struct {
		Type     string
		Response struct{ ID string }
	}
	check(t, socket.ReadJSON(&event))
	if event.Type != want {
		t.Fatalf("expected %s, received %s", want, event.Type)
	}
	return event.Response.ID
}

func TestRunningServiceCallerOwnership(t *testing.T) {
	const session = "session-shared-by-all-callers"
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			a := newCallerAudit(t)
			a.peer.Lock()
			a.peer.websocketReply = callerOwnershipPeer(a.peer)
			a.peer.Unlock()
			a.config(mode, secondCallerKey)
			a.start()
			t.Cleanup(a.stop)

			var clients []*isolationConversation
			for i, apiKey := range []string{key, key, secondCallerKey, secondCallerKey} {
				h := headers(session)
				h.Set("Authorization", "Bearer "+apiKey)
				socket, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8317/v1/responses", h)
				check(t, err)
				t.Cleanup(func() { _ = socket.Close() })
				clients = append(clients, &isolationConversation{session: session, callerMarker: fmt.Sprintf("caller-%d", i+1), credential: isolationAccounts[0], ws: true, socket: socket})
			}
			runIsolationRound(t, a, clients, 0)
			active := make([]string, len(clients))
			for i, c := range clients {
				call := output(t, c.first)
				var args struct{ Owner string }
				raw, _ := call["arguments"].(string)
				check(t, json.Unmarshal([]byte(raw), &args))
				if call["call_id"] != collidingCallID || args.Owner != c.callerMarker {
					t.Fatalf("%s received another caller's arguments or a different call ID", c.callerMarker)
				}
				b := isolationInputs(c)
				b["type"] = "response.create"
				b["previous_response_id"] = c.first["id"]
				b["input"] = []object{{"type": "function_call_output", "call_id": collidingCallID, "output": c.callerMarker}}
				check(t, c.socket.WriteJSON(b))
				active[i] = readCallerEvent(t, c.socket, "response.created")
			}
			seen := make(map[string]bool)
			for _, id := range active {
				if id == "" || seen[id] {
					t.Fatal("expected independently addressable active turns")
				}
				seen[id] = true
			}
			interrupt := func(c *isolationConversation, id string) {
				check(t, c.socket.WriteJSON(object{"type": "response.interrupt", "response_id": id, "event_id": c.callerMarker}))
			}
			for _, other := range []int{1, 2} { // another socket on this key, then another key
				interrupt(clients[0], active[other])
				readCallerEvent(t, clients[0].socket, "error")
			}
			for i, c := range clients {
				interrupt(c, active[i])
				if id := readCallerEvent(t, c.socket, "response.incomplete"); id != active[i] {
					t.Fatalf("%s received terminal event for %q", c.callerMarker, id)
				}
			}
			a.peer.Lock()
			records := append([]trace(nil), a.peer.records...)
			a.peer.Unlock()
			for _, tr := range records {
				if tr.Rejection != "" {
					t.Fatalf("unexpected frame reached upstream socket %d: %s", tr.Connection, tr.Rejection)
				}
				writeJSON(t, "/evidence/caller-ownership.jsonl", object{"mode": mode, "wire": tr})
			}
			if len(records) != 3*len(clients) || a.peer.handshakes.Load() != int64(len(clients)) {
				t.Fatalf("received %d upstream frames and %d handshakes, wanted 3 frames per socket", len(records), a.peer.handshakes.Load())
			}
		})
	}
}

//go:build linux && codexdeviceaudit && codexdeviceisolation

package serviceaudit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type isolationAccount struct {
	alias, account, override, explicit, expectedID string
}

const sharedInstallation = "9cc86741-75d5-42ba-a9fc-28599768d29e"

// The automatic IDs are the previously captured values for these synthetic members.
var isolationAccounts = []isolationAccount{
	{"one", "workspace-a", "", "", "58983c6b-edd0-42c5-905c-5a3b3beb2175"},
	{"two", "workspace-a", "", "", "f660b42f-b9d8-4b90-adb9-eff1c26b212d"},
	{"three", "workspace-a", "off", "", ""},
	{"four", "workspace-a", "device", sharedInstallation, sharedInstallation},
	{"outside", "workspace-b", "device", sharedInstallation, sharedInstallation},
}

type isolationConversation struct {
	session       string
	credential    isolationAccount
	ws            bool
	socket        *websocket.Conn
	first, second object
	inputs        [2]object
	events        [2][]json.RawMessage
	parent, call  string
}

func (c *isolationConversation) send(a *audit, input object, turn int) (object, error) {
	var raw []byte
	var err error
	if c.ws {
		input["type"] = "response.create"
		if c.socket == nil {
			c.socket, _, err = websocket.DefaultDialer.Dial("ws://127.0.0.1:8317/v1/responses", headers(c.session))
			if err != nil {
				return nil, err
			}
		}
		if err := c.socket.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return nil, err
		}
		if err := c.socket.WriteJSON(input); err != nil {
			return nil, err
		}
		for {
			_, frame, err := c.socket.ReadMessage()
			if err != nil {
				return nil, err
			}
			c.events[turn] = append(c.events[turn], json.RawMessage(frame))
			var event struct {
				Type     string
				Response json.RawMessage
				Error    json.RawMessage
			}
			if err := json.Unmarshal(frame, &event); err != nil {
				return nil, err
			}
			switch event.Type {
			case "response.completed":
				raw = event.Response
			case "error", "response.failed":
				return nil, fmt.Errorf("websocket %s: %s", event.Type, event.Error)
			default:
				continue
			}
			break
		}
	} else {
		raw, err = a.http("/v1/responses", input)
		if err != nil {
			return nil, err
		}
	}
	var result object
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if result["status"] != "completed" {
		return nil, fmt.Errorf("unexpected response: %s", raw)
	}
	return result, nil
}

func isolationInputs(c *isolationConversation) object {
	b := payload(c.session)
	b["model"] = c.credential.alias + "/" + model
	return b
}

// Each of the two rounds is a barrier. All parents and calls exist before any
// client submits a tool result, including conversations with the same public UUID.
func runIsolationRound(t *testing.T, a *audit, conversations []*isolationConversation, turn int) {
	t.Helper()
	var group sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, len(conversations))
	for _, c := range conversations {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			body := isolationInputs(c)
			if turn == 0 && c.second != nil {
				// A replacement transcript retains the last assistant message. The
				// following client turn uses the newly issued socket-bound parent.
				previous := asList(c.second["output"])[0].(object)
				body["input"] = []object{previous, body["input"].([]object)[0]}
			}
			if turn == 1 {
				firstItem := asList(c.first["output"])[0].(object)
				callback := object{"type": "function_call_output", "call_id": c.call, "output": c.session}
				body["previous_response_id"] = c.parent
				body["input"] = []object{callback}
				if !c.ws {
					history := slices.Clone(c.inputs[0]["input"].([]object))
					body["input"] = append(history, firstItem, callback)
				}
			}
			c.events[turn] = nil
			c.inputs[turn] = body
			result, err := c.send(a, body, turn)
			if err != nil {
				errs <- fmt.Errorf("%s: %w", c.session, err)
				return
			}
			if turn == 1 {
				c.second = result
			} else {
				c.first = result
			}
		}()
	}
	close(start)
	group.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if t.Failed() {
		t.FailNow()
	}
}

func isolationReady(t *testing.T, a *audit, mode string, inject bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		a.peer.Lock()
		before := len(a.peer.records)
		a.peer.Unlock()
		b := payload("config-ready")
		b["model"] = "one/" + model
		delete(b, "tools")
		_, err := a.http("/v1/responses", b)
		a.peer.Lock()
		ready := false
		if err == nil && len(a.peer.records) == before+1 {
			tr := a.peer.records[before]
			want := "client-device"
			if mode == "device" {
				want = isolationAccounts[0].expectedID
			}
			header := ""
			if inject {
				header = want
			}
			ready = tr.Header.Get("Authorization") == "alias:one" && bodyID(tr) == want && tr.Header.Get(installation) == header
		}
		a.peer.Unlock()
		if ready {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("mode not effective on pinned model: %s inject=%v", mode, inject)
}

func isolationFields(t *testing.T, tr trace, c *isolationConversation, mode string, inject bool) object {
	t.Helper()
	cred := c.credential
	var b object
	check(t, json.Unmarshal([]byte(tr.Raw), &b))
	on := mode == "device"
	if cred.override != "" {
		on = cred.override == "device"
	}
	install, bodyTurn, headerTurn := "client-device", "client-turn", "client-header-turn"
	var h []string
	if on {
		install, bodyTurn, headerTurn = cred.expectedID, cred.expectedID, cred.expectedID
		if inject {
			h = []string{cred.expectedID}
		}
	}
	var bt, ht struct {
		ID   string `json:"installation_id"`
		Turn string `json:"turn_id"`
	}
	meta, _ := b["client_metadata"].(map[string]any)
	rawTurn, _ := meta[turnKey].(string)
	check(t, json.Unmarshal([]byte(rawTurn), &bt))
	headersTurn := tr.Header.Values(turnKey)
	if len(headersTurn) != 1 {
		t.Fatalf("%s turn headers %v", c.session, headersTurn)
	}
	check(t, json.Unmarshal([]byte(headersTurn[0]), &ht))
	installHeaders := tr.Header.Values(installation)
	if tr.Rejection != "" || tr.WS != c.ws || tr.Header.Get("Authorization") != "alias:"+cred.alias || tr.Header.Get("Chatgpt-Account-Id") != cred.account || meta[installation] != install || bt.ID != bodyTurn || ht.ID != headerTurn || bt.Turn != "turn-1" || ht.Turn != "turn-1" || !slices.Equal(installHeaders, h) {
		t.Fatalf("%s unexpected wire identity, mode=%s inject=%v: %+v", c.session, mode, inject, tr)
	}
	return b
}

func TestRunningServiceConcurrentAccounts(t *testing.T) {
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 10 * time.Second}}
	t.Cleanup(a.client.CloseIdleConnections)
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	for _, cred := range isolationAccounts {
		b := object{"type": "codex", "access_token": "synthetic-" + cred.alias, "account_id": cred.account, "chatgpt_user_id": "member-" + cred.alias, "plan_type": "self_serve_business_prolite", "expired": "2099-01-01T00:00:00Z", "prefix": cred.alias, "websockets": true}
		if cred.override != "" {
			b["codex_device_fingerprint"] = cred.override
		}
		if cred.explicit != "" {
			b["codex_installation_id"] = cred.explicit
		}
		check(t, os.WriteFile(filepath.Join(dir, cred.alias+".json"), jsonBytes(b), 0600))
	}
	a.config("off", false)
	a.start()
	defer a.stop()
	for _, phase := range []struct {
		name, mode string
		inject     bool
	}{{"off", "off", false}, {"device", "device", false}, {"inject", "device", true}, {"rollback", "off", false}} {
		t.Run(phase.name, func(t *testing.T) {
			a.config(phase.mode, phase.inject)
			isolationReady(t, a, phase.mode, phase.inject)
			var conversations []*isolationConversation
			bySession := map[string]*isolationConversation{}
			for _, cred := range isolationAccounts {
				for n := 0; n < 4; n++ {
					c := &isolationConversation{credential: cred, ws: n >= 2, session: fmt.Sprintf("%s-%s-%d", phase.name, cred.alias, n)}
					conversations = append(conversations, c)
					bySession[c.session] = c
					t.Cleanup(func() {
						if c.socket != nil {
							_ = c.socket.Close()
						}
					})
				}
			}
			dials := a.peer.handshakes.Load()
			ids, calls := map[string]bool{}, map[string]bool{}
			sockets := map[int64]string{}
			cycles := 1
			if phase.inject {
				cycles = 32
			}
			for cycle := 1; cycle <= cycles; cycle++ {
				a.peer.Lock()
				before := len(a.peer.records)
				a.peer.Unlock()
				runIsolationRound(t, a, conversations, 0)
				for _, c := range conversations {
					item := output(t, c.first)
					c.parent, _ = c.first["id"].(string)
					c.call, _ = item["call_id"].(string)
					if item["type"] != "function_call" || c.parent == "" || c.call == "" || ids[c.parent] || calls[c.call] {
						t.Fatalf("%s invalid parent or call", c.session)
					}
					ids[c.parent], calls[c.call] = true, true
				}
				runIsolationRound(t, a, conversations, 1)
				a.peer.Lock()
				records := append([]trace(nil), a.peer.records[before:]...)
				a.peer.Unlock()
				if len(records) != 2*len(conversations) || a.peer.handshakes.Load()-dials != 10 {
					t.Fatalf("sends=%d handshakes=%d", len(records), a.peer.handshakes.Load()-dials)
				}
				seen := map[string]int{}
				for _, tr := range records {
					var route struct {
						Session string `json:"prompt_cache_key"`
					}
					check(t, json.Unmarshal([]byte(tr.Raw), &route))
					c := bySession[route.Session]
					if c == nil {
						t.Fatalf("unknown session %q", route.Session)
					}
					b := isolationFields(t, tr, c, phase.mode, phase.inject)
					if c.ws {
						if owner, ok := sockets[tr.Connection]; ok && owner != c.session {
							t.Fatalf("WS connection %d used by %s and %s", tr.Connection, owner, c.session)
						}
						sockets[tr.Connection] = c.session
					}
					seen[c.session]++
					if seen[c.session] > 2 {
						t.Fatalf("duplicate send for %s", c.session)
					}
					response := c.first
					if seen[c.session] == 2 {
						if c.ws && b["previous_response_id"] != c.parent || !c.ws && b["previous_response_id"] != nil {
							t.Fatalf("%s parent=%v", c.session, b["previous_response_id"])
						}
						response = c.second
						if output(t, response)["type"] != "message" {
							t.Fatalf("%s missing final message", c.session)
						}
					}
					if len(tr.Events) == 0 || tr.Events[len(tr.Events)-1]["response"].(object)["id"] != response["id"] {
						t.Fatalf("%s client/upstream response mismatch", c.session)
					}
					writeJSON(t, "/evidence/isolation.jsonl", object{"cycle": cycle, "phase": phase.name, "session": c.session, "credential": c.credential.alias, "turn": seen[c.session], "issued_parent": c.parent, "issued_call": c.call, "input": c.inputs[seen[c.session]-1], "client_events": c.events[seen[c.session]-1], "client": response, "wire": tr})
				}
				for _, c := range conversations {
					if seen[c.session] != 2 {
						t.Fatal(c.session, seen[c.session])
					}
				}
				if len(sockets) != 10 {
					t.Fatal("upstream socket ownership", sockets)
				}
			}
		})
	}
}

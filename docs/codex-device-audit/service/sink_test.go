//go:build linux && codexdeviceaudit

package serviceaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
)

type object = map[string]any
type socketKey struct{}
type trace struct {
	Case       string
	Connection int64
	WS         bool
	Path       string
	Header     http.Header
	Raw        string
	Events     []object
	Rejection  string `json:",omitempty"`
}
type owner struct {
	subject, session string
	socket           int64
}
type exchange struct {
	owner    owner
	call     string
	consumed bool
}
type receiver struct {
	sync.Mutex
	name        string
	records     []trace
	next        int
	connections atomic.Int64
	handshakes  atomic.Int64
	responses   map[string]*exchange
	// Optional socket-specific protocol fixture, called under the receiver lock.
	websocketReply func(owner, object) ([]object, string)
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func jsonBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	check(t, err)
	check(t, json.NewEncoder(f).Encode(value))
	check(t, f.Close())
}
func newReceiver(t *testing.T) *receiver {
	return newReceiverWithMessages(t, nil)
}
func newReceiverWithMessages(t *testing.T, messages http.Handler) *receiver {
	t.Helper()
	s := &receiver{responses: map[string]*exchange{}}
	ln, err := net.Listen("tcp", "127.0.0.1:443")
	check(t, err)
	mux := http.NewServeMux()
	mux.Handle("/", s)
	if messages != nil {
		mux.Handle("/v1/messages", messages)
	}
	srv := &http.Server{Handler: mux, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, socketKey{}, s.connections.Add(1))
	}}
	go func() {
		if e := srv.ServeTLS(ln, "/audit/cert.pem", "/audit/key.pem"); e != http.ErrServerClosed {
			t.Errorf("sink: %v", e)
		}
	}()
	t.Cleanup(func() { _ = srv.Close() })
	return s
}
func (s *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/backend-api/codex/responses") {
		http.NotFound(w, r)
		return
	}
	if websocket.IsWebSocketUpgrade(r) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		s.handshakes.Add(1)
		for {
			_, b, e := c.ReadMessage()
			if e != nil {
				return
			}
			tr := s.accept(r, b, true)
			if tr.Rejection != "" {
				_ = c.WriteJSON(object{"type": "error", "status": 400, "error": object{"code": "invalid_reference", "message": tr.Rejection}})
				continue
			}
			for _, v := range tr.Events {
				if c.WriteJSON(v) != nil {
					return
				}
			}
		}
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	tr := s.accept(r, b, false)
	if tr.Rejection != "" {
		http.Error(w, tr.Rejection, 400)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/compact") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tr.Events[len(tr.Events)-1]["response"])
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, v := range tr.Events {
		fmt.Fprintf(w, "data: %s\n\n", jsonBytes(v))
		w.(http.Flusher).Flush()
	}
}
func (s *receiver) accept(r *http.Request, raw []byte, ws bool) trace {
	s.Lock()
	defer s.Unlock()
	var body object
	tr := trace{Case: s.name, Connection: r.Context().Value(socketKey{}).(int64), WS: ws, Path: r.URL.Path, Header: r.Header.Clone(), Raw: string(raw)}
	token := strings.TrimPrefix(tr.Header.Get("Authorization"), "Bearer synthetic-")
	subject := tr.Header.Get("Chatgpt-Account-Id")
	tr.Header.Set("Authorization", "unexpected")
	account := "workspace-a"
	if token == "outside" {
		account = "workspace-b"
	}
	if err := json.Unmarshal(raw, &body); err != nil || subject != account || !strings.Contains("|one|two|three|four|outside|", "|"+token+"|") {
		tr.Rejection = "unexpected credential or payload"
	} else {
		tr.Header.Set("Authorization", "alias:"+token)
		session, _ := body["prompt_cache_key"].(string)
		who := owner{subject: token, session: session}
		if ws {
			who.socket = tr.Connection
		}
		if ws && s.websocketReply != nil {
			tr.Events, tr.Rejection = s.websocketReply(who, body)
		} else {
			tr.Events, tr.Rejection = s.reply(who, body)
		}
	}
	if s.name != "load" {
		s.records = append(s.records, tr)
	}
	return tr
}

// The peer issues the IDs after receiving a new turn. HTTP replays the entire
// history; WS can submit only the output with the parent on its original socket.
func (s *receiver) reply(who owner, body object) ([]object, string) {
	parent, _ := body["previous_response_id"].(string)
	if parent != "" && (s.responses[parent] == nil || s.responses[parent].owner != who) {
		return nil, "parent ownership"
	}
	var call, replayed string
	for _, raw := range asList(body["input"]) {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "function_call_output":
			call, _ = item["call_id"].(string)
		case "function_call":
			replayed, _ = item["call_id"].(string)
		}
	}
	if call != "" {
		ex := s.responses[parent]
		if parent == "" && replayed == call && who.socket == 0 {
			for _, v := range s.responses {
				if v.call == call {
					ex = v
					break
				}
			}
		}
		if ex == nil || ex.owner != who || ex.call != call || ex.consumed {
			return nil, "tool ownership or duplicate output"
		}
		ex.consumed = true
	} else if parent != "" {
		return nil, "missing expected tool result"
	}
	s.next++
	id := fmt.Sprintf("resp_audit_%d", s.next)
	output := object{"type": "message", "role": "assistant", "id": fmt.Sprintf("msg_audit_%d", s.next), "content": []object{{"type": "output_text", "text": "accepted"}}}
	if len(asList(body["tools"])) > 0 && call == "" && who.session != "load" {
		nextCall := fmt.Sprintf("call_audit_%d", s.next)
		s.responses[id] = &exchange{owner: who, call: nextCall}
		output = object{"id": fmt.Sprintf("fc_audit_%d", s.next), "type": "function_call", "name": "lookup", "arguments": "{}", "call_id": nextCall}
	}
	resp := object{"id": id, "object": "response", "status": "completed", "model": model, "output": []object{output}, "usage": object{"input_tokens": 2, "output_tokens": 1, "total_tokens": 3}}
	return []object{{"type": "response.created", "response": object{"id": id, "status": "in_progress", "output": []object{}}}, {"type": "response.output_item.done", "output_index": 0, "item": output}, {"type": "response.completed", "response": resp}}, ""
}
func asList(v any) []any { items, _ := v.([]any); return items }

//go:build linux && codexdeviceaudit

package serviceaudit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Exercise the same public protocol matrix in all four modes in one running
// service. The existing device-era matrix only switches off -> device -> off.
// Protocol() obtains its parent and call IDs from the receiver, and the WS
// continuation sends only the returned parent and function_call_output.
func TestRunningServiceConvergence(t *testing.T) {
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 8 * time.Second}}
	check(t, os.Mkdir(filepath.Join(a.dir, "auth"), 0700))
	check(t, os.WriteFile(filepath.Join(a.dir, "auth", "selected.json"), jsonBytes(object{
		"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a",
		"chatgpt_user_id": "member-one", "plan_type": "business", "websockets": true,
		"expired": "2099-01-01T00:00:00Z",
	}), 0600))
	a.config("off")
	a.start()
	t.Cleanup(a.stop)
	var installationID string
	for phase, mode := range []string{"off", "device", "session", "full", "off"} {
		marker := fmt.Sprintf("convergence-ready-%d", phase)
		a.config(mode, marker)
		waitScopeReload(t, a, marker)
		checkScopeCodexControl(t, a)
		label := fmt.Sprintf("%d-%s", phase, mode)
		id := a.protocol(label)
		if mode != "off" {
			if installationID != "" && id != installationID {
				t.Fatalf("mode switch changed selected member's installation: %q -> %q", installationID, id)
			}
			installationID = id
		}
		a.shapes(label)
		for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
			for _, stream := range []bool{false, true} {
				body := object{
					"model": model, "stream": stream, "max_tokens": 32,
					"prompt_cache_key": "converted-cache", "conversation_id": "converted-conversation",
					"messages": []object{{"role": "user", "content": "converted-input"}},
				}
				tr, _ := a.record(fmt.Sprintf("%s%s/stream=%t", label, path, stream), body, func() ([]byte, error) {
					reply, err := a.http(path, body)
					if err == nil && !bytes.Contains(reply, []byte("accepted")) {
						t.Fatalf("converted response lost assistant text: %s", reply)
					}
					return reply, err
				})
				if tr.WS || !bytes.Contains([]byte(tr.Raw), []byte("converted-input")) {
					t.Fatalf("conversion lost the original message or selected the wrong transport: %s", tr.Raw)
				}
				if mode != "off" && a.checkMode(tr) != installationID {
					t.Fatalf("conversion selected another installation: %s", tr.Raw)
				}
				if mode == "off" && tr.Header.Get(installation) != "" {
					t.Fatal("off converted route added installation")
				}
				if tr.Header.Get("X-Client-Request-Id") != "request-1" {
					t.Fatalf("ordinary native HTTP projection leaked into converted route: %v", tr.Header)
				}
			}
		}
		body := payload("sse-convergence")
		body["stream"] = true
		a.record(label+"/sse-order", body, func() ([]byte, error) {
			reply, err := a.http("/v1/responses", body)
			if err == nil {
				last := -1
				for _, event := range []string{"response.created", "response.output_item.done", "response.completed"} {
					pos := bytes.Index(reply, []byte(event))
					if pos <= last {
						t.Fatalf("missing or reordered SSE event %s: %s", event, reply)
					}
					last = pos
				}
			}
			return reply, err
		})
		a.rules = true
		marker += "-rules"
		a.config(mode, marker)
		waitScopeReload(t, a, marker)
		tr, _ := a.httpCase(label+"/final-payload-rules", "/v1/responses", payload("admin-final"))
		var final object
		check(t, json.Unmarshal([]byte(tr.Raw), &final))
		if _, exists := final["client_metadata"]; exists || len(asList(final["audit"])) != 1 || asList(final["audit"])[0] != "once" {
			t.Fatalf("final payload filter lost priority or ran twice: %s", tr.Raw)
		}
		a.rules = false
	}
}

// This path cannot rely on upstream WebSocket continuation. The next downstream
// frame contains only the receiver's call ID/output and returned response ID;
// the public handler must reconstruct a valid HTTP transcript after selection.
func TestRunningServiceWebsocketHTTPRecovery(t *testing.T) {
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 8 * time.Second}}
			check(t, os.Mkdir(filepath.Join(a.dir, "auth"), 0700))
			check(t, os.WriteFile(filepath.Join(a.dir, "auth", "selected.json"), jsonBytes(object{
				"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a",
				"chatgpt_user_id": "member-one", "plan_type": "business", "websockets": false,
				"expired": "2099-01-01T00:00:00Z",
			}), 0600))
			a.config(mode)
			a.start()
			t.Cleanup(a.stop)
			checkScopeCodexControl(t, a)
			conn, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8317/v1/responses", headers("fallback-session"))
			check(t, err)
			t.Cleanup(func() { _ = conn.Close() })
			send := func(body object) func() ([]byte, error) {
				return func() ([]byte, error) {
					if err := conn.WriteJSON(body); err != nil {
						return nil, err
					}
					check(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
					for {
						_, raw, err := conn.ReadMessage()
						if err != nil {
							return nil, err
						}
						a.clientEvents = append(a.clientEvents, json.RawMessage(raw))
						var event object
						if err := json.Unmarshal(raw, &event); err != nil {
							return nil, err
						}
						switch event["type"] {
						case "response.completed":
							return jsonBytes(event["response"]), nil
						case "error", "response.failed":
							return nil, fmt.Errorf("fallback failed: %s", raw)
						}
					}
				}
			}
			first := payload("fallback-session")
			first["type"] = "response.create"
			tr, response := a.record(mode+"/fallback-first", first, send(first))
			if tr.WS || output(t, response)["arguments"] != "{}" {
				t.Fatal("expected a real tool call from the HTTP receiver")
			}
			next := payload("fallback-session")
			next["type"] = "response.create"
			next["previous_response_id"] = response["id"]
			next["input"] = []object{toolResult(t, response)}
			tr, completed := a.record(mode+"/fallback-tool-output", next, send(next))
			var sent object
			check(t, json.Unmarshal([]byte(tr.Raw), &sent))
			var calls, outputs int
			for _, raw := range asList(sent["input"]) {
				item, _ := raw.(map[string]any)
				if item["type"] == "function_call" {
					calls++
					if item["call_id"] != output(t, response)["call_id"] || item["arguments"] != output(t, response)["arguments"] {
						t.Fatal("restored a different tool call")
					}
				}
				if item["type"] == "function_call_output" {
					outputs++
				}
			}
			if tr.WS || calls != 1 || outputs != 1 || output(t, completed)["type"] != "message" {
				t.Fatalf("fallback did not restore one matched call/output: %s", tr.Raw)
			}
		})
	}
}

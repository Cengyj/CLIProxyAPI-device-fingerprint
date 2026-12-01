//go:build linux && codexdeviceaudit

package serviceaudit

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func lifecycleHTTP(t *testing.T, client *http.Client, method, path string, header http.Header, body object) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(jsonBytes(body))
	}
	req, err := http.NewRequest(method, base+path, reader)
	check(t, err)
	req.Header = header
	resp, err := client.Do(req)
	check(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	check(t, err)
	return resp.StatusCode, data
}

func lifecycleManagement(t *testing.T, a *audit, method, path string, request object, wantStatus int) object {
	t.Helper()
	header := http.Header{"Authorization": {"Bearer panel-audit-only"}, "Content-Type": {"application/json"}}
	status, body := lifecycleHTTP(t, a.client, method, "/v8/management/credentials"+path, header, request)
	if status != wantStatus {
		t.Fatalf("%s credentials%s: HTTP %d, want %d, body %s", method, path, status, wantStatus, body)
	}
	var result object
	check(t, json.Unmarshal(body, &result))
	return result
}

func lifecycleWireCount(peer *receiver) int {
	peer.Lock()
	defer peer.Unlock()
	return len(peer.records)
}

// Keep a downstream conversation with an outstanding tool call across a
// management mutation. The follow-up must never reach the retired credential.
func lifecyclePendingTool(t *testing.T, a *audit, body object, alias, id string) func() string {
	t.Helper()
	socket, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8317/v1/responses", headers("lifecycle-session"))
	check(t, err)
	t.Cleanup(func() { _ = socket.Close() })
	before := lifecycleWireCount(a.peer)
	body["type"] = "response.create"
	check(t, socket.WriteJSON(body))
	check(t, socket.SetReadDeadline(time.Now().Add(5*time.Second)))
	var response object
	for response == nil {
		var event object
		check(t, socket.ReadJSON(&event))
		switch event["type"] {
		case "response.completed":
			response, _ = event["response"].(object)
		case "error", "response.failed":
			t.Fatalf("opening managed socket: %v", event)
		}
	}
	a.peer.Lock()
	records := append([]trace(nil), a.peer.records[before:]...)
	a.peer.Unlock()
	if len(records) != 1 || !records[0].WS || records[0].Rejection != "" || records[0].Header.Get("Authorization") != "alias:"+alias || a.checkMode(records[0]) != id {
		t.Fatalf("wrong upstream for pending tool on credential %s", alias)
	}
	body["previous_response_id"] = response["id"]
	body["input"] = []object{toolResult(t, response)}
	return func() string {
		t.Helper()
		before := lifecycleWireCount(a.peer)
		// A proactive close may already have reached the client. Read its close
		// frame or the explicit request error in either case.
		_ = socket.WriteJSON(body)
		check(t, socket.SetReadDeadline(time.Now().Add(4*time.Second)))
		var event object
		err := socket.ReadJSON(&event)
		outcome := ""
		if websocket.IsCloseError(err, websocket.CloseServiceRestart, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
			outcome = err.Error()
		} else if err == nil && (event["type"] == "error" || event["type"] == "response.failed") {
			outcome = fmt.Sprint(event["type"])
		} else {
			t.Fatalf("retired socket yielded %v, error %v", event, err)
		}
		if lifecycleWireCount(a.peer) != before {
			t.Fatal("retired socket sent the tool result upstream")
		}
		return outcome
	}
}

func TestRunningServiceCredentialLifecycle(t *testing.T) {
	const name = "selected.json"
	const target = "?name=" + name
	const session = "lifecycle-session"
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), panel: true, client: &http.Client{Timeout: 8 * time.Second}}
	t.Cleanup(a.client.CloseIdleConnections)
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	credential := func(alias, prefix string) object {
		return object{"type": "codex", "prefix": prefix, "access_token": "synthetic-" + alias, "account_id": "workspace-a", "chatgpt_user_id": "member-" + alias, "plan_type": "self_serve_business_prolite", "expired": "2099-01-01T00:00:00Z", "websockets": true}
	}
	check(t, os.WriteFile(filepath.Join(dir, "bootstrap.json"), jsonBytes(credential("three", "bootstrap")), 0600))
	claudePath := filepath.Join(dir, "claude.json")
	claude := jsonBytes(object{"type": "claude", "prefix": "claude-file", "access_token": "sk-ant-oat-scope-file", "expired": "2099-01-01T00:00:00Z"})
	check(t, os.WriteFile(claudePath, claude, 0600))
	a.config("device")
	a.start()
	defer a.stop()
	fileInfo, err := os.Stat(claudePath)
	check(t, err)
	body := func() object {
		b := payload(session)
		b["model"] = "managed/" + model
		return b
	}
	var firstID, secondID string
	var retire func() string
	for _, step := range []struct {
		name, method, path, alias string
		request                   object
		disabled                  bool
	}{
		{"upload", "POST", target, "one", credential("one", "managed"), false},
		{"replace-member", "POST", target, "two", credential("two", "managed"), false},
		{"disable", "PATCH", "/status", "two", object{"name": name, "disabled": true}, true},
		{"restore", "PATCH", "/status", "two", object{"name": name, "disabled": false}, false},
		{"delete", "DELETE", target, "", nil, false},
	} {
		mutation := lifecycleManagement(t, a, step.method, step.path, step.request, http.StatusOK)
		if mutation["status"] != "ok" {
			t.Fatalf("%s: management did not confirm mutation: %v", step.name, mutation)
		}
		list := asList(lifecycleManagement(t, a, "GET", target, nil, http.StatusOK)["files"])
		evidence := object{"stage": step.name, "management_status": 200, "credential": step.alias, "listed": len(list), "disabled": step.disabled}
		if step.alias == "" {
			if len(list) != 0 {
				t.Fatalf("deleted file still listed: %v", list)
			}
			lifecycleManagement(t, a, "GET", "/download"+target, nil, http.StatusNotFound)
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Fatalf("deleted file still on disk, stat error %v", err)
			}
		} else {
			if len(list) != 1 {
				t.Fatalf("%s: %d listed credentials", step.name, len(list))
			}
			entry, _ := list[0].(object)
			if entry["name"] != name || entry["provider"] != "codex" || entry["disabled"] != step.disabled {
				t.Fatalf("%s: incorrect listed state: %v", step.name, entry)
			}
			file := lifecycleManagement(t, a, "GET", "/download"+target, nil, http.StatusOK)
			disabled, _ := file["disabled"].(bool)
			if file["access_token"] != "synthetic-"+step.alias || file["chatgpt_user_id"] != "member-"+step.alias || disabled != step.disabled {
				t.Fatalf("%s: persisted principal or status mismatch", step.name)
			}
		}
		if step.disabled || step.alias == "" {
			before := lifecycleWireCount(a.peer)
			status, result := lifecycleHTTP(t, a.client, "POST", "/v1/responses", headers(session), body())
			var reply object
			check(t, json.Unmarshal(result, &reply))
			if status < 400 || reply["error"] == nil || lifecycleWireCount(a.peer) != before {
				t.Fatalf("%s: unavailable route sent upstream or returned HTTP %d: %s", step.name, status, result)
			}
			evidence["public_status"], evidence["upstream_sends"] = status, 0
			evidence["pending_websocket_tool"] = retire()
			retire = nil
		} else {
			requestBody := body()
			tr, reply := a.record("lifecycle/"+step.name, requestBody, func() ([]byte, error) {
				req, err := http.NewRequest(http.MethodPost, base+"/v1/responses", bytes.NewReader(jsonBytes(requestBody)))
				if err != nil {
					return nil, err
				}
				req.Header = headers(session)
				res, err := a.client.Do(req)
				if err != nil {
					return nil, err
				}
				data, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil {
					return nil, err
				}
				if res.StatusCode != http.StatusOK {
					modelsStatus, models := lifecycleHTTP(t, a.client, http.MethodGet, "/v1/models", headers(session), nil)
					writeJSON(t, "/evidence/lifecycle-failure.jsonl", object{
						"stage": step.name, "status": res.StatusCode, "headers": res.Header, "response": string(data),
						"models_status": modelsStatus, "models": string(models),
						"credentials": lifecycleManagement(t, a, "GET", target, nil, http.StatusOK),
					})
					return data, fmt.Errorf("HTTP %d: %s", res.StatusCode, data)
				}
				return data, nil
			})
			id := a.checkMode(tr)
			if tr.Header.Get("Authorization") != "alias:"+step.alias || output(t, reply)["type"] != "function_call" {
				t.Fatalf("%s: incorrect actual upstream or client result", step.name)
			}
			evidence["public_status"], evidence["upstream_sends"], evidence["installation_id"] = 200, 1, id
			switch step.name {
			case "upload":
				firstID = id
			case "replace-member":
				if id == firstID {
					t.Fatal("replacement inherited previous member's installation")
				}
				secondID = id
				retire = lifecyclePendingTool(t, a, body(), step.alias, id)
			case "restore":
				if id != secondID {
					t.Fatal("restore changed the replacement member's installation")
				}
				retire = lifecyclePendingTool(t, a, body(), step.alias, id)
			}
		}
		content, err := os.ReadFile(claudePath)
		check(t, err)
		info, err := os.Stat(claudePath)
		check(t, err)
		if !bytes.Equal(content, claude) || !fileInfo.ModTime().Equal(info.ModTime()) {
			t.Fatalf("%s changed the Claude credential", step.name)
		}
		evidence["claude_sha256"], evidence["claude_mtime"] = fmt.Sprintf("%x", sha256.Sum256(content)), info.ModTime()
		writeJSON(t, "/evidence/credential-lifecycle.jsonl", evidence)
	}
}

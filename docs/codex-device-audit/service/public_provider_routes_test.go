//go:build linux && codexdeviceaudit

package serviceaudit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Check the credential that actually executed a call after the reload barrier.
func checkScopeCodexControl(t *testing.T, a *audit) {
	t.Helper()
	body := payload("public-scope")
	body["client_metadata"].(object)["session_id"] = "public-scope"
	tr, _ := a.httpCase("positive-control", "/v1/responses", body)
	if tr.Header.Get("Authorization") != "alias:one" || tr.Rejection != "" {
		t.Fatal("positive control did not execute the selected Codex file")
	}
	a.checkMode(tr)
	var sent struct {
		Metadata map[string]string `json:"client_metadata"`
	}
	check(t, json.Unmarshal([]byte(tr.Raw), &sent))
	session, thread := sent.Metadata["session_id"], sent.Metadata["thread_id"]
	if a.mode == "session" || a.mode == "full" {
		if _, err := uuid.Parse(session); err != nil || session != tr.Header.Get("Session_id") || thread != tr.Header.Get("Thread-Id") {
			t.Fatalf("%s did not project the selected member into the body and headers", a.mode)
		}
		if _, err := uuid.Parse(thread); err != nil || (thread == session) != (a.mode == "full") {
			t.Fatalf("%s session=%q thread=%q", a.mode, session, thread)
		}
	} else if session != "public-scope" || thread != "" {
		t.Fatalf("%s unexpectedly projected the flat session/thread", a.mode)
	}
}

const geminiFixture = `{"responseId":"gemini-local","modelVersion":"gemini-2.5-flash","candidates":[{"content":{"role":"model","parts":[{"text":"native-reply"}]},"finishReason":"STOP"}]}`

var xaiFixture = []string{
	`{"type":"response.created","response":{"id":"resp-native","status":"in_progress","output":[]}}`,
	`{"type":"response.output_text.delta","delta":"native-reply","item_id":"msg-native","output_index":0,"content_index":0}`,
	`{"type":"response.completed","response":{"id":"resp-native","created_at":1735689600,"object":"response","status":"completed","model":"grok-4.5","output":[{"type":"message","id":"msg-native","role":"assistant","content":[{"type":"output_text","text":"native-reply"}]}]}}`,
}

func publicScopeReceiver(hits chan<- scopeCapture) http.Handler {
	messages := scopeSink(hits)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			messages(w, r)
			return
		}
		var body object
		if websocket.IsWebSocketUpgrade(r) {
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for conn.ReadJSON(&body) == nil {
				hits <- scopeCapture{r.URL.RequestURI(), r.Header.Clone(), body, r.RemoteAddr}
				for _, event := range xaiFixture {
					if err := conn.WriteMessage(websocket.TextMessage, []byte(event)); err != nil {
						return
					}
				}
				body = nil
			}
			return
		}
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		hits <- scopeCapture{r.URL.RequestURI(), r.Header.Clone(), body, r.RemoteAddr}
		var events []string
		switch r.URL.Path {
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, geminiFixture)
			return
		case "/v1beta/models/gemini-2.5-flash:streamGenerateContent":
			events = []string{strings.ReplaceAll(geminiFixture, "native-reply", "native-chunk-1"), geminiFixture}
		case "/v1/responses":
			events = xaiFixture
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			fmt.Fprintf(w, "data: %s\n\n", event)
			w.(http.Flusher).Flush()
		}
	})
}

func TestRunningServicePublicProviderRoutes(t *testing.T) {
	hits := make(chan scopeCapture, 8)
	peer := httptest.NewServer(publicScopeReceiver(hits))
	defer peer.Close()
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 8 * time.Second}}
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	check(t, os.WriteFile(filepath.Join(dir, "selected.json"), []byte(`{"type":"codex","account_id":"workspace-a","access_token":"synthetic-one","chatgpt_user_id":"member-one","expired":"2099-01-01T00:00:00Z"}`), 0600))
	a.extraConfig = fmt.Sprintf(`
api-keys:
  claude:
    - name: direct-claude
      base-url: %s
      models: [{name: claude-sonnet-5, alias: direct-claude}]
      keys: [{api-key: fixture-claude}]
  gemini:
    - name: direct-gemini
      base-url: %s
      models: [{name: gemini-2.5-flash, alias: direct-gemini}]
      keys: [{api-key: fixture-gemini}]
  xai:
    - name: direct-xai
      base-url: %s/v1
      models: [{name: grok-4.5, alias: direct-xai}]
      keys: [{api-key: fixture-xai, websockets: true}]
`, peer.URL, peer.URL, peer.URL)
	a.config("off")
	a.start()
	t.Cleanup(a.stop)
	const geminiBody = `{"contents":[{"role":"user","parts":[{"text":"public-input"}]}]}`
	const xaiBody = `{"model":"direct-xai","stream":true,"input":[{"type":"message","role":"user","content":"public-input"}]}`
	for phase, mode := range []string{"off", "device", "session", "full", "off"} {
		marker := fmt.Sprintf("direct-ready-%d", phase)
		a.config(mode, marker)
		waitScopeReload(t, a, marker)
		checkScopeCodexControl(t, a)
		for _, tc := range []struct {
			route, path, body, upPath, expected string
			events                              int
		}{
			{"claude", "/v1/messages", `{"model":"direct-claude","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"public-input"}]}`, "/v1/messages", "scope-ok", 6},
			{"gemini", "/v1beta/models/direct-gemini:generateContent", geminiBody, "/v1beta/models/gemini-2.5-flash:generateContent", "native-reply", 0},
			{"gemini-stream", "/v1beta/models/direct-gemini:streamGenerateContent?alt=sse", geminiBody, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", "native-reply", 2},
			{"xai-stream", "/v1/responses", xaiBody, "/v1/responses", "native-reply", 3},
			{"xai-ws", "/v1/responses", xaiBody, "/v1/responses", "native-reply", 3},
		} {
			var reply []byte
			var res *http.Response
			var err error
			if tc.route == "xai-ws" {
				var conn *websocket.Conn
				conn, res, err = websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+tc.path, headers("direct-session"))
				check(t, err)
				defer conn.Close()
				check(t, conn.SetReadDeadline(time.Now().Add(6*time.Second)))
				var frame object
				check(t, json.Unmarshal([]byte(tc.body), &frame))
				frame["type"] = "response.create"
				check(t, conn.WriteJSON(frame))
				var types []string
				for len(types) < tc.events {
					_, data, err := conn.ReadMessage()
					check(t, err)
					var event struct {
						Type string `json:"type"`
					}
					check(t, json.Unmarshal(data, &event))
					types = append(types, event.Type)
					reply = append(append(reply, data...), '\n')
				}
				if strings.Join(types, ",") != "response.created,response.output_text.delta,response.completed" {
					t.Fatalf("WS events: %v", types)
				}
				check(t, conn.Close())
			} else {
				req, err := http.NewRequest(http.MethodPost, base+tc.path, strings.NewReader(tc.body))
				check(t, err)
				req.Header = headers("direct-session")
				res, err = a.client.Do(req)
				check(t, err)
				reply, err = io.ReadAll(res.Body)
				res.Body.Close()
				check(t, err)
				if res.StatusCode != 200 || bytes.Count(reply, []byte("data:")) != tc.events {
					t.Fatalf("%s status %d: %s", tc.route, res.StatusCode, reply)
				}
			}
			if !bytes.Contains(reply, []byte(tc.expected)) {
				t.Fatalf("%s response: %s", tc.route, reply)
			}
			select {
			case hit := <-hits:
				if hit.Path != tc.upPath || len(hits) != 0 || !bytes.Contains(jsonBytes(hit.Body), []byte("public-input")) {
					t.Fatalf("%s unexpected upstream: %v", tc.route, hit)
				}
				writeJSON(t, "/evidence/public-provider-wire.jsonl", object{"mode": mode, "phase": phase, "route": tc.route, "request": hit, "status": res.StatusCode, "headers": res.Header, "reply": string(reply)})
			default:
				t.Fatalf("%s missing upstream send", tc.route)
			}
		}
	}
}

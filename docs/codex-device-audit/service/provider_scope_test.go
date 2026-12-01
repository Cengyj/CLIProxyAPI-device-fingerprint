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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type scopeCapture struct {
	Path    string
	Headers http.Header
	Body    object
	Remote  string
}

func scopeSink(captures chan<- scopeCapture) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body object
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captures <- scopeCapture{r.URL.Path, r.Header.Clone(), body, r.RemoteAddr}
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chatcmpl_scope","object":"chat.completion","created":1700000000,"model":"compat-model","choices":[{"index":0,"message":{"role":"assistant","content":"scope-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Path == "/responses" {
			fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"resp_scope","status":"completed","model":"gpt-6-luna","object":"response","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"scope-ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`+"\n\n")
			return
		}
		if r.URL.Path != "/v1/messages" {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		for _, event := range []string{
			`{"type":"message_start","message":{"id":"msg_scope","type":"message","role":"assistant","model":"claude-sonnet-5","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"scope-ok"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			fmt.Fprint(w, "data: "+event+"\n\n")
			w.(http.Flusher).Flush()
		}
	}
}

// The phase-specific key identifies the new configuration, but server access
// keys are updated before executor replacement. The watcher completion logged
// after the config callback supplies the second half of the reload barrier.
// All measured calls still use the same key and are never retried here.
func waitScopeReload(t *testing.T, a *audit, marker string) {
	t.Helper()
	end := time.Now().Add(8 * time.Second)
	for time.Now().Before(end) {
		req, err := http.NewRequest("GET", base+"/v1/models", nil)
		check(t, err)
		req.Header.Set("Authorization", "Bearer "+marker)
		resp, err := a.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				data, err := os.ReadFile("/evidence/server.log")
				check(t, err)
				if int64(len(data)) >= a.reloadOffset {
					tail := data[a.reloadOffset:]
					const begin = "config successfully reloaded, triggering client reload"
					if at := bytes.Index(tail, []byte(begin)); at >= 0 && bytes.Contains(tail[at+len(begin):], []byte("full client load complete -")) {
						return
					}
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("configuration did not accept marker %q and finish the corresponding client reload", marker)
}

func TestRunningServiceProviderScope(t *testing.T) {
	captures := make(chan scopeCapture, 4)
	handler := scopeSink(captures)
	custom := httptest.NewServer(handler)
	defer custom.Close()
	a := &audit{t: t, peer: newReceiverWithMessages(t, handler), dir: t.TempDir(), client: &http.Client{Timeout: 8 * time.Second}}
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	files := map[string][]byte{
		"selected.json": jsonBytes(object{"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a", "chatgpt_user_id": "member-one", "expired": "2099-01-01T00:00:00Z"}),
		"claude.json": jsonBytes(object{
			"type": "claude", "prefix": "claude-file", "access_token": "sk-ant-oat-scope-file",
			"account_uuid": "11111111-2222-4333-8444-555555555555", "claude_device_ids": []string{strings.Repeat("a", 64)},
			"expired": "2099-01-01T00:00:00Z", "codex_device_fingerprint": "full",
		}),
	}
	for name, body := range files {
		check(t, os.WriteFile(filepath.Join(dir, name), body, 0600))
	}
	a.extraConfig = fmt.Sprintf(`
api-keys:
  codex:
    - name: codex-scope
      base-url: %s
      models: [{name: gpt-6-luna, alias: scope-codex-key}]
      keys: [{api-key: scope-codex-upstream}]
  claude:
    - name: claude-scope
      base-url: %s
      models: [{name: claude-sonnet-5, alias: scope-claude-key}]
      keys: [{api-key: scope-claude-upstream}]
  openai-compatibility:
    - name: compatible-scope
      base-url: %s/v1
      support-prompt-cache-key: true
      models: [{name: compat-model, alias: scope-compatible-key}]
      keys: [{api-key: scope-compatible-upstream}]
`, custom.URL, custom.URL, custom.URL)
	a.config("off", "scope-initial")
	a.start()
	t.Cleanup(a.stop)
	baselines := map[string]scopeCapture{}
	replies := map[string]object{}
	modTimes := map[string]time.Time{}
	claudeRequestIDs := map[string]bool{}
	for phase, mode := range []string{"off", "device", "session", "full", "off"} {
		marker := fmt.Sprintf("scope-ready-%d", phase)
		a.config(mode, marker)
		waitScopeReload(t, a, marker)
		// Verify actual session/full projection, not only the reload marker.
		checkScopeCodexControl(t, a)
		for _, route := range []struct{ model, credential string }{
			{"scope-codex-key", "scope-codex-upstream"},
			{"scope-claude-key", "scope-claude-upstream"},
			{"claude-file/claude-sonnet-5", "sk-ant-oat-scope-file"},
			{"scope-compatible-key", "scope-compatible-upstream"},
		} {
			body := payload("scope-original-session")
			body["model"] = route.model
			if route.model == "scope-compatible-key" {
				body["prompt_cache_key"] = "scope-custom-cache"
			}
			req, err := http.NewRequest("POST", base+"/v1/responses", bytes.NewReader(jsonBytes(body)))
			check(t, err)
			req.Header = headers("scope-original-session")
			req.Header.Set("User-Agent", "codex_cli_rs/0.112.0")
			resp, err := a.client.Do(req)
			check(t, err)
			reply, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			check(t, err)
			if resp.StatusCode != 200 || !bytes.Contains(reply, []byte("scope-ok")) {
				t.Fatalf("%s %s returned %d: %s", mode, route.model, resp.StatusCode, reply)
			}
			var actual scopeCapture
			select {
			case actual = <-captures:
			case <-time.After(time.Second):
				t.Fatalf("%s never reached its upstream", route.model)
			}
			auth := strings.TrimPrefix(actual.Headers.Get("Authorization"), "Bearer ")
			if auth != route.credential && actual.Headers.Get("X-Api-Key") != route.credential {
				t.Fatalf("%s reached a different credential", route.model)
			}
			evidence := "/evidence/scope.jsonl"
			if route.model == "scope-compatible-key" {
				evidence = "/evidence/compatible-scope.jsonl"
				if actual.Path != "/v1/chat/completions" || actual.Body["model"] != "compat-model" || actual.Body["prompt_cache_key"] != "scope-custom-cache" {
					t.Fatalf("%s changed the compatible route, upstream model or custom cache key", mode)
				}
			}
			writeJSON(t, evidence, object{"phase": phase, "mode": mode, "route": route.model, "request": actual, "response": json.RawMessage(reply)})
			var response object
			check(t, json.Unmarshal(reply, &response))
			if route.model == "claude-file/claude-sonnet-5" {
				metadata, _ := actual.Body["metadata"].(object)
				userID, _ := metadata["user_id"].(string)
				var profile struct {
					DeviceID    string `json:"device_id"`
					AccountUUID string `json:"account_uuid"`
					SessionID   string `json:"session_id"`
				}
				check(t, json.Unmarshal([]byte(userID), &profile))
				if profile.DeviceID != strings.Repeat("a", 64) || profile.AccountUUID != "11111111-2222-4333-8444-555555555555" || profile.SessionID == "" {
					t.Fatalf("%s changed the selected Claude profile", mode)
				}
				// Claude creates a request ID for each OAuth request.
				id := actual.Headers.Get("X-Client-Request-Id")
				if _, err := uuid.Parse(id); err != nil || claudeRequestIDs[id] {
					t.Fatalf("Claude OAuth generated an invalid or reused request ID %q", id)
				}
				claudeRequestIDs[id] = true
				actual.Headers.Del("X-Client-Request-Id")
				actual.Remote = "" // first-party Claude opens its own TLS transport
			}
			if actual.Path == "/v1/messages" {
				if ts, ok := response["created_at"].(float64); !ok || ts <= 0 {
					t.Fatalf("Claude translation has invalid created_at: %v", response["created_at"])
				}
				delete(response, "created_at")
			}
			if baseline, ok := baselines[route.model]; ok {
				if !reflect.DeepEqual(actual, baseline) || !reflect.DeepEqual(response, replies[route.model]) {
					t.Fatalf("%s changed in %s; inspect %s", route.model, mode, evidence)
				}
			} else {
				baselines[route.model] = actual
				replies[route.model] = response
			}
		}
		for name, want := range files {
			got, err := os.ReadFile(filepath.Join(dir, name))
			check(t, err)
			fi, err := os.Stat(filepath.Join(dir, name))
			check(t, err)
			if phase == 0 {
				// Completing the first request can persist existing provider defaults.
				files[name] = got
				modTimes[name] = fi.ModTime()
			} else if !bytes.Equal(got, want) || !modTimes[name].Equal(fi.ModTime()) {
				t.Fatalf("%s rewrote %s after the initial off request", mode, name)
			}
		}
	}
}

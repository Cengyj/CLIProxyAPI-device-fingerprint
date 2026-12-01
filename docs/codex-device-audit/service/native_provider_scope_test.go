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
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the public Responses handler and the native Gemini and xAI
// translators in a running gateway. Keep the upstream IDs and clock fixed so
// the full translated replies can be compared across processes.
func TestRunningServiceNativeProviderScope(t *testing.T) {
	const geminiPath = "/v1beta/models/gemini-2.5-flash:generateContent"
	const xaiPath = "/v1/responses"
	captures := make(chan scopeCapture, 8)
	var reject atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body object
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		if err := d.Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captures <- scopeCapture{r.URL.RequestURI(), r.Header.Clone(), body, r.RemoteAddr}
		w.Header().Set("Content-Type", "application/json")
		if reject.Load() {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"code":400,"message":"fixture invalid input","status":"INVALID_ARGUMENT"}}`)
			return
		}
		switch r.URL.Path {
		case geminiPath:
			fmt.Fprint(w, `{"responseId":"resp_native_gemini","createTime":"2025-01-01T00:00:00Z","modelVersion":"gemini-2.5-flash","candidates":[{"content":{"role":"model","parts":[{"text":"native-scope-ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`)
		case xaiPath:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"resp_native_xai","created_at":1735689600,"status":"completed","model":"grok-4.5","object":"response","output":[{"id":"msg_native","type":"message","role":"assistant","content":[{"type":"output_text","text":"native-scope-ok"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`+"\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 8 * time.Second}}
	dir := filepath.Join(a.dir, "auth")
	check(t, os.Mkdir(dir, 0700))
	check(t, os.WriteFile(filepath.Join(dir, "selected.json"), []byte(`{"type":"codex","access_token":"synthetic-one","account_id":"workspace-a","chatgpt_user_id":"member-one","expired":"2099-01-01T00:00:00Z"}`), 0600))
	a.extraConfig = fmt.Sprintf(`
api-keys:
  gemini:
    - name: gemini-scope
      base-url: %s
      models: [{name: gemini-2.5-flash, alias: scope-gemini}]
      keys: [{api-key: fixture-gemini}]
  xai:
    - name: xai-scope
      base-url: %s/v1
      models: [{name: grok-4.5, alias: scope-xai}]
      keys: [{api-key: fixture-xai}]
`, up.URL, up.URL)
	a.config("off", "native-initial")
	a.start()
	t.Cleanup(a.stop)
	first := map[string]scopeCapture{}
	firstReplies := map[string][]byte{}
	for phase, mode := range []string{"off", "device", "session", "full", "off"} {
		marker := fmt.Sprintf("native-ready-%d", phase)
		a.config(mode, marker)
		waitScopeReload(t, a, marker)
		checkScopeCodexControl(t, a)
		for _, provider := range []string{"gemini", "xai"} {
			b := payload("native-cache")
			b["model"] = "scope-" + provider
			b["input"] = append(b["input"].([]object),
				object{"type": "function_call", "name": "lookup", "call_id": "call-native", "arguments": "{}"},
				object{"type": "function_call_output", "call_id": "call-native", "output": "fixture-result"},
			)
			input := jsonBytes(b)
			var durations []int64
			for i := 0; i < 38; i++ {
				errorCase := i == 37
				reject.Store(errorCase)
				req, err := http.NewRequest("POST", base+"/v1/responses", bytes.NewReader(input))
				check(t, err)
				req.Header = headers("native-session")
				req.Header.Set("User-Agent", "codex_cli_rs/0.112.0")
				start := time.Now()
				res, err := a.client.Do(req)
				check(t, err)
				reply, err := io.ReadAll(res.Body)
				res.Body.Close()
				check(t, err)
				if i >= 5 && !errorCase {
					durations = append(durations, time.Since(start).Microseconds())
				}
				if errorCase && (res.StatusCode != 400 || !bytes.Contains(reply, []byte("fixture invalid input"))) || !errorCase && (res.StatusCode != 200 || !bytes.Contains(reply, []byte("native-scope-ok"))) {
					t.Fatalf("%s mode=%s error=%t status=%d reply=%s", provider, mode, errorCase, res.StatusCode, reply)
				}
				var hit scopeCapture
				select {
				case hit = <-captures:
				default:
					t.Fatal("request did not reach local receiver")
				}
				if len(captures) != 0 || !strings.Contains(string(jsonBytes(hit.Body)), "fixture-result") {
					t.Fatalf("%s lost tool output or sent multiple attempts", provider)
				}
				switch provider {
				case "gemini":
					if hit.Path != geminiPath || hit.Headers.Get("X-Goog-Api-Key") != "fixture-gemini" {
						t.Fatal("wrong Gemini credential or route")
					}
				case "xai":
					if hit.Path != xaiPath || hit.Headers.Get("Authorization") != "Bearer fixture-xai" || hit.Body["model"] != "grok-4.5" {
						t.Fatal("wrong xAI credential, model or route")
					}
				}
				k := fmt.Sprintf("%s/%t", provider, errorCase)
				if initial, ok := first[k]; ok {
					if !reflect.DeepEqual(initial, hit) || !bytes.Equal(firstReplies[k], reply) {
						t.Fatalf("%s mode=%s changed wire, connection or reply\nfirst=%s\ncurrent=%s\nfirst_reply=%s\nreply=%s", k, mode, jsonBytes(initial), jsonBytes(hit), firstReplies[k], reply)
					}
				} else {
					first[k], firstReplies[k] = hit, reply
				}
				if i == 0 || errorCase {
					writeJSON(t, "/evidence/native-provider-wire.jsonl", object{"mode": mode, "phase": phase, "route": provider, "error_case": errorCase, "request": hit, "response": json.RawMessage(reply), "status": res.StatusCode})
				}
			}
			writeJSON(t, "/evidence/native-provider-load.jsonl", object{"mode": mode, "phase": phase, "provider": provider, "concurrency": 1, "elapsed_us": durations, "resources": a.sample()})
		}
	}
}

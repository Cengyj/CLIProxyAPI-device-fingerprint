//go:build linux && codexdeviceaudit

package serviceaudit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	model        = "gpt-6-luna"
	key          = "audit-local-client-v1"
	base         = "http://127.0.0.1:8317"
	installation = "x-codex-installation-id"
	turnKey      = "x-codex-turn-metadata"
)

type audit struct {
	t            *testing.T
	peer         *receiver
	dir          string
	client       *http.Client
	proc         *exec.Cmd
	mode         string
	extraConfig  string
	rules        bool
	panel        bool
	clientEvents []json.RawMessage
	reloadOffset int64
}

func (a *audit) config(mode string, extraAPIKeys ...string) {
	// A newly accepted API key precedes executor replacement during reload.
	// Remember the log position so waitScopeReload can also observe the end
	// of this particular reload, without retrying any measured request.
	a.reloadOffset = 0
	if info, err := os.Stat("/evidence/server.log"); err == nil {
		a.reloadOffset = info.Size()
	} else if !os.IsNotExist(err) {
		check(a.t, err)
	}
	a.mode = mode
	management := "disable-control-panel: true"
	if a.panel {
		management = "secret-key: panel-audit-only, disable-control-panel: false"
	}
	cfg := fmt.Sprintf(`config-version: 8
server:
  server-id: "11111111-2222-4333-8444-555555555555"
  host: 127.0.0.1
  port: 8317
  discovery: {enabled: false}
access: {api-keys: %s}
management: {%s, disable-auto-update-panel: true}
routing: {retry: {request-retry: 0}}
oauth:
  auth-dir: %q
  providers:
    codex: {device-fingerprint-mode: %q}
observability: {pprof: {enable: true, addr: '127.0.0.1:8316'}}
`, jsonBytes(append([]string{key}, extraAPIKeys...)), management, filepath.Join(a.dir, "auth"), mode)
	if a.rules {
		cfg += `requests:
  payload:
    override:
      - models: [{name: "*", protocol: codex}]
        params: {"audit.-1": once}
    filter:
      - models: [{name: "*", protocol: codex}]
        params: ["client_metadata"]
`
	}
	tmp := filepath.Join(a.dir, "next.yaml")
	check(a.t, os.WriteFile(tmp, []byte(cfg+a.extraConfig), 0600))
	check(a.t, os.Rename(tmp, filepath.Join(a.dir, "config.yaml")))
}
func (a *audit) start() {
	a.proc = exec.Command("/audit/server", "--local-model", "--config", filepath.Join(a.dir, "config.yaml"))
	a.proc.Dir = a.dir
	a.proc.Env = []string{"HOME=" + a.dir, "SSL_CERT_FILE=/audit/cert.pem", "GOMAXPROCS=2", "PATH=/usr/bin:/bin"}
	if a.panel {
		a.proc.Env = append(a.proc.Env, "MANAGEMENT_STATIC_PATH=/audit/management.html")
	}
	f, err := os.OpenFile("/evidence/server.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	check(a.t, err)
	a.proc.Stdout, a.proc.Stderr = f, f
	check(a.t, a.proc.Start())
	check(a.t, f.Close())
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("GET", base+"/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := a.client.Do(req)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 && bytes.Contains(b, []byte(model)) {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	a.t.Fatal("model registration timed out; see server.log")
}
func (a *audit) stop() {
	if a.proc == nil {
		return
	}
	_ = a.proc.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- a.proc.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = a.proc.Process.Kill()
		<-done
	}
	a.proc = nil
}
func payload(session string) object {
	return object{"model": model, "stream": false, "prompt_cache_key": session,
		"input": []object{{"type": "message", "role": "user", "content": "look up one"}}, "tools": []object{{"type": "function", "name": "lookup", "parameters": object{"type": "object", "properties": object{}}}},
		"client_metadata": object{installation: "client-device", turnKey: `{"installation_id":"client-turn","turn_id":"turn-1","large":9007199254740993,"note":"雪"}`}}
}
func headers(session string) http.Header {
	return http.Header{"Authorization": {"Bearer " + key}, "Content-Type": {"application/json"}, "Thread-Id": {"thread-1"}, "Session-Id": {session}, "X-Codex-Window-Id": {"window-1"}, "X-Client-Request-Id": {"request-1"}, "X-Codex-Installation-Id": {"client-header"}, "X-Codex-Turn-Metadata": {`{"installation_id":"client-header-turn","turn_id":"turn-1"}`}}
}
func (a *audit) http(path string, body object) ([]byte, error) {
	b := jsonBytes(body)
	req, err := http.NewRequest("POST", base+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	session, _ := body["prompt_cache_key"].(string)
	req.Header = headers(session)
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return out, fmt.Errorf("HTTP %d: %s", resp.StatusCode, out)
	}
	return out, err
}
func (a *audit) record(name string, body object, send func() ([]byte, error)) (trace, object) {
	t := a.t
	t.Helper()
	p := a.peer
	p.Lock()
	p.name = name
	n := len(p.records)
	p.Unlock()
	a.clientEvents = nil
	b, err := send()
	check(t, err)
	p.Lock()
	got := append([]trace(nil), p.records[n:]...)
	p.Unlock()
	if len(got) != 1 {
		t.Fatalf("%s: %d upstream sends, response %s", name, len(got), b)
	}
	tr := got[0]
	if tr.Rejection != "" {
		t.Fatalf("%s: %s", name, tr.Rejection)
	}
	var result object
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		check(t, json.Unmarshal(b, &result))
	}
	h := headers(body["prompt_cache_key"].(string))
	h.Set("Authorization", "alias:front-key-1")
	credential, err := os.ReadFile(filepath.Join(a.dir, "auth", "selected.json"))
	check(t, err)
	writeJSON(t, "/evidence/wire.jsonl", object{
		"mode": a.mode, "case": name,
		"credential_file": "selected.json", "credential_sha256": fmt.Sprintf("%x", sha256.Sum256(credential)),
		"input": body, "headers": h, "wire": tr, "client_response": string(b), "client_ws_events": a.clientEvents,
	})
	return tr, result
}
func (a *audit) httpCase(name, path string, body object) (trace, object) {
	return a.record(name, body, func() ([]byte, error) { return a.http(path, body) })
}
func bodyID(tr trace) string {
	var b struct {
		Metadata map[string]any `json:"client_metadata"`
	}
	_ = json.Unmarshal([]byte(tr.Raw), &b)
	v, _ := b.Metadata[installation].(string)
	return v
}
func (a *audit) checkMode(tr trace) string {
	t := a.t
	t.Helper()
	id := bodyID(tr)
	h := tr.Header.Get(installation)
	if a.mode == "off" {
		if id != "client-device" || h != "" {
			t.Fatalf("off body/header %q %q", id, h)
		}
	} else {
		if len(id) != 36 || h != id {
			t.Fatalf("device body/header %q %q", id, h)
		}
	}
	return id
}
func (a *audit) ready() {
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		a.peer.Lock()
		a.peer.name = "reload"
		a.peer.Unlock()
		_, err := a.http("/v1/responses", payload("ready"))
		a.peer.Lock()
		if err == nil && len(a.peer.records) > 0 {
			tr := a.peer.records[len(a.peer.records)-1]
			id := bodyID(tr)
			h := tr.Header.Get(installation)
			if (a.mode == "off" && id == "client-device" && h == "") || (a.mode == "device" && len(id) == 36 && h == id) {
				a.peer.Unlock()
				return
			}
		}
		a.peer.Unlock()
		time.Sleep(60 * time.Millisecond)
	}
	a.t.Fatal("timed out waiting for effective mode")
}
func output(t *testing.T, resp object) object {
	t.Helper()
	items := asList(resp["output"])
	if len(items) != 1 {
		t.Fatalf("output: %v", resp)
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatal(resp)
	}
	return item
}
func toolResult(t *testing.T, resp object) object {
	item := output(t, resp)
	if item["type"] != "function_call" || item["call_id"] == nil {
		t.Fatal(item)
	}
	return object{"type": "function_call_output", "call_id": item["call_id"], "output": "one"}
}
func (a *audit) protocol(label string) string {
	t := a.t
	first := payload("http-a")
	tr, resp := a.httpCase(label+"/http-first", "/v1/responses", first)
	id := a.checkMode(tr)
	next := payload("http-a")
	next["previous_response_id"] = resp["id"]
	next["input"] = []object{first["input"].([]object)[0], output(t, resp), toolResult(t, resp)}
	ht, r := a.httpCase(label+"/http-history", "/v1/responses", next)
	if a.checkMode(ht) != id || output(t, r)["type"] != "message" {
		t.Fatal("HTTP history")
	}
	wsbody := payload("ws-a")
	wsbody["type"] = "response.create"
	c, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8317/v1/responses", headers("ws-a"))
	check(t, err)
	defer c.Close()
	send := func(body object) func() ([]byte, error) {
		return func() ([]byte, error) {
			if e := c.WriteJSON(body); e != nil {
				return nil, e
			}
			_ = c.SetReadDeadline(time.Now().Add(6 * time.Second))
			for {
				_, raw, e := c.ReadMessage()
				if e != nil {
					return nil, e
				}
				a.clientEvents = append(a.clientEvents, json.RawMessage(raw))
				var event object
				if e = json.Unmarshal(raw, &event); e != nil {
					return nil, e
				}
				switch event["type"] {
				case "response.completed":
					return jsonBytes(event["response"]), nil
				case "error", "response.failed":
					return nil, fmt.Errorf("%v", event)
				}
			}
		}
	}
	wt, firstWS := a.record(label+"/ws-first", wsbody, send(wsbody))
	if !wt.WS || a.checkMode(wt) != id {
		t.Fatal("WS/HTTP identity mismatch")
	}
	second := payload("ws-a")
	second["type"] = "response.create"
	second["previous_response_id"] = firstWS["id"]
	second["input"] = []object{toolResult(t, firstWS)}
	wt2, last := a.record(label+"/ws-continuation", second, send(second))
	if !wt2.WS || wt2.Connection != wt.Connection || a.checkMode(wt2) != id || output(t, last)["type"] != "message" {
		t.Fatal("WS continuation")
	}
	return id
}
func (a *audit) shapes(label string) {
	for _, s := range []string{"none", "partial", "invalid", "scalar", "null", "empty", "encoded-null", "array", "compact", "sse"} {
		b := payload("shape-" + s)
		switch s {
		case "none":
			delete(b, "client_metadata")
		case "partial":
			b["client_metadata"] = object{turnKey: `{"turn_id":"x"}`}
		case "invalid":
			b["client_metadata"] = object{turnKey: "broken"}
		case "scalar":
			b["client_metadata"] = "x"
		case "null":
			b["client_metadata"] = nil
		case "empty":
			b["client_metadata"] = object{turnKey: ""}
		case "encoded-null":
			b["client_metadata"] = object{turnKey: "null"}
		case "array":
			b["client_metadata"] = object{turnKey: []int{1}}
		case "sse":
			b["stream"] = true
		}
		path := "/v1/responses"
		if s == "compact" {
			path += "/compact"
		}
		tr, _ := a.httpCase(label+"/"+s, path, b)
		if s == "compact" || s == "sse" {
			a.checkMode(tr)
		}
	}
}
func (a *audit) sample() object {
	t := a.t
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", a.proc.Process.Pid))
	check(t, err)
	rss := regexp.MustCompile(`VmRSS:\s+(\d+)`).FindSubmatch(b)
	if len(rss) < 2 {
		t.Fatal("missing RSS")
	}
	resp, err := a.client.Get("http://127.0.0.1:8316/debug/pprof/goroutine?debug=1")
	check(t, err)
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	check(t, err)
	fields := strings.Fields(line)
	n, err := strconv.Atoi(fields[len(fields)-1])
	check(t, err)
	return object{"rss_KiB": string(rss[1]), "goroutines": n}
}
func (a *audit) load(label string) {
	const width = 4
	const count = 64
	a.peer.Lock()
	a.peer.name = "load"
	a.peer.Unlock()
	b := payload("load")
	delete(b, "tools")
	samples := []object{a.sample()}
	handshakes := a.peer.handshakes.Load()
	var durations []time.Duration
	var failures int
	start := time.Now()
	for wave := 0; wave < 4; wave++ {
		var wg sync.WaitGroup
		var mu sync.Mutex
		for j := 0; j < width; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < count/4/width; k++ {
					t0 := time.Now()
					_, err := a.http("/v1/responses", b)
					lat := time.Since(t0)
					mu.Lock()
					if err != nil {
						failures++
					}
					durations = append(durations, lat)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		samples = append(samples, a.sample())
	}
	elapsed := time.Since(start)
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	pct := func(p int) float64 { return float64(durations[(count*p+99)/100-1].Microseconds()) / 1000 }
	writeJSON(a.t, "/evidence/load.jsonl", object{"case": label, "requests": count, "concurrency": width, "errors": failures, "ws_handshakes_during_http_load": a.peer.handshakes.Load() - handshakes, "rps_including_sampling": float64(count) / elapsed.Seconds(), "p50_ms": pct(50), "p95_ms": pct(95), "p99_ms": pct(99), "resources": samples})
	if failures != 0 {
		a.t.Fatalf("load errors %d", failures)
	}
}
func TestRunningService(t *testing.T) {
	if _, err := os.Stat("/audit/server"); err != nil {
		t.Fatal("run with run.sh")
	}
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 8 * time.Second}}
	check(t, os.Mkdir(filepath.Join(a.dir, "auth"), 0700))
	auth := object{"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a", "chatgpt_user_id": "member-one", "plan_type": "self_serve_business_prolite", "plan_type_defaulted": false, "expired": "2099-01-01T00:00:00Z", "websockets": true}
	check(t, os.WriteFile(filepath.Join(a.dir, "auth", "selected.json"), jsonBytes(auth), 0600))
	a.config("off")
	a.start()
	defer a.stop()
	stable := ""
	for _, phase := range []struct{ label, mode string }{{"off", "off"}, {"device", "device"}, {"rollback", "off"}} {
		a.config(phase.mode)
		a.ready()
		id := a.protocol(phase.label)
		if phase.mode == "device" {
			stable = id
		}
		if phase.label != "rollback" {
			a.shapes(phase.label)
			a.load(phase.label)
		}
	}
	a.stop()
	a.config("device")
	a.start()
	tr, _ := a.httpCase("restart", "/v1/responses", payload("restart"))
	if a.checkMode(tr) != stable {
		t.Fatal("restart changed ID")
	}
	seen := map[string]bool{stable: true}
	for _, alias := range []string{"two", "three", "four", "outside"} {
		a.stop()
		auth["chatgpt_user_id"] = "member-" + alias
		auth["access_token"] = "synthetic-" + alias
		if alias == "outside" {
			auth["account_id"] = "workspace-b"
		}
		check(t, os.WriteFile(filepath.Join(a.dir, "auth", "selected.json"), jsonBytes(auth), 0600))
		a.start()
		tr, _ := a.httpCase("isolation-"+alias, "/v1/responses", payload("isolation"))
		id := a.checkMode(tr)
		if seen[id] {
			t.Fatalf("member alias %s shared ID", alias)
		}
		seen[id] = true
	}
	a.stop()
	a.rules = true
	a.config("device")
	auth["headers"] = object{"X-Codex-Installation-Id": "admin-header"}
	check(t, os.WriteFile(filepath.Join(a.dir, "auth", "selected.json"), jsonBytes(auth), 0600))
	a.start()
	override, _ := a.httpCase("admin-filter", "/v1/responses", payload("rules"))
	var final object
	check(t, json.Unmarshal([]byte(override.Raw), &final))
	audit := asList(final["audit"])
	if _, ok := final["client_metadata"]; ok || override.Header.Get(installation) != "admin-header" || len(audit) != 1 || audit[0] != "once" {
		t.Fatal("final admin rules changed", override.Raw, override.Header)
	}
}

//go:build linux && codexdeviceaudit && codexdevicecommercial

package serviceaudit

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const commercialWorkers = 4

// Use the same public route, credential and TLS peer as the wire replay. The
// load session needs no continuation bookkeeping. Pre-encode the client input.
func steadyBody(large bool) []byte {
	b := payload("load")
	delete(b, "tools")
	if large {
		delete(b, "client_metadata")
		items := make([]object, 128)
		for i := range items {
			items[i] = object{"type": "message", "role": "user", "content": strings.Repeat("history ", 128)}
		}
		b["input"] = items
	}
	return jsonBytes(b)
}

func postSteady(client *http.Client, input []byte) error {
	req, err := http.NewRequest("POST", base+"/v1/responses", bytes.NewReader(input))
	if err != nil {
		return err
	}
	req.Header = headers("load")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var reply struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.Status != "completed" || !strings.HasPrefix(reply.ID, "resp_audit_") {
		return fmt.Errorf("unexpected upstream response (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// /proc/PID/stat fields 14 and 15 aggregate userspace and kernel time for
// the CPA process. Keep the original clock ticks in the machine-readable data.
func serverTicks(t *testing.T, pid int) int64 {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	check(t, err)
	fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
	user, err := strconv.ParseInt(fields[11], 10, 64)
	check(t, err)
	kernel, err := strconv.ParseInt(fields[12], 10, 64)
	check(t, err)
	return user + kernel
}

// cgroup v2 reports time and throttling for both the probe and the CPA
// process. These counters complement the server-only CPU ticks above.
func quotaCounters(t *testing.T) map[string]int64 {
	t.Helper()
	raw, err := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	if os.IsNotExist(err) {
		return nil
	}
	check(t, err)
	counters := make(map[string]int64)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("unexpected cpu.stat field %q", line)
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		check(t, err)
		counters[fields[0]] = n
	}
	return counters
}

func steadyWave(client *http.Client, input []byte, sample []int64) (time.Duration, int, error) {
	var group sync.WaitGroup
	failures := make([]int, commercialWorkers)
	first := make([]error, commercialWorkers)
	start := time.Now()
	for w := 0; w < commercialWorkers; w++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := w; i < len(sample); i += commercialWorkers {
				then := time.Now()
				err := postSteady(client, input)
				sample[i] = time.Since(then).Nanoseconds()
				if err != nil {
					failures[w]++
					if first[w] == nil {
						first[w] = err
					}
				}
			}
		}()
	}
	group.Wait()
	elapsed := time.Since(start)
	total := 0
	var representative error
	for w, count := range failures {
		total += count
		if representative == nil {
			representative = first[w]
		}
	}
	return elapsed, total, representative
}

// Validate the actual large history and installation fields outside the clock.
func (a *audit) checkSteadyInput(shape string, input []byte) {
	t := a.t
	a.peer.Lock()
	at := len(a.peer.records)
	a.peer.name = "validate-" + shape
	a.peer.Unlock()
	check(t, postSteady(a.client, input))
	a.peer.Lock()
	a.peer.name = "load"
	batch := append([]trace(nil), a.peer.records[at:]...)
	a.peer.Unlock()
	if len(batch) != 1 || batch[0].Rejection != "" {
		t.Fatal("steady preflight capture", shape)
	}
	tr := batch[0]
	var got, source struct {
		Input    []struct{ Type, Role, Content string }
		Metadata map[string]string `json:"client_metadata"`
	}
	check(t, json.Unmarshal(input, &source))
	check(t, json.Unmarshal([]byte(tr.Raw), &got))
	if len(got.Input) != len(source.Input) {
		t.Fatal("lost history", shape)
	}
	for i := range source.Input {
		if source.Input[i] != got.Input[i] {
			t.Fatal("changed history", shape, i)
		}
	}
	if shape == "small" {
		a.checkMode(tr)
		return
	}
	if a.inject {
		if len(got.Metadata) != 1 || got.Metadata[installation] != "58983c6b-edd0-42c5-905c-5a3b3beb2175" || tr.Header.Get(installation) != got.Metadata[installation] {
			t.Fatal("large injection")
		}
	} else if got.Metadata != nil || tr.Header.Get(installation) != "" {
		t.Fatal("unexpected large metadata")
	}
}

func (a *audit) steadyCase(mode, shape string, input []byte, count int) {
	t := a.t
	isLarge := shape == "large"
	warm := 64
	if isLarge {
		warm = 8
	}
	_, _, err := steadyWave(a.client, input, make([]int64, warm))
	check(t, err)
	a.peer.Lock()
	sendsBefore := a.peer.next
	a.peer.Unlock()
	conns := a.peer.connections.Load()
	handshakes := a.peer.handshakes.Load()
	resources := []object{a.sample()}
	timings := make([]int64, count)
	var elapsed time.Duration
	var ticks int64
	quota := make(map[string]int64)
	failures := 0
	var first error
	for wave := 0; wave < 4; wave++ {
		beforeQuota := quotaCounters(t)
		t0 := serverTicks(t, a.proc.Process.Pid)
		d, n, err := steadyWave(a.client, input, timings[wave*count/4:(wave+1)*count/4])
		ticks += serverTicks(t, a.proc.Process.Pid) - t0
		for k, total := range quotaCounters(t) {
			quota[k] += total - beforeQuota[k]
		}
		elapsed += d
		failures += n
		if err != nil && first == nil {
			first = err
		}
		resources = append(resources, a.sample())
	}
	a.peer.Lock()
	sends := a.peer.next - sendsBefore
	a.peer.Unlock()
	// Keep every latency for recomputation. Writing evidence and sampling
	// pprof are outside the throughput clock.
	f, err := os.Create("/evidence/" + mode + "-" + shape + "-ns.json.gz")
	check(t, err)
	compressed := gzip.NewWriter(f)
	check(t, json.NewEncoder(compressed).Encode(timings))
	check(t, compressed.Close())
	check(t, f.Close())
	sort.Slice(timings, func(i, j int) bool { return timings[i] < timings[j] })
	ms := func(percent int) float64 { return float64(timings[(count*percent+99)/100-1]) / 1e6 }
	data := object{
		"mode": mode, "shape": shape, "input_bytes": len(input),
		"count": count, "warm": warm, "workers": commercialWorkers, "waves": 4,
		"upstream_sends": sends, "errors": failures,
		"extra_upstream_tcp": a.peer.connections.Load() - conns, "ws_handshakes": a.peer.handshakes.Load() - handshakes,
		"elapsed_ns": elapsed.Nanoseconds(), "rps": float64(count) / elapsed.Seconds(),
		"p50_ms": ms(50), "p95_ms": ms(95), "p99_ms": ms(99),
		"cpu_ticks": ticks, "cgroup_cpu": quota, "resources": resources,
	}
	writeJSON(t, "/evidence/steady.jsonl", data)
	if sends != count || failures != 0 {
		t.Fatalf("%s/%s: sends=%d errors=%d first=%v", mode, shape, sends, failures, first)
	}
}

func (a *audit) profileSteady(input []byte, name string) {
	t := a.t
	stop := make(chan struct{})
	done := make(chan error, commercialWorkers)
	for i := 0; i < commercialWorkers; i++ {
		go func() {
			for {
				select {
				case <-stop:
					done <- nil
					return
				default:
					if err := postSteady(a.client, input); err != nil {
						done <- err
						return
					}
				}
			}
		}()
	}
	// Only the separate exploratory run enables profiling.
	resp, err := http.Get("http://127.0.0.1:8316/debug/pprof/profile?seconds=6")
	var profile []byte
	if err == nil {
		profile, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil && resp.StatusCode != 200 {
			err = fmt.Errorf("pprof HTTP %d", resp.StatusCode)
		}
	}
	close(stop)
	for i := 0; i < commercialWorkers; i++ {
		if workerErr := <-done; err == nil {
			err = workerErr
		}
	}
	check(t, err)
	check(t, os.WriteFile("/evidence/"+name+".pprof", profile, 0600))
}

// Read the service's live heap independently of the timed requests. A forced
// GC after the last wave separates retained objects from reserved process RSS.
func (a *audit) captureHeap(label string, after bool) {
	t := a.t
	url := "http://127.0.0.1:8316/debug/pprof/heap"
	phase := "start"
	if after {
		phase = "end"
		resp, err := a.client.Get(url + "?gc=1")
		check(t, err)
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		check(t, err)
		if resp.StatusCode != 200 {
			t.Fatalf("heap profile HTTP %d", resp.StatusCode)
		}
		check(t, os.WriteFile("/evidence/"+label+"-heap.pprof", raw, 0600))
	}
	resp, err := a.client.Get(url + "?debug=1")
	check(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	check(t, err)
	if resp.StatusCode != 200 {
		t.Fatalf("heap stats HTTP %d", resp.StatusCode)
	}
	stats := make(map[string]uint64)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != "#" || fields[2] != "=" {
			continue
		}
		switch fields[1] {
		case "HeapAlloc", "HeapInuse", "HeapSys", "HeapIdle", "HeapReleased", "TotalAlloc", "NumGC":
			n, err := strconv.ParseUint(fields[3], 10, 64)
			check(t, err)
			stats[fields[1]] = n
		}
	}
	if len(stats) != 7 {
		t.Fatal("missing heap counters", stats)
	}
	writeJSON(t, "/evidence/heap.jsonl", object{"mode": label, "phase": phase, "go": stats, "process": a.sample()})
}

func newCommercialAudit(t *testing.T) *audit {
	t.Helper()
	a := &audit{t: t, peer: newReceiver(t), dir: t.TempDir(), client: &http.Client{Timeout: 10 * time.Second}}
	t.Cleanup(a.client.CloseIdleConnections)
	check(t, os.Mkdir(filepath.Join(a.dir, "auth"), 0700))
	auth := object{"type": "codex", "access_token": "synthetic-one", "account_id": "workspace-a", "chatgpt_user_id": "member-one", "plan_type": "self_serve_business_prolite", "plan_type_defaulted": false, "expired": "2099-01-01T00:00:00Z", "websockets": true}
	check(t, os.WriteFile(filepath.Join(a.dir, "auth", "selected.json"), jsonBytes(auth), 0600))
	return a
}

func TestCommercialDeviceService(t *testing.T) {
	a := newCommercialAudit(t)
	for _, label := range strings.Split(os.Getenv("CPA_AUDIT_MODES"), ",") {
		mode := "device"
		if label == "off" {
			mode = "off"
		} else if label != "device" && label != "inject" {
			t.Fatal("invalid mode")
		}
		a.config(mode, label == "inject")
		a.start()
		func() {
			defer a.stop()
			a.ready()
			a.protocol(label)
			captureHeap := os.Getenv("CPA_AUDIT_HEAP") == "1"
			if captureHeap {
				a.captureHeap(label, false)
			}
			a.peer.Lock()
			a.peer.name = "load"
			a.peer.Unlock()
			for i, shape := range []string{"small", "large"} {
				input := steadyBody(i == 1)
				a.checkSteadyInput(shape, input)
				if os.Getenv("CPA_AUDIT_PROFILE") == "1" {
					a.profileSteady(input, label+"-"+shape)
					continue
				}
				count := 4096
				if i == 1 {
					count = 256
				}
				a.steadyCase(label, shape, input, count)
			}
			if captureHeap {
				a.captureHeap(label, true)
			}
		}()
	}
}

// Four real clients stay active across atomic rewrites. Advance only when the
// upstream has observed the target configuration from each client.
func TestCommercialDeviceHotReloadTraffic(t *testing.T) {
	a := newCommercialAudit(t)
	a.config("off", false)
	a.start()
	defer a.stop()
	stop := make(chan struct{})
	fail := make(chan error, commercialWorkers)
	var workers sync.WaitGroup
	for w := 0; w < commercialWorkers; w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			b := payload(fmt.Sprintf("reload-client-%d", w))
			delete(b, "tools")
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-stop:
					return
				case <-tick.C:
					if _, err := a.http("/v1/responses", b); err != nil {
						fail <- err
						return
					}
				}
			}
		}()
	}
	var once sync.Once
	finish := func() { once.Do(func() { close(stop); workers.Wait() }) }
	defer finish()
	const stable = "58983c6b-edd0-42c5-905c-5a3b3beb2175"
	cursor := 0
	classify := func(tr trace) (string, string) {
		var b struct {
			Metadata map[string]string `json:"client_metadata"`
			Session  string            `json:"prompt_cache_key"`
		}
		check(t, json.Unmarshal([]byte(tr.Raw), &b))
		if tr.Rejection != "" || tr.WS || tr.Header.Get("Authorization") != "alias:one" || tr.Header.Get("Chatgpt-Account-Id") != "workspace-a" {
			t.Fatal("unexpected upstream", tr)
		}
		var bodyTurn, headerTurn struct {
			ID string `json:"installation_id"`
		}
		check(t, json.Unmarshal([]byte(b.Metadata[turnKey]), &bodyTurn))
		check(t, json.Unmarshal([]byte(tr.Header.Get(turnKey)), &headerTurn))
		id, h := b.Metadata[installation], tr.Header.Values(installation)
		switch {
		case id == "client-device" && bodyTurn.ID == "client-turn" && headerTurn.ID == "client-header-turn" && len(h) == 0:
			return b.Session, "off"
		case id == stable && bodyTurn.ID == id && headerTurn.ID == id && len(h) == 0:
			return b.Session, "device"
		case id == stable && bodyTurn.ID == id && headerTurn.ID == id && len(h) == 1 && h[0] == id:
			return b.Session, "inject"
		default:
			t.Fatalf("mixed attempt %s %q %q %q %v", b.Session, id, bodyTurn.ID, headerTurn.ID, h)
		}
		return "", ""
	}
	pending := func() []trace {
		a.peer.Lock()
		defer a.peer.Unlock()
		batch := append([]trace(nil), a.peer.records[cursor:]...)
		cursor += len(batch)
		return batch
	}
	var sequence []object
	previous := "off"
	for _, want := range []string{"off", "device", "inject", "off", "inject", "device", "off"} {
		mode := "device"
		if want == "off" {
			mode = "off"
		}
		a.config(mode, want == "inject")
		deadline := time.Now().Add(8 * time.Second)
		seen := map[string]bool{}
		counts := map[string]int{}
		start := cursor
		for len(seen) < commercialWorkers {
			select {
			case err := <-fail:
				t.Fatal(err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %s, clients=%v", want, seen)
			}
			for _, tr := range pending() {
				client, state := classify(tr)
				if state != previous && state != want {
					t.Fatalf("unexpected mode during %s to %s: %s", previous, want, state)
				}
				counts[state]++
				if state == want {
					seen[client] = true
				}
			}
			if cursor > 8192 {
				t.Fatal("reload did not settle within request budget")
			}
			if len(seen) < commercialWorkers {
				time.Sleep(4 * time.Millisecond)
			}
		}
		sequence = append(sequence, object{"from": previous, "to": want, "start": start, "end": cursor, "counts": counts, "clients": len(seen)})
		previous = want
	}
	finish()
	select {
	case err := <-fail:
		t.Fatal(err)
	default:
	}
	for _, tr := range pending() {
		_, state := classify(tr)
		if state != "off" {
			t.Fatal("unexpected final", state)
		}
	}
	writeJSON(t, "/evidence/reload.jsonl", object{"requests": cursor, "clients": commercialWorkers, "sequence": sequence})
}

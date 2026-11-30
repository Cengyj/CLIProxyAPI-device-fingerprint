//go:build linux && codexdeviceaudit && codexdeviceisolation && codexdevicecommercial && codexdevicewsload

package serviceaudit

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func wsToolExchange(a *audit, c *isolationConversation) error {
	first := payload(c.session)
	if c.second != nil {
		message := asList(c.second["output"])[0].(object)
		first["input"] = []object{message, first["input"].([]object)[0]}
	}
	c.events[0] = nil
	response, err := c.send(a, first, 0)
	if err != nil {
		return err
	}
	items := asList(response["output"])
	if len(items) != 1 {
		return fmt.Errorf("expected one issued call, got %d items", len(items))
	}
	call, _ := items[0].(object)
	parent, _ := response["id"].(string)
	callID, _ := call["call_id"].(string)
	if call["type"] != "function_call" || callID == "" || parent == "" {
		return fmt.Errorf("missing issued call or parent")
	}
	second := payload(c.session)
	second["previous_response_id"] = parent
	second["input"] = []object{{"type": "function_call_output", "call_id": callID, "output": c.session}}
	c.events[1] = nil
	c.second, err = c.send(a, second, 1)
	if err == nil {
		items = asList(c.second["output"])
		if len(items) != 1 {
			return fmt.Errorf("expected one tool result response, got %d items", len(items))
		}
		message, _ := items[0].(object)
		if message["type"] != "message" {
			return fmt.Errorf("tool result was not accepted")
		}
	}
	return err
}

// This container only uses port 443 for its loopback upstream. Check the
// kernel's connection state independently of the executor's session map.
func establishedUpstreamSockets(t *testing.T) int {
	t.Helper()
	total := 0
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(path)
		if path == "/proc/net/tcp6" && os.IsNotExist(err) {
			continue
		}
		check(t, err)
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 4 && strings.HasSuffix(fields[2], ":01BB") && fields[3] == "01" {
				total++
			}
		}
	}
	return total
}

func TestRunningServiceDuplexLoad(t *testing.T) {
	modes := os.Getenv("CPA_AUDIT_WS_MODES")
	if modes == "" {
		modes = "off,device,inject"
	}
	for _, label := range strings.Split(modes, ",") {
		t.Run(label, func(t *testing.T) {
			if label != "off" && label != "device" && label != "inject" {
				t.Fatalf("unknown mode %q", label)
			}
			a := newCommercialAudit(t)
			mode := "device"
			if label == "off" {
				mode = "off"
			}
			a.config(mode, label == "inject")
			path := filepath.Join(a.dir, "config.yaml")
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			check(t, err)
			_, err = f.WriteString("\nupstream:\n  codex:\n    response-steering: true\n")
			check(t, err)
			check(t, f.Close())
			a.start()
			defer a.stop()
			a.ready()
			sampleHeap := os.Getenv("CPA_AUDIT_WS_HEAP") == "1"
			if sampleHeap {
				a.captureHeap(label+"-before", true)
			}
			const lanes = 4
			conversations := make(map[string]*isolationConversation)
			var clients [lanes]*isolationConversation
			for n := range clients {
				key := fmt.Sprintf("load-%s-%d", label, n)
				c := &isolationConversation{session: key, ws: true, credential: isolationAccounts[0]}
				clients[n], conversations[key] = c, c
				defer func() {
					if c.socket != nil {
						_ = c.socket.Close()
					}
				}()
			}
			owners := make(map[int64]string)
			waves := []int{8, 64, 64, 64, 64}
			trial := os.Getenv("CPA_AUDIT_WS_TRIAL")
			long := trial == "wstail" || trial == "wsprofile"
			if long {
				// Keep the peer's captured history bounded to a single wave.
				waves = []int{64}
				for range 16 {
					waves = append(waves, 128)
				}
			}
			var profileDone chan error
			for wave, cycles := range waves {
				a.peer.Lock()
				a.peer.records = nil
				clear(a.peer.responses)
				a.peer.Unlock()
				samples := make([]int64, lanes*cycles)
				var offsets []int64
				var pressureBefore map[string]int64
				errs := make([]error, lanes)
				var workers sync.WaitGroup
				var quotaBefore map[string]int64
				if long {
					quotaBefore = quotaCounters(t)
					pressureBefore = wsCPUPressure(t)
					offsets = make([]int64, len(samples))
				}
				if trial == "wsprofile" && wave == 1 {
					profileDone = make(chan error, 1)
					go func() { profileDone <- captureWSCPU(a, label) }()
				}
				start := time.Now()
				for n, c := range clients {
					workers.Add(1)
					go func() {
						defer workers.Done()
						for i := range cycles {
							at := time.Now()
							if long {
								offsets[n*cycles+i] = at.Sub(start).Nanoseconds()
							}
							if err := wsToolExchange(a, c); err != nil {
								errs[n] = err
								return
							}
							samples[n*cycles+i] = time.Since(at).Nanoseconds()
						}
					}()
				}
				workers.Wait()
				elapsed := time.Since(start)
				if long {
					window := quotaCounters(t)
					for key := range window {
						window[key] -= quotaBefore[key]
					}
					pressure := wsCPUPressure(t)
					for key := range pressure {
						pressure[key] -= pressureBefore[key]
					}
					writeJSON(t, "/evidence/ws-windows.jsonl", object{
						"mode": label, "wave": wave, "start_unix_ns": start.UnixNano(),
						"elapsed_ns": elapsed.Nanoseconds(), "exchange_start_ns": offsets,
						"cgroup_cpu": window, "cpu_pressure_us": pressure,
					})
				}
				for _, err := range errs {
					check(t, err)
				}
				a.peer.Lock()
				captured := a.peer.records
				a.peer.Unlock()
				if len(captured) != 2*len(samples) || a.peer.handshakes.Load() != lanes {
					t.Fatalf("wave %d upstream frames=%d dials=%d", wave, len(captured), a.peer.handshakes.Load())
				}
				perLane := map[string]int{}
				for _, tr := range captured {
					var body struct {
						Session string `json:"prompt_cache_key"`
					}
					check(t, json.Unmarshal([]byte(tr.Raw), &body))
					c := conversations[body.Session]
					if c == nil {
						t.Fatalf("unknown upstream session %q", body.Session)
					}
					isolationFields(t, tr, c, mode, label == "inject")
					if owner := owners[tr.Connection]; owner != "" && owner != c.session {
						t.Fatal("physical connection reused by", owner, c.session)
					}
					owners[tr.Connection] = c.session
					perLane[c.session]++
				}
				for key := range conversations {
					if perLane[key] != 2*cycles {
						t.Fatalf("%s received %d frames", key, perLane[key])
					}
				}
				writeJSON(t, "/evidence/ws-load.jsonl", object{"mode": label, "wave": wave, "exchange_ns": samples, "elapsed_ns": elapsed.Nanoseconds(), "upstream_frames": len(captured), "handshakes_total": a.peer.handshakes.Load(), "resources": a.sample(), "cpu_ticks": serverTicks(t, a.proc.Process.Pid), "cgroup_cpu": quotaCounters(t)})
			}
			if profileDone != nil {
				check(t, <-profileDone)
			}
			active := establishedUpstreamSockets(t)
			if active != lanes {
				t.Fatalf("active upstream connections=%d, want %d", active, lanes)
			}
			if sampleHeap {
				a.captureHeap(label+"-active", true)
			}
			for _, c := range clients {
				check(t, c.socket.Close())
				c.socket = nil
			}
			deadline := time.Now().Add(5 * time.Second)
			for establishedUpstreamSockets(t) > 0 {
				if time.Now().After(deadline) {
					t.Fatal("upstream connections outlived closed downstream sockets")
				}
				time.Sleep(10 * time.Millisecond)
			}
			writeJSON(t, "/evidence/ws-close.jsonl", object{"mode": label, "established_before_close": active, "established_after_close": 0})
			if sampleHeap {
				a.captureHeap(label+"-closed", true)
			}
		})
	}
}

// Linux PSI counts wall time in which runnable tasks wait for a CPU. The
// container contains both the running CPA service and the probe/receiver.
func wsCPUPressure(t *testing.T) map[string]int64 {
	raw, err := os.ReadFile("/sys/fs/cgroup/cpu.pressure")
	if os.IsNotExist(err) {
		return nil
	}
	check(t, err)
	totals := make(map[string]int64)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		for _, field := range fields[1:] {
			if value, ok := strings.CutPrefix(field, "total="); ok {
				total, err := strconv.ParseInt(value, 10, 64)
				check(t, err)
				totals[fields[0]] = total
			}
		}
	}
	return totals
}

// Capture the CPA process independently of the client and loopback upstream.
// Only dedicated profile runs enable the sampler.
func captureWSCPU(a *audit, label string) error {
	resp, err := a.client.Get("http://127.0.0.1:8316/debug/pprof/profile?seconds=1")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("CPU profile HTTP %d", resp.StatusCode)
	}
	profile, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return os.WriteFile("/evidence/"+label+"-cpu.pprof", profile, 0600)
}

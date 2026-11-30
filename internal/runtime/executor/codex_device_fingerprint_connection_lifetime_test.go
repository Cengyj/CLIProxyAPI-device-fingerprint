package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	log "github.com/sirupsen/logrus"
)

type codexSocketHistoryPeer struct {
	*httptest.Server
	connections atomic.Int32
	frames      atomic.Int32
	wrongParent atomic.Int32
	wrongDevice atomic.Int32
	closed      chan int32
}

// Give every socket a distinct response sequence. A real parent from a
// different socket must fail even if an account and installation match.
func newCodexSocketHistoryPeer(t *testing.T, wantBodyID, wantHeaderID string) *codexSocketHistoryPeer {
	t.Helper()
	p := &codexSocketHistoryPeer{closed: make(chan int32, 4)}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		id := p.connections.Add(1)
		defer func() {
			_ = conn.Close()
			p.closed <- id
		}()
		if wantBodyID != "" && r.Header.Get("X-Codex-Installation-Id") != wantHeaderID {
			p.wrongDevice.Add(1)
		}
		last := ""
		for turn := 1; ; turn++ {
			_, frame, err := conn.ReadMessage()
			if err != nil {
				return
			}
			p.frames.Add(1)
			if wantBodyID != "" && ojson.GetBytes(frame, "client_metadata.x-codex-installation-id").String() != wantBodyID {
				p.wrongDevice.Add(1)
			}
			if parent := ojson.GetBytes(frame, "previous_response_id").String(); parent != "" && parent != last {
				p.wrongParent.Add(1)
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status":409,"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"parent belongs to another connection"}}`))
				continue
			}
			last = fmt.Sprintf("wire-%d-%d", id, turn)
			if err = conn.WriteMessage(websocket.TextMessage, fmt.Appendf(nil, `{"type":"response.completed","response":{"id":%q,"status":"completed","output":[]}}`, last)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(p.Close)
	return p
}

func TestCodexDeviceFingerprintContinuationNeedsUsedSocket(t *testing.T) {
	for _, binding := range []string{"previous", "required"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", binding, stream), func(t *testing.T) {
				peer := newCodexSocketHistoryPeer(t, "", "")
				inject := true
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &inject}})
				exec.store = &codexWebsocketSessionStore{}
				defer exec.CloseExecutionSession(t.Name())
				opts, auth := managedInstructionsOptions(t), codexDeviceWSAuth(peer.URL)
				full := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}
				old, err := exec.Execute(t.Context(), auth, full, opts)
				if err != nil {
					t.Fatal(err)
				}
				parent := ojson.GetBytes(old.Payload, "id").String()
				if parent == "" {
					t.Fatal("missing real parent", string(old.Payload))
				}
				// A new installation needs a new physical 101. Cancel before its
				// first business frame, leaving that socket available for a full turn.
				next := auth.Clone()
				next.Metadata["codex_installation_id"] = codexDeviceTestB
				ctx, cancel := context.WithCancel(t.Context())
				canceled := opts
				canceled.ExecutionLifecycle = &cancelOnCodexDeviceBind{cancel: cancel}
				err = runCodexDeviceWSTurn(t, exec, ctx, next, canceled, string(full.Payload), stream)
				cancel()
				if !errors.Is(err, context.Canceled) || peer.connections.Load() != 2 || peer.frames.Load() != 1 {
					t.Fatalf("cold cancellation: err=%v handshakes=%d frames=%d", err, peer.connections.Load(), peer.frames.Load())
				}
				boundCtx := t.Context()
				body := string(full.Payload)
				if binding == "previous" {
					body = fmt.Sprintf(`{"input":[],"previous_response_id":%q}`, parent)
				} else {
					boundCtx = core.WithRequiredUpstreamWebsocket(boundCtx)
				}
				err = runCodexDeviceWSTurn(t, exec, boundCtx, next, opts, body, stream)
				if !core.IsUpstreamWebsocketReplayRequired(err) || peer.frames.Load() != 1 || peer.connections.Load() != 2 {
					t.Fatalf("context sent to a 101 with no business frame: err=%v handshakes=%d frames=%d foreign_parents=%d", err, peer.connections.Load(), peer.frames.Load(), peer.wrongParent.Load())
				}
				fresh, err := exec.Execute(t.Context(), next, full, opts)
				if err != nil {
					t.Fatal(err)
				}
				realParent := ojson.GetBytes(fresh.Payload, "id").String()
				if realParent == "" || realParent == parent {
					t.Fatal("replacement did not establish its own parent")
				}
				body = fmt.Sprintf(`{"input":[],"previous_response_id":%q}`, realParent)
				err = runCodexDeviceWSTurn(t, exec, core.WithRequiredUpstreamWebsocket(t.Context()), next, opts, body, stream)
				if err != nil || peer.frames.Load() != 3 || peer.connections.Load() != 2 || peer.wrongParent.Load() != 0 {
					t.Fatalf("valid context after a full turn: err=%v handshakes=%d frames=%d foreign_parents=%d", err, peer.connections.Load(), peer.frames.Load(), peer.wrongParent.Load())
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintRemoveEphemeralWebsocket(t *testing.T) {
	for _, stage := range []string{"before-registration", "upgrade", "upgrade-426", "response"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", stage, stream), func(t *testing.T) {
				arrived, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var upgrades, frames, fallback atomic.Int32
				peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !websocket.IsWebSocketUpgrade(r) {
						fallback.Add(1)
						http.Error(w, "unexpected fallback", http.StatusBadRequest)
						return
					}
					defer close(finished)
					upgrades.Add(1)
					if stage != "response" && stage != "before-registration" {
						close(arrived)
						<-release
					}
					if stage == "upgrade-426" {
						http.Error(w, "upgrade refused", http.StatusUpgradeRequired)
						return
					}
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer conn.Close()
					if _, _, err = conn.ReadMessage(); err != nil {
						return
					}
					frames.Add(1)
					if stage == "response" {
						close(arrived)
						<-release
					}
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"late","status":"completed","output":[]}}`))
				}))
				defer peer.Close()
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
				exec.store = &codexWebsocketSessionStore{}
				manager := cliproxyauth.NewManager(nil, nil, nil)
				manager.RegisterExecutor(exec)
				auth, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
				if err != nil {
					t.Fatal(err)
				}
				opts := managedInstructionsOptions(t)
				delete(opts.Metadata, core.ExecutionSessionMetadataKey)
				done := make(chan error, 1)
				ctx := t.Context()
				if stage == "before-registration" {
					manager.Remove(ctx, auth.ID)
					ctx = core.WithWebsocketAuthCheck(ctx, func(id string) bool {
						current, ok := manager.GetByID(id)
						return ok && !current.Disabled
					})
				}
				go func() { done <- runCodexDeviceWSTurn(t, exec, ctx, auth, opts, `{"input":[]}`, stream) }()
				if stage != "before-registration" {
					<-arrived
					manager.Remove(ctx, auth.ID)
				}
				close(release)
				err = <-done
				if stage != "before-registration" {
					<-finished
				}
				wantFrames := int32(0)
				if stage == "response" {
					wantFrames = 1
				}
				wantUpgrades := int32(1)
				if stage == "before-registration" {
					wantUpgrades = 0
				}
				if err == nil || stage != "response" && !core.IsUpstreamWebsocketReplayRequired(err) || upgrades.Load() != wantUpgrades || frames.Load() != wantFrames || fallback.Load() != 0 {
					t.Fatalf("removed sessionless record: err=%v upgrades=%d want=%d frames=%d want=%d HTTP-fallback=%d", err, upgrades.Load(), wantUpgrades, frames.Load(), wantFrames, fallback.Load())
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintRetainedWebsocketResources(t *testing.T) {
	level := log.GetLevel()
	log.SetLevel(log.WarnLevel)
	t.Cleanup(func() { log.SetLevel(level) })
	for _, mode := range []string{"off", "device", "inject"} {
		t.Run(mode, func(t *testing.T) {
			wantBodyID, wantHeaderID := "client", ""
			if mode != "off" {
				wantBodyID = codexDeviceTestA
			}
			inject := mode == "inject"
			if inject {
				wantHeaderID = codexDeviceTestA
			}
			peer := newCodexSocketHistoryPeer(t, wantBodyID, wantHeaderID)
			configMode := mode
			if inject {
				configMode = "device"
			}
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: configMode, DeviceFingerprintInjectMissing: &inject}})
			exec.store = &codexWebsocketSessionStore{}
			opts, auth := managedInstructionsOptions(t), codexDeviceWSAuth(peer.URL)
			defer exec.CloseExecutionSession(t.Name())
			sess := exec.getOrCreateSession(t.Name())
			ref := weak.Make(sess)
			var first codexWebsocketDeviceSnapshot
			var previous string
			for turn := 1; turn <= 1024; turn++ {
				body := `{"input":[],"client_metadata":{"x-codex-installation-id":"client"}}`
				if turn > 1 {
					body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"previous_response_id":%q}`, previous)
				}
				resp, err := exec.Execute(t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: []byte(body)}, opts)
				if err != nil {
					t.Fatal(err)
				}
				previous = ojson.GetBytes(resp.Payload, "id").String()
				if previous == "" {
					t.Fatal("upstream parent missing")
				}
				if turn != 1 && turn != 256 && turn != 1024 {
					continue
				}
				sess.connMu.Lock()
				device, pending, connected := sess.device, len(sess.pendingDeviceDials), sess.conn != nil
				sess.connMu.Unlock()
				sess.activeMu.Lock()
				history, active := len(sess.terminalResponseIDs), sess.activeCh != nil
				sess.activeMu.Unlock()
				if turn == 1 {
					first = device
				}
				if !connected || pending != 0 || active || device != first || device.policy.Enabled != (mode != "off") || history != turn {
					t.Fatalf("turn %d connected=%t active=%t pending=%d history=%d device_stable=%t", turn, connected, active, pending, history, device == first)
				}
				runtime.GC()
				var mem runtime.MemStats
				runtime.ReadMemStats(&mem)
				t.Logf("turns=%d handshakes=%d frames=%d terminal_ids=%d pending_dials=%d active_reader=%t device_enabled=%t heap_live_bytes=%d goroutines=%d", turn, peer.connections.Load(), peer.frames.Load(), history, pending, active, device.policy.Enabled, mem.HeapAlloc, runtime.NumGoroutine())
			}
			exec.CloseExecutionSession(t.Name())
			<-peer.closed
			if peer.connections.Load() != 1 || peer.frames.Load() != 1024 || peer.wrongParent.Load() != 0 || peer.wrongDevice.Load() != 0 {
				t.Fatalf("wire observed handshakes=%d frames=%d wrong_parent=%d wrong_device=%d", peer.connections.Load(), peer.frames.Load(), peer.wrongParent.Load(), peer.wrongDevice.Load())
			}
			exec.store.mu.Lock()
			retained := len(exec.store.sessions)
			exec.store.mu.Unlock()
			sess.connMu.Lock()
			released := sess.conn == nil && sess.readerConn == nil && sess.connCfg == nil && sess.device == (codexWebsocketDeviceSnapshot{}) && len(sess.pendingDeviceDials) == 0
			sess.connMu.Unlock()
			if retained != 0 || !released {
				t.Fatalf("closed store retains %d sessions, physical state released=%t", retained, released)
			}
			sess = nil
			deadline := time.Now().Add(3 * time.Second)
			for ref.Value() != nil && time.Now().Before(deadline) {
				runtime.GC()
				runtime.Gosched()
			}
			if ref.Value() != nil {
				t.Fatal("closed session is still reachable")
			}
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			t.Logf("closed=true store_sessions=%d session_collected=true heap_live_bytes=%d goroutines=%d", retained, mem.HeapAlloc, runtime.NumGoroutine())
		})
	}
}

func TestCodexDeviceFingerprintEphemeralPartialWrite(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			firstBytes, resume, result := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			var handshakes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				handshakes.Add(1)
				_, reader, err := conn.NextReader()
				if err == nil {
					_, err = io.ReadFull(reader, make([]byte, 8192))
				}
				if err != nil {
					result <- err
					return
				}
				close(firstBytes)
				_, err = io.Copy(io.Discard, reader)
				if err == nil {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"too-late","status":"completed","output":[]}}`))
				}
				result <- err
			}))
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			exec.store = &codexWebsocketSessionStore{}
			manager := cliproxyauth.NewManager(nil, nil, nil)
			manager.RegisterExecutor(exec)
			auth, err := manager.Register(t.Context(), codexDeviceWSAuth(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			testWebsocketWriteChunkHook = func(index, total int) {
				if index == 1 {
					<-resume
				}
			}
			defer func() { testWebsocketWriteChunkHook = nil }()
			opts := managedInstructionsOptions(t)
			delete(opts.Metadata, core.ExecutionSessionMetadataKey)
			payload := fmt.Sprintf(`{"input":[{"role":"user","content":%q}]}`, strings.Repeat("x", 128<<10))
			done := make(chan error, 1)
			go func() { done <- runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, payload, stream) }()
			<-firstBytes
			manager.Remove(t.Context(), auth.ID)
			close(resume)
			turnErr, wireErr := <-done, <-result
			if turnErr == nil || wireErr == nil || handshakes.Load() != 1 {
				t.Fatalf("credential removed after 8192 real bytes: turn_err=%v wire_err=%v handshakes=%d", turnErr, wireErr, handshakes.Load())
			}
		})
	}
}

func TestCodexDeviceFingerprintEphemeralDuplexReload(t *testing.T) {
	for _, action := range []string{"same", "remove", "shutdown", "old-epoch"} {
		t.Run(action, func(t *testing.T) {
			server, frames, connections := newCodexDeviceWSServer(t)
			inject := true
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &inject, ResponseSteering: true}})
			exec.store = &codexWebsocketSessionStore{}
			manager := cliproxyauth.NewManager(nil, nil, nil)
			manager.RegisterExecutor(exec)
			auth, err := manager.Register(t.Context(), codexDeviceWSAuth(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			var previousEpoch uint64
			if action == "old-epoch" {
				previousEpoch = auth.RegistrationEpoch
				manager.Remove(t.Context(), auth.ID)
				auth, err = manager.Register(t.Context(), codexDeviceWSAuth(server.URL))
				if err != nil || previousEpoch >= auth.RegistrationEpoch {
					t.Fatalf("new registration epoch: err=%v", err)
				}
			}
			opts := managedInstructionsOptions(t)
			lifecycle := newTerminalFailureLifecycle()
			opts.ExecutionLifecycle = lifecycle
			delete(opts.Metadata, core.ExecutionSessionMetadataKey)
			ctx, cancel := context.WithCancel(t.Context())
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			stream, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}, opts)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			defer func() {
				cancel()
				for range stream.Chunks {
				}
			}()
			nextParent := func() string {
				for chunk := range stream.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
						return ojson.GetBytes(chunk.Payload, "response.id").String()
					}
				}
				t.Fatal("a healthy duplex closed before its terminal event")
				return ""
			}
			parent := nextParent()
			initial := <-frames
			reloaded := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "off", ResponseSteering: true}})
			reloaded.store = exec.store
			manager.RegisterExecutor(reloaded)
			switch action {
			case "remove":
				manager.Remove(ctx, auth.ID)
			case "shutdown":
				reloaded.CloseExecutionSession(cliproxyauth.CloseAllExecutionSessionsID)
			case "old-epoch":
				// The public manager used to deliver only the ID when a remove
				// callback ran after a replacement had already registered.
				closeCodexTestRegistration(reloaded, auth.ID, previousEpoch)
			}
			input <- core.WebsocketInput{Payload: fmt.Appendf(nil, `{"type":"response.append","previous_response_id":%q,"input":[]}`, parent)}
			if action == "same" || action == "old-epoch" {
				if nextParent() == parent {
					t.Fatal("append reused the parent as its new response ID")
				}
				follow := <-frames
				if follow.connection != initial.connection || ojson.GetBytes(follow.body, "client_metadata.x-codex-installation-id").String() != codexDeviceTestA {
					t.Fatal("a reload changed the active socket's frozen device")
				}
				cancel()
			}
			for chunk := range stream.Chunks {
				if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
					t.Fatal("append after retirement reached the active duplex")
				}
			}
			if len(frames) != 0 || connections.Load() != 1 || lifecycle.ends.Load() != 1 {
				t.Fatalf("duplex cleanup: extra_frames=%d handshakes=%d lifecycle_ends=%d", len(frames), connections.Load(), lifecycle.ends.Load())
			}
		})
	}
}

// Run the same public removal scenario against executors predating the
// registration-aware close contract, using the Manager's legacy fallback.
func closeCodexTestRegistration(exec *CodexWebsocketsExecutor, id string, epoch uint64) {
	if closer, ok := any(exec).(interface{ CloseAuthExecutionSessionsThroughEpoch(string, uint64) }); ok {
		closer.CloseAuthExecutionSessionsThroughEpoch(id, epoch)
	} else {
		exec.CloseAuthExecutionSessions(id)
	}
}

func TestCodexDeviceFingerprintOldRemovalKeepsNewDial(t *testing.T) {
	for _, releaseOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("old_101=%t", releaseOld), func(t *testing.T) {
			oldReady, newReady, oldGo, newGo := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			observed := make(chan string, 2)
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				epoch := r.Header.Get("X-Test-Epoch")
				if epoch == "old" {
					close(oldReady)
					<-oldGo
				} else {
					close(newReady)
					<-newGo
				}
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				if _, _, err = conn.ReadMessage(); err == nil {
					observed <- epoch
				}
			}))
			defer peer.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			auth := codexDeviceWSAuth(peer.URL)
			manager := cliproxyauth.NewManager(nil, nil, nil)
			old, err := manager.Register(t.Context(), auth)
			if err != nil {
				t.Fatal(err)
			}
			manager.Remove(t.Context(), old.ID)
			next, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
			if err != nil || next.RegistrationEpoch <= old.RegistrationEpoch {
				t.Fatal("missing registration transition", err)
			}
			sess := exec.getOrCreateSession(t.Name())
			target := strings.Replace(peer.URL, "http://", "ws://", 1) + "/responses"
			type dialResult struct {
				conn *websocket.Conn
				err  error
			}
			dial := func(auth *cliproxyauth.Auth, epoch string, done chan<- dialResult) {
				headers := http.Header{"X-Test-Epoch": {epoch}}
				policy := exec.deviceResolver.Resolve(exec.cfg, auth, false, peer.URL+"/responses")
				device := newCodexWebsocketDeviceSnapshot(policy, policy.IdentityForHandshake(nil, headers, ""), auth)
				conn, _, _, err := exec.ensureUpstreamConnWithSIWC(t.Context(), auth, sess, auth.ID, target, headers, false, device)
				done <- dialResult{conn, err}
			}
			oldDone, newDone := make(chan dialResult, 1), make(chan dialResult, 1)
			go dial(old, "old", oldDone)
			go dial(next, "new", newDone)
			<-oldReady
			<-newReady
			if releaseOld {
				close(oldGo)
				if ret := <-oldDone; ret.err != nil || ret.conn == nil {
					t.Fatal("old 101", ret.err)
				}
			}
			closeCodexTestRegistration(exec, old.ID, old.RegistrationEpoch)
			if !releaseOld {
				close(oldGo)
				if ret := <-oldDone; !core.IsUpstreamWebsocketReplayRequired(ret.err) || ret.conn != nil {
					t.Fatal("obsolete dial did not stop", ret.err)
				}
			}
			close(newGo)
			fresh := <-newDone
			if fresh.err != nil || fresh.conn == nil {
				t.Fatalf("old removal cancelled newer registration's pending dial: %v", fresh.err)
			}
			if err = writeCodexWebsocketMessage(sess, fresh.conn, []byte(`{"type":"response.create","input":[]}`)); err != nil {
				t.Fatal(err)
			}
			if got := <-observed; got != "new" {
				t.Fatalf("frame used the %s registration", got)
			}
			if exec.getOrCreateSession(t.Name()) != sess {
				t.Fatal("new registration lost the store entry")
			}
		})
	}
}

package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Keep the owner unreachable after Execute returns, then verify the live
// request registry and the bound lifecycle no longer retain the session.
func TestCodexDeviceFingerprintEphemeralOwnerReleased(t *testing.T) {
	for _, end := range []string{"completed", "cancel-before-frame", "write-error"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", end, stream), func(t *testing.T) {
				peer := newCodexSocketHistoryPeer(t, "", "")
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
				exec.store = &codexWebsocketSessionStore{}
				auth, opts := codexDeviceWSAuth(peer.URL), managedInstructionsOptions(t)
				delete(opts.Metadata, core.ExecutionSessionMetadataKey)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var owner weak.Pointer[codexWebsocketSession]
				inspected := false
				testWebsocketWritePayloadHook = func(conn *websocket.Conn) {
					exec.store.mu.Lock()
					if size := len(exec.store.ephemeralDevices); size != 1 {
						t.Errorf("registered requests at the writer: got %d want 1", size)
					}
					for sess := range exec.store.ephemeralDevices {
						owner = weak.Make(sess)
					}
					exec.store.mu.Unlock()
					inspected = true
					switch end {
					case "cancel-before-frame":
						cancel()
					case "write-error":
						_ = conn.Close()
					}
				}
				defer func() { testWebsocketWritePayloadHook = nil }()
				err := runCodexDeviceWSTurn(t, exec, ctx, auth, opts, `{"input":[]}`, stream)
				<-peer.closed
				if !inspected || (err == nil) != (end == "completed") {
					t.Fatalf("ephemeral %s: inspected=%t err=%v", end, inspected, err)
				}
				exec.store.mu.Lock()
				released := len(exec.store.sessions) == 0 && exec.store.ephemeralDevices == nil
				exec.store.mu.Unlock()
				if !released {
					t.Fatal("completed request retained its store entry")
				}
				deadline := time.Now().Add(3 * time.Second)
				for owner.Value() != nil && time.Now().Before(deadline) {
					runtime.GC()
					runtime.Gosched()
				}
				if owner.Value() != nil {
					t.Fatal("ephemeral session is still reachable after its socket closed")
				}
			})
		}
	}
}

// Interrupts arrive on their own context. The physical connection must still
// verify the registration that sent the create, even before delayed removal
// reaches this executor. The SDK also allows a non-comparable checker value.
type testCodexRegistrationCheck func(string, uint64) bool

func (check testCodexRegistrationCheck) WebsocketRegistrationCurrent(id string, epoch uint64) bool {
	return check(id, epoch)
}

func TestCodexDeviceFingerprintInterruptKeepsRegistrationOwner(t *testing.T) {
	var id string
	done := make(chan struct{})
	var controls atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if _, _, err = conn.ReadMessage(); err != nil {
			return
		}
		for _, event := range []string{"response.created", "response.output_text.delta"} {
			if err = conn.WriteMessage(websocket.TextMessage, fmt.Appendf(nil, `{"type":%q,"response":{"id":"current-response"},"delta":"ready"}`, event)); err != nil {
				return
			}
		}
		for {
			if _, _, err = conn.ReadMessage(); err != nil {
				return
			}
			controls.Add(1)
		}
	}))
	defer peer.Close()
	exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", ResponseSteering: true}})
	exec.store = &codexWebsocketSessionStore{}
	manager := cliproxyauth.NewManager(nil, nil, nil)
	// A delayed cleanup is modeled by withholding the executor from the close
	// callback. Registration state still changes through real Manager methods.
	auth, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
	if err != nil {
		t.Fatal(err)
	}
	opts := managedInstructionsOptions(t)
	opts.WebsocketRegistration = testCodexRegistrationCheck(manager.WebsocketRegistrationCurrent)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	execCtx := core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), make(chan core.WebsocketInput))
	stream, err := exec.ExecuteStream(execCtx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range stream.Chunks {
		}
		exec.CloseExecutionSession(t.Name())
	}()
	for chunk := range stream.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		if ojson.GetBytes(chunk.Payload, "type").String() == "response.created" {
			id = ojson.GetBytes(chunk.Payload, "response.id").String()
			break
		}
	}
	if id == "" {
		t.Fatal("missing upstream response.created")
	}
	manager.Remove(t.Context(), auth.ID)
	replacement, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
	if err != nil || auth.RegistrationEpoch >= replacement.RegistrationEpoch {
		t.Fatal("registration was not replaced", err)
	}
	err = exec.InterruptExecutionSession(t.Context(), t.Name(), fmt.Appendf(nil, `{"type":"response.interrupt","response_id":%q}`, id))
	cancel()
	for range stream.Chunks {
	}
	<-done
	if !core.IsUpstreamWebsocketReplayRequired(err) || controls.Load() != 0 {
		t.Fatalf("old socket accepted an independent interrupt context: err=%v controls=%d", err, controls.Load())
	}
}

func TestCodexDeviceFingerprintUnmanagedReuseKeepsPhysicalOwner(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			peer := newCodexSocketHistoryPeer(t, "", "")
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			manager := cliproxyauth.NewManager(nil, nil, nil)
			registered, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
			if err != nil {
				t.Fatal(err)
			}
			opts := managedInstructionsOptions(t)
			opts.WebsocketRegistration = testCodexRegistrationCheck(manager.WebsocketRegistrationCurrent)
			full := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}
			start, err := exec.Execute(t.Context(), registered, full, opts)
			if err != nil {
				t.Fatal(err)
			}
			parent := ojson.GetBytes(start.Payload, "id").String()
			if parent == "" {
				t.Fatal("missing real parent")
			}
			opts.WebsocketRegistration = nil
			manager.Remove(t.Context(), registered.ID)
			replacement, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
			if err != nil || replacement.RegistrationEpoch <= registered.RegistrationEpoch {
				t.Fatal("missing replacement registration", err)
			}
			continuation := fmt.Sprintf(`{"input":[],"previous_response_id":%q}`, parent)
			err = runCodexDeviceWSTurn(t, exec, t.Context(), registered, opts, continuation, stream)
			if !core.IsUpstreamWebsocketReplayRequired(err) || peer.frames.Load() != 1 || peer.connections.Load() != 1 {
				t.Fatalf("unmanaged reuse of a socket whose owner retired: err=%v frames=%d handshakes=%d", err, peer.frames.Load(), peer.connections.Load())
			}
			if err = runCodexDeviceWSTurn(t, exec, t.Context(), replacement, opts, string(full.Payload), stream); err != nil || peer.frames.Load() != 2 || peer.connections.Load() != 2 {
				t.Fatalf("new SDK registration could not use its own socket: err=%v frames=%d handshakes=%d", err, peer.frames.Load(), peer.connections.Load())
			}
		})
	}
}

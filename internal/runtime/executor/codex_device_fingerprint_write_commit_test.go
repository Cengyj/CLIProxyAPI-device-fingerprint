package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexDeviceFingerprintUnsentCreateDoesNotBind(t *testing.T) {
	for _, warm := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("warm=%t/stream=%t", warm, stream), func(t *testing.T) {
				handshakeReady := make(chan struct{}, 2)
				server, frames, connections := newCodexDeviceWSServer(t, handshakeReady)
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{}
				defer exec.CloseExecutionSession(t.Name())
				opts, auth := managedInstructionsOptions(t), codexDeviceWSAuth(server.URL)
				body := `{"input":[]}`
				// The handshake already permits both administrator-selected values.
				// Omit the first body's installation so the next write can bind it.
				auth.Attributes["header:X-Codex-Turn-Metadata"] = `{"installation_id":"` + codexDeviceTestB + `"}`
				if warm {
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata"}}}
					if err := runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, body, stream); err != nil {
						t.Fatal(err)
					}
					frame := <-frames
					if ojson.GetBytes(frame.body, "client_metadata").Exists() {
						t.Fatal("warm frame already bound a body installation")
					}
					cfg.Payload.Filter = nil
					body = `{"input":[],"previous_response_id":"r0"}`
				}
				// Keep the public/credential identity fixed. Only the final body
				// rule changes B to A between the cancelled and real second turn.
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata.x-codex-installation-id": codexDeviceTestB}}}
				ctx, cancel := context.WithCancel(t.Context())
				canceled := opts
				canceled.ExecutionLifecycle = &cancelOnCodexDeviceBind{cancel: cancel}
				err := runCodexDeviceWSTurn(t, exec, ctx, auth, canceled, body, stream)
				cancel()
				// The client's 101 read can beat the peer's post-Upgrade counter.
				// Wait for the peer observation before asserting the exact count.
				select {
				case <-handshakeReady:
				case <-time.After(3 * time.Second):
					t.Fatal("peer did not observe handshake")
				}
				if !errors.Is(err, context.Canceled) || len(frames) != 0 || connections.Load() != 1 {
					t.Fatalf("intermediate create: err=%v queued_frames=%d handshakes=%d", err, len(frames), connections.Load())
				}
				cfg.Payload.Override[0].Params["client_metadata.x-codex-installation-id"] = codexDeviceTestA
				err = runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, body, stream)
				if err != nil {
					t.Fatalf("original parent rejected after an unsent device value: %v", err)
				}
				got := <-frames
				if got.connection != 1 || connections.Load() != 1 || ojson.GetBytes(got.body, "client_metadata.x-codex-installation-id").String() != codexDeviceTestA {
					t.Fatalf("real continuation did not carry its final identity on the original socket")
				}
			})
		}
	}
}

// A writable socket stays open. Withdraw at the actual serialized writer,
// after all preparation, then read a wire barrier or a close on the same peer.
func TestCodexDeviceFingerprintWithdrawnControlAtWriter(t *testing.T) {
	for _, kind := range []string{"append", "steer", "interrupt", "interrupt-terminal"} {
		t.Run(kind, func(t *testing.T) {
			var frames atomic.Int32
			finishParent := make(chan struct{})
			peerDone := make(chan struct{})
			barrier := make(chan struct{})
			releasePeer := make(chan struct{})
			defer close(releasePeer)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(peerDone)
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				if kind == "interrupt-terminal" {
					<-finishParent
					if err = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"r-first","status":"completed","output":[]}}`)); err != nil {
						return
					}
				}
				for {
					_, body, err := conn.ReadMessage()
					if err != nil {
						return
					}
					if string(body) == "barrier" {
						close(barrier)
						<-releasePeer
						return
					}
					if frames.Add(1) == 1 && !strings.HasPrefix(kind, "interrupt") {
						for _, event := range []string{"response.created", "response.completed"} {
							message := fmt.Sprintf(`{"type":"%s","response":{"id":"r-first","status":"completed","output":[]}}`, event)
							if err = conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
								return
							}
						}
					}
				}
			}))
			defer server.Close()
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", ResponseSteering: true}}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if strings.HasPrefix(kind, "interrupt") {
				conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
				if err != nil {
					t.Fatal(err)
				}
				sess := exec.getOrCreateSession(t.Name())
				policy := helps.CodexDevicePolicy{Enabled: true, ID: codexDeviceTestA}
				sess.conn, sess.connCloser = conn, newWebsocketConnectionCloser(conn)
				sess.device = codexWebsocketDeviceSnapshot{policy: policy, identity: policy.Identity(nil, nil)}
				sess.configureConn(conn)
				ch := sess.activate(conn)
				defer sess.clearActive(conn, ch)
				go exec.readUpstreamLoop(sess, conn)
				testWebsocketWritePayloadHook = func(*websocket.Conn) {
					if kind == "interrupt" {
						cancel()
						return
					}
					close(finishParent)
					event := <-ch
					if event.err() != nil || ojson.GetBytes(event.payload, "type").String() != "response.completed" {
						t.Errorf("terminal event: %v", event.err())
					}
				}
				err = exec.InterruptExecutionSession(ctx, t.Name(), []byte(`{"type":"response.interrupt","response_id":"r-first","client_metadata":{"x-codex-installation-id":"incoming"}}`))
				testWebsocketWritePayloadHook = nil
				if wireErr := conn.WriteMessage(websocket.TextMessage, []byte("barrier")); wireErr != nil {
					t.Fatal(wireErr)
				}
				<-barrier
				device, live := sess.deviceForConn(conn)
				_, bound := device.identity.EffectiveID()
				wantResult := kind == "interrupt" && errors.Is(err, context.Canceled) || kind == "interrupt-terminal" && err == nil
				if !wantResult || frames.Load() != 0 || !live || bound {
					t.Fatalf("withdrawn interrupt: frames=%d err=%v socket_live=%t bound_unsent_id=%t", frames.Load(), err, live, bound)
				}
				return
			}
			// The controller disables this record precisely when the writer
			// obtains its lock. The connection and outer stream are still live.
			var enabled atomic.Bool
			enabled.Store(true)
			ctx = core.WithWebsocketAuthCheck(ctx, func(string) bool { return enabled.Load() })
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			result, err := exec.ExecuteStream(ctx, codexDeviceWSAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}, managedInstructionsOptions(t))
			if err != nil {
				t.Fatal(err)
			}
			for event := range result.Chunks {
				if event.Err != nil {
					t.Fatal(event.Err)
				}
				if ojson.GetBytes(event.Payload, "type").String() == "response.completed" {
					break
				}
			}
			reached := make(chan struct{})
			testWebsocketWritePayloadHook = func(*websocket.Conn) { enabled.Store(false); close(reached) }
			input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":"response.%s","previous_response_id":"r-first","input":[],"event_id":"e-follow"}`, kind))}
			<-reached
			// Queue another input to make a faulty writer exit after its
			// first unauthorized frame; it cannot pass the outer check.
			input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","input":[]}`)}
			var streamErr error
			for event := range result.Chunks {
				if event.Err != nil {
					streamErr = event.Err
				}
			}
			testWebsocketWritePayloadHook = nil
			<-peerDone
			if frames.Load() != 1 || streamErr == nil || !strings.Contains(streamErr.Error(), "no longer enabled") {
				t.Fatalf("withdrawn %s: observed %d frame(s), want only initial create, err=%v", kind, frames.Load(), streamErr)
			}
		})
	}
}

// A live manager check can outlast the dispatcher's request. The result must
// not commit a body identity or a create after that request has been cancelled.
func TestCodexDeviceFingerprintCancelledDuringWriteAuthCheck(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			server, frames, connections := newCodexDeviceWSServer(t)
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			opts, auth := managedInstructionsOptions(t), codexDeviceWSAuth(server.URL)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			called := false
			ctx = core.WithWebsocketAuthCheck(ctx, func(string) bool { called = true; cancel(); return true })
			err := runCodexDeviceWSTurn(t, exec, ctx, auth, opts, `{"input":[],"client_metadata":{"x-codex-installation-id":"cancelled"}}`, stream)
			// A subsequent healthy request is the peer-observed barrier. It
			// also confirms the cold handshake remains usable after cancellation.
			if retryErr := runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, `{"input":[]}`, stream); retryErr != nil {
				t.Fatal(retryErr)
			}
			var got int
			for len(frames) > 0 {
				<-frames
				got++
			}
			if !called || !errors.Is(err, context.Canceled) || got != 1 || connections.Load() != 1 {
				t.Fatalf("cancel from live auth check: called=%t err=%v wire_frames=%d handshakes=%d", called, err, got, connections.Load())
			}
		})
	}
}

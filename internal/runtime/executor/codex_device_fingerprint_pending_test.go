package executor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Hold the upgrade response until the dispatcher has withdrawn the request.
// The late peer must never observe a business frame or acquire the old session.
func TestCodexDeviceFingerprintWithdrawnHandshake(t *testing.T) {
	for _, action := range []string{"session", "record", "context", "sessionless-context", "record-426"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", action, stream), func(t *testing.T) {
				arrived := make(chan struct{})
				release := make(chan struct{})
				var releaseOnce sync.Once
				proceed := func() { releaseOnce.Do(func() { close(release) }) }
				var sent atomic.Int32
				peerDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !websocket.IsWebSocketUpgrade(r) {
						sent.Add(1)
						http.Error(w, "unexpected fallback", http.StatusBadRequest)
						return
					}
					defer close(peerDone)
					close(arrived)
					<-release
					if action == "record-426" {
						http.Error(w, "upgrade refused", http.StatusUpgradeRequired)
						return
					}
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer conn.Close()
					if _, _, err = conn.ReadMessage(); err == nil {
						sent.Add(1)
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"pending","status":"completed","output":[]}}`))
					}
				}))
				defer server.Close()
				defer proceed()
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				old := exec.getOrCreateSession(t.Name())
				auth := codexDeviceWSAuth(server.URL)
				opts := managedInstructionsOptions(t)
				if action == "sessionless-context" {
					delete(opts.Metadata, core.ExecutionSessionMetadataKey)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				errCh := make(chan error, 1)
				go func() {
					errCh <- runCodexDeviceWSTurn(t, exec, ctx, auth, opts, `{"input":[]}`, stream)
				}()
				<-arrived
				switch action {
				case "session":
					exec.CloseExecutionSession(t.Name())
				case "record", "record-426":
					exec.CloseAuthExecutionSessions(auth.ID)
				case "context", "sessionless-context":
					cancel()
				}
				proceed()
				err := <-errCh
				<-peerDone
				old.connMu.Lock()
				retained := old.conn != nil
				old.connMu.Unlock()
				wantErr := core.IsUpstreamWebsocketReplayRequired(err)
				if action == "context" || action == "sessionless-context" {
					wantErr = errors.Is(err, context.Canceled)
				}
				if retained || sent.Load() != 0 || !wantErr {
					t.Fatalf("withdrawn %s handshake: sent=%d retained=%t err=%v", action, sent.Load(), retained, err)
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintCloseOnlyExactRecord(t *testing.T) {
	server, frames, connections := newCodexDeviceWSServer(t)
	exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	neighbor := codexDeviceWSAuth(server.URL)
	neighbor.ID = "record.json "
	other := neighbor.Clone()
	other.ID = "record.json"
	opts := managedInstructionsOptions(t)
	defer exec.CloseExecutionSession(t.Name())
	if err := runCodexDeviceWSTurn(t, exec, t.Context(), neighbor, opts, `{"input":[]}`, false); err != nil {
		t.Fatal(err)
	}
	original := <-frames
	otherOpts := managedInstructionsOptions(t)
	otherOpts.Metadata[core.ExecutionSessionMetadataKey] = t.Name() + "-remove"
	defer exec.CloseExecutionSession(t.Name() + "-remove")
	if err := runCodexDeviceWSTurn(t, exec, t.Context(), other, otherOpts, `{"input":[]}`, false); err != nil {
		t.Fatal(err)
	}
	<-frames
	exec.CloseAuthExecutionSessions(other.ID)
	err := runCodexDeviceWSTurn(t, exec, t.Context(), neighbor, opts, `{"input":[],"previous_response_id":"r0"}`, false)
	if err != nil {
		t.Fatalf("removing a separate record closed the original connection: %v", err)
	}
	if kept := <-frames; kept.connection != original.connection || connections.Load() != 2 {
		t.Fatal("continuation did not retain the neighboring record's physical connection")
	}
}

// The peer accepts the physical connection but never completes its exchange.
// The credential close must release each blocking I/O stage without a reply.
func TestCodexDeviceFingerprintWithdrawalAbortsHandshakeIO(t *testing.T) {
	for _, transport := range []string{"direct", "http", "socks5"} {
		t.Run(transport, func(t *testing.T) {
			peer, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			addr := peer.Addr().String()
			auth := codexDeviceWSAuth("http://" + addr)
			auth.ProxyURL = "direct"
			if transport != "direct" {
				auth.ProxyURL = transport + "://" + addr
				auth.Attributes["base_url"] = "http://127.0.0.1:1"
			}
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			opts := managedInstructionsOptions(t)
			done := make(chan error, 1)
			go func() { done <- runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, `{"input":[]}`, false) }()
			conn, err := peer.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			// A deadline is a test watchdog. Read the actual protocol preamble
			// before withdrawing the credential so there is no timing guess.
			if err = conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(conn)
			if transport == "socks5" {
				var hello [3]byte
				if _, err = io.ReadFull(reader, hello[:]); err != nil || hello != [3]byte{5, 1, 0} {
					t.Fatalf("SOCKS greeting %v: %v", hello, err)
				}
			} else {
				req, err := http.ReadRequest(reader)
				if err != nil {
					t.Fatal(err)
				}
				_ = req.Body.Close()
				if transport == "http" && req.Method != http.MethodConnect || transport == "direct" && !websocket.IsWebSocketUpgrade(req) {
					t.Fatalf("unexpected handshake %s", req.Method)
				}
			}
			exec.CloseAuthExecutionSessions(auth.ID)
			if _, err = reader.ReadByte(); !errors.Is(err, io.EOF) {
				_ = conn.Close()
				<-done
				t.Fatalf("socket still blocked after withdrawal: %v", err)
			}
			if err = <-done; !core.IsUpstreamWebsocketReplayRequired(err) {
				t.Fatalf("withdrawn dial returned %v", err)
			}
		})
	}
}

type cancelOnCodexDeviceBind struct{ cancel context.CancelFunc }

func (l *cancelOnCodexDeviceBind) Bind(func() error) error { l.cancel(); return nil }
func (*cancelOnCodexDeviceBind) End(string)                {}

// Bind runs after acquiring the actual physical socket and before sending a
// create. A cancelled caller cannot issue a frame on a cold or reused socket.
func TestCodexDeviceFingerprintCancelledBeforeCreate(t *testing.T) {
	for _, warm := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("warm=%t/stream=%t", warm, stream), func(t *testing.T) {
				var frames atomic.Int32
				peerDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(peerDone)
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					for {
						if _, _, err = conn.ReadMessage(); err != nil {
							return
						}
						frames.Add(1)
						if err = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"bind","status":"completed","output":[]}}`)); err != nil {
							return
						}
					}
				}))
				defer server.Close()
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
				exec.store = &codexWebsocketSessionStore{}
				defer exec.CloseExecutionSession(t.Name())
				opts, auth := managedInstructionsOptions(t), codexDeviceWSAuth(server.URL)
				var want int32
				if warm {
					firstCtx, cancelFirst := context.WithCancel(t.Context())
					err := runCodexDeviceWSTurn(t, exec, firstCtx, auth, opts, `{"input":[]}`, false)
					cancelFirst()
					if err != nil {
						t.Fatal(err)
					}
					want++
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				opts.ExecutionLifecycle = &cancelOnCodexDeviceBind{cancel: cancel}
				err := runCodexDeviceWSTurn(t, exec, ctx, auth, opts, `{"input":[]}`, stream)
				exec.CloseExecutionSession(t.Name())
				<-peerDone
				if !errors.Is(err, context.Canceled) || frames.Load() != want {
					t.Fatalf("cancelled before create: business frames=%d, want %d, err=%v", frames.Load(), want, err)
				}
			})
		}
	}
}

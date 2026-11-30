package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func newCodexManagersWithSameRegistration(t *testing.T, url string, cfg *config.Config) (*coreauth.Manager, *coreauth.Manager, string) {
	t.Helper()
	issuerA, issuerB := coreauth.NewManager(nil, nil, nil), coreauth.NewManager(nil, nil, nil)
	record := codexDeviceWSAuth(url)
	record.ID = t.Name() + ".json"
	record.Attributes["websockets"] = "true"
	var firstEpoch uint64
	for _, m := range []*coreauth.Manager{issuerA, issuerB} {
		m.RegisterExecutor(NewCodexAutoExecutor(cfg))
		auth, err := m.Register(t.Context(), record.Clone())
		if err != nil || auth.RegistrationEpoch == 0 || firstEpoch != 0 && auth.RegistrationEpoch != firstEpoch {
			t.Fatal("could not create colliding local registration epochs", err)
		}
		firstEpoch = auth.RegistrationEpoch
	}
	models := registry.GetGlobalRegistry()
	models.RegisterClient(record.ID, "codex", []*registry.ModelInfo{{ID: "gpt-5.4", Type: "codex"}})
	t.Cleanup(func() { models.UnregisterClient(record.ID) })
	t.Cleanup(func() { issuerA.CloseExecutionSession(t.Name()) })
	return issuerA, issuerB, record.ID
}

// Separate SDK services can share the default Codex socket store and use the
// same file name, credentials and local epoch. Only the issuing Manager differs.
func TestCodexDeviceFingerprintIndependentManagerSockets(t *testing.T) {
	for _, scenario := range []string{"continuation", "full", "duplex", "first-frame", "remove-other", "same-manager-reload"} {
		t.Run(scenario, func(t *testing.T) {
			peer := newCodexSocketHistoryPeer(t, "", "")
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", ResponseSteering: true}}
			issuerA, issuerB, authID := newCodexManagersWithSameRegistration(t, peer.URL, cfg)
			ctx := core.WithDownstreamWebsocket(t.Context())
			opts := managedInstructionsOptions(t)
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":[]}`)}
			warm := issuerA
			if scenario == "remove-other" {
				warm = issuerB
			}
			if scenario == "first-frame" {
				// Only A's 101 is installed. Its aborted first frame leaves a
				// reusable empty socket, scoped to the issuer that created it.
				ctxA, cancel := context.WithCancel(ctx)
				cancelled := opts
				cancelled.ExecutionLifecycle = &cancelOnCodexDeviceBind{cancel: cancel}
				_, err := issuerA.Execute(ctxA, []string{"codex"}, req, cancelled)
				cancel()
				if err == nil || peer.frames.Load() != 0 || peer.connections.Load() != 1 {
					t.Fatalf("cancel before first frame: err=%v frames=%d handshakes=%d", err, peer.frames.Load(), peer.connections.Load())
				}
			} else {
				resp, err := warm.Execute(ctx, []string{"codex"}, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				parent := ojson.GetBytes(resp.Payload, "id").String()
				if parent == "" {
					t.Fatal("missing wire parent")
				}
				if scenario == "continuation" || scenario == "remove-other" || scenario == "same-manager-reload" {
					req.Payload = fmt.Appendf(nil, `{"model":"gpt-5.4","input":[],"previous_response_id":%q}`, parent)
				}
			}
			if scenario == "remove-other" {
				issuerA.Remove(ctx, authID)
			}
			var resp core.Response
			var err error
			if scenario == "duplex" {
				dCtx, cancel := context.WithCancel(core.WithWebsocketInput(ctx, make(chan core.WebsocketInput)))
				defer cancel()
				res, err := issuerB.ExecuteStream(dCtx, []string{"codex"}, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for chunk := range res.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
						cancel()
						break
					}
				}
				for range res.Chunks {
				}
			} else if scenario == "same-manager-reload" {
				reloaded := *cfg
				issuerA.RegisterExecutor(NewCodexAutoExecutor(&reloaded))
				resp, err = issuerA.Execute(ctx, []string{"codex"}, req, opts)
			} else {
				resp, err = issuerB.Execute(ctx, []string{"codex"}, req, opts)
			}
			switch scenario {
			case "continuation":
				if !core.IsUpstreamWebsocketReplayRequired(err) || peer.frames.Load() != 1 || peer.connections.Load() != 1 {
					t.Fatalf("other manager used the original parent: err=%v frames=%d handshakes=%d", err, peer.frames.Load(), peer.connections.Load())
				}
				// A denied outsider must leave A's proven parent usable.
				if _, err = issuerA.Execute(ctx, []string{"codex"}, req, opts); err != nil || peer.frames.Load() != 2 || peer.connections.Load() != 1 {
					t.Fatalf("original manager lost its own parent: err=%v frames=%d handshakes=%d", err, peer.frames.Load(), peer.connections.Load())
				}
			case "remove-other":
				if err != nil || peer.frames.Load() != 2 || peer.connections.Load() != 1 {
					t.Fatalf("removing A closed independent manager B's socket: err=%v frames=%d handshakes=%d", err, peer.frames.Load(), peer.connections.Load())
				}
			case "same-manager-reload":
				if err != nil || peer.connections.Load() != 1 || ojson.GetBytes(resp.Payload, "id").String() != "wire-1-2" {
					t.Fatalf("same issuer after executor reload: err=%v handshakes=%d response=%s", err, peer.connections.Load(), ojson.GetBytes(resp.Payload, "id").String())
				}
			default:
				wantFrames := int32(2)
				if scenario == "first-frame" {
					wantFrames = 1
				}
				if err != nil || peer.connections.Load() != 2 || peer.frames.Load() != wantFrames {
					t.Fatalf("new manager reused another issuer's 101: err=%v frames=%d handshakes=%d response=%s", err, peer.frames.Load(), peer.connections.Load(), ojson.GetBytes(resp.Payload, "id").String())
				}
			}
		})
	}
}

// A named pending dial and an anonymous in-flight request must both survive a
// removal from a different Manager while the peer holds back the upgrade.
func TestCodexDeviceFingerprintIndependentManagerPending(t *testing.T) {
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("named=%t", named), func(t *testing.T) {
			peer := newCodexSocketHistoryPeer(t, "", "")
			arrived, release := make(chan struct{}), make(chan struct{})
			proceed := sync.OnceFunc(func() { close(release) })
			var attempts atomic.Int32
			gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) == 1 {
					close(arrived)
				}
				<-release
				peer.Config.Handler.ServeHTTP(w, r)
			}))
			defer gate.Close()
			defer proceed()
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
			a, b, authID := newCodexManagersWithSameRegistration(t, gate.URL, cfg)
			ctx := core.WithDownstreamWebsocket(t.Context())
			opts := managedInstructionsOptions(t)
			if !named {
				delete(opts.Metadata, core.ExecutionSessionMetadataKey)
			}
			done := make(chan error, 1)
			go func() {
				req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":[]}`)}
				_, err := b.Execute(ctx, []string{"codex"}, req, opts)
				done <- err
			}()
			select {
			case <-arrived:
			case err := <-done:
				t.Fatalf("request failed before reaching the upgrade: %v", err)
			}
			a.Remove(ctx, authID)
			proceed()
			if err := <-done; err != nil || attempts.Load() != 1 || peer.frames.Load() != 1 {
				t.Fatalf("removing another manager interrupted B's pending upgrade: err=%v attempts=%d frames=%d", err, attempts.Load(), peer.frames.Load())
			}
		})
	}
}

// SDK clients may supply distinct, non-comparable live predicates. Whichever
// request runs, both the socket's original owner and the new selection must
// still authorize it when the frame actually starts.
func TestCodexDeviceFingerprintPhysicalAndRequestedChecks(t *testing.T) {
	for _, frame := range []string{"create", "append", "steer", "local-summary"} {
		for _, withdraw := range []string{"physical", "request"} {
			t.Run(frame+"/"+withdraw, func(t *testing.T) {
				peer, frames, handshakes := newCodexDeviceWSServer(t)
				url := peer.URL
				var summaries atomic.Int32
				if frame == "local-summary" {
					mixed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if websocket.IsWebSocketUpgrade(r) {
							peer.Config.Handler.ServeHTTP(w, r)
							return
						}
						summaries.Add(1)
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"summary\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"SUMMARY\"}]}]}}\n\n")
					}))
					defer mixed.Close()
					url = mixed.URL
				}
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", ResponseSteering: true}}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{}
				defer exec.CloseExecutionSession(t.Name())
				manager := coreauth.NewManager(nil, nil, nil)
				record, err := manager.Register(t.Context(), codexDeviceWSAuth(url))
				if err != nil {
					t.Fatal(err)
				}
				var physical, requested atomic.Bool
				physical.Store(true)
				requested.Store(true)
				opts := managedInstructionsOptions(t)
				opts.WebsocketRegistration = testCodexRegistrationCheck(func(string, uint64) bool { return physical.Load() })
				req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}
				if frame == "local-summary" {
					req.Metadata = map[string]any{"cliproxy.resolved_codex_oauth_model_info": &registry.ModelInfo{ID: req.Model, IsCompat: true}}
				}
				resp, err := exec.Execute(t.Context(), record, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				parent := ojson.GetBytes(resp.Payload, "id").String()
				if parent == "" {
					t.Fatal("missing upstream parent")
				}
				<-frames
				opts.WebsocketRegistration = testCodexRegistrationCheck(func(string, uint64) bool { return requested.Load() })
				revoke := func() {
					if withdraw == "physical" {
						physical.Store(false)
					} else {
						requested.Store(false)
					}
				}
				if frame == "create" {
					revoke()
					req.Payload = fmt.Appendf(nil, `{"input":[],"previous_response_id":%q}`, parent)
					_, err = exec.Execute(t.Context(), record, req, opts)
					if !core.IsUpstreamWebsocketReplayRequired(err) || len(frames) != 0 || handshakes.Load() != 1 {
						t.Fatalf("create after %s withdrawal: err=%v extra_frames=%d handshakes=%d", withdraw, err, len(frames), handshakes.Load())
					}
					return
				}
				input := make(chan core.WebsocketInput, 1)
				ctx, cancel := context.WithCancel(core.WithWebsocketInput(core.WithDownstreamWebsocket(t.Context()), input))
				result, err := exec.ExecuteStream(ctx, record, req, opts)
				if err != nil {
					cancel()
					t.Fatal(err)
				}
				defer func() {
					cancel()
					for range result.Chunks {
					}
				}()
				var boundParent string
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
						boundParent = ojson.GetBytes(chunk.Payload, "response.id").String()
						break
					}
				}
				if boundParent == "" {
					t.Fatal("duplex did not establish a real parent")
				}
				<-frames
				revoke()
				payload := fmt.Appendf(nil, `{"type":"response.%s","previous_response_id":%q,"input":[{"role":"user","content":"followup"}]}`, frame, boundParent)
				if frame == "local-summary" {
					payload = []byte(`{"type":"response.create","input":[{"role":"user","content":"history"},{"type":"compaction_trigger"}]}`)
				}
				input <- core.WebsocketInput{Payload: payload}
				var rejected bool
				for chunk := range result.Chunks {
					if summaries.Load() != 0 {
						t.Fatalf("local summary after %s withdrawal reached the upstream: HTTP requests=%d", withdraw, summaries.Load())
					}
					if core.IsUpstreamWebsocketReplayRequired(chunk.Err) {
						rejected = true
						break
					}
					switch ojson.GetBytes(chunk.Payload, "type").String() {
					case "response.steer.accepted", "response.created", "response.completed":
						t.Fatalf("%s after %s withdrawal reached the upstream: extra_frames=%d handshakes=%d", frame, withdraw, len(frames), handshakes.Load())
					}
				}
				if !rejected || len(frames) != 0 || handshakes.Load() != 1 {
					t.Fatalf("%s after %s withdrawal: replay=%t extra_frames=%d handshakes=%d", frame, withdraw, rejected, len(frames), handshakes.Load())
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintInterruptChecksActiveRegistration(t *testing.T) {
	for _, withdraw := range []string{"physical", "request"} {
		t.Run(withdraw, func(t *testing.T) {
			var creates, controls atomic.Int32
			drained := make(chan struct{})
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(drained)
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				for {
					_, frame, err := conn.ReadMessage()
					if err != nil {
						return
					}
					if ojson.GetBytes(frame, "type").String() == "response.interrupt" {
						controls.Add(1)
						continue
					}
					kind := "response.created"
					i := creates.Add(1)
					if i == 1 {
						kind = "response.completed"
					}
					if err = conn.WriteMessage(websocket.TextMessage, fmt.Appendf(nil, `{"type":%q,"response":{"id":"wire-%d","output":[]}}`, kind, i)); err != nil {
						return
					}
				}
			}))
			defer peer.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", ResponseSteering: true}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			manager := coreauth.NewManager(nil, nil, nil)
			auth, err := manager.Register(t.Context(), codexDeviceWSAuth(peer.URL))
			if err != nil {
				t.Fatal(err)
			}
			opts := managedInstructionsOptions(t)
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}
			var physical, requested atomic.Bool
			physical.Store(true)
			requested.Store(true)
			opts.WebsocketRegistration = testCodexRegistrationCheck(func(string, uint64) bool { return physical.Load() })
			if _, err = exec.Execute(t.Context(), auth, req, opts); err != nil {
				t.Fatal(err)
			}
			opts.WebsocketRegistration = testCodexRegistrationCheck(func(string, uint64) bool { return requested.Load() })
			ctx, cancel := context.WithCancel(core.WithWebsocketInput(core.WithDownstreamWebsocket(t.Context()), make(chan core.WebsocketInput)))
			defer cancel()
			stream, err := exec.ExecuteStream(ctx, auth, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			var active string
			for chunk := range stream.Chunks {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
				if ojson.GetBytes(chunk.Payload, "type").String() == "response.created" {
					active = ojson.GetBytes(chunk.Payload, "response.id").String()
					break
				}
			}
			if active == "" {
				t.Fatal("no active wire response")
			}
			if withdraw == "physical" {
				physical.Store(false)
			} else {
				requested.Store(false)
			}
			err = exec.InterruptExecutionSession(t.Context(), t.Name(), fmt.Appendf(nil, `{"type":"response.interrupt","response_id":%q}`, active))
			cancel()
			for range stream.Chunks {
			}
			exec.CloseExecutionSession(t.Name())
			<-drained
			if !core.IsUpstreamWebsocketReplayRequired(err) || controls.Load() != 0 || creates.Load() != 2 {
				t.Fatalf("independent interrupt after %s withdrawal: err=%v create_frames=%d interrupt_frames=%d", withdraw, err, creates.Load(), controls.Load())
			}
		})
	}
}

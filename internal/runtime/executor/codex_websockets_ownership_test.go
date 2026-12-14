package executor

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func requireCodexContextReset(t *testing.T, err error) {
	t.Helper()
	var turn *coreexecutor.UpstreamWebsocketTurnError
	if !errors.As(err, &turn) || !turn.FullContextRequired || !turn.NotSent || turn.StatusCode() != 409 ||
		ojson.Get(err.Error(), "error.code").String() != "previous_response_not_found" {
		t.Fatalf("expected unsent 409 with a full context request, got %v", err)
	}
}

// The server can hold the handshake or a steer acknowledgment. All publication
// barriers are channel operations. No connection deadline is needed.
func TestCodexOAuthWriteBoundaries(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, stage := range []string{"dial", "queue", "intercept", "in-flight", "revoked", "cancel", "fallback", "fallback-stream", "write", "write-stream", "write-create", "write-steer", "reselected"} {
			t.Run(mode+"/"+stage, func(t *testing.T) {
				cfg := identityConfig()
				cfg.Codex.ResponseSteering = true
				reached, release := make(chan struct{}), make(chan struct{})
				received := make(chan string, 8)
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				fallback := stage == "fallback" || stage == "fallback-stream"
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !websocket.IsWebSocketUpgrade(r) {
						received <- "http"
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if stage == "dial" || stage == "cancel" || fallback {
						close(reached)
						<-release
						if fallback {
							w.WriteHeader(http.StatusUpgradeRequired)
							return
						}
					}
					c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer func() { _ = c.Close() }()
					for n := 0; ; n++ {
						_, body, errRead := c.ReadMessage()
						if errRead != nil {
							return
						}
						kind := ojson.GetBytes(body, "type").String()
						received <- kind
						if kind == "response.steer" && stage == "queue" {
							close(reached)
							<-release
							if c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.failed","steer":{"id":"s","previous_response_id":"resp_1"}}`)) != nil {
								return
							}
							continue
						}
						if c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_1"}}`)) != nil {
							return
						}
						if n == 0 && stage == "in-flight" {
							close(reached)
							<-release
						}
						if c.WriteMessage(websocket.TextMessage, []byte(identityDone)) != nil {
							return
						}
					}
				}))
				defer server.Close()
				defer unblock()
				a, req, opts := codexIdentityFixture(server.URL)
				a.Metadata["codex_convergence_mode"] = mode
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name(), coreexecutor.CallerScopeMetadataKey: "test"}
				e := NewCodexWebsocketsExecutor(cfg)
				e.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
				defer e.CloseExecutionSession(t.Name())
				manager := coreauth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				var live atomic.Pointer[coreauth.Auth]
				live.Store(a)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx = manager.WithCodexWebsocketLookup(ctx, func(id string) (*coreauth.Auth, bool) { return live.Load(), true })
				publish := func() {
					changed := a.Clone()
					if stage == "revoked" {
						changed.RejectedAccessToken = a.Metadata["access_token"].(string)
					} else {
						changed.Metadata["chatgpt_user_id"] = "other"
					}
					live.Store(changed)
					if current, _, ok := coreauth.CodexWebsocketLookup(ctx, a.ID); !ok || current != changed {
						t.Fatal("replacement not published")
					}
				}
				beforeWrite := stage == "write" || stage == "write-stream"
				if beforeWrite {
					testWebsocketWritePayloadHook = func(*websocket.Conn) { close(reached); <-release }
					defer func() { testWebsocketWritePayloadHook = nil }()
				}
				if stage == "dial" || stage == "cancel" || fallback || beforeWrite {
					done := make(chan error, 1)
					go func() {
						if stage == "fallback-stream" || stage == "write-stream" {
							stream, err := e.ExecuteStream(ctx, a, req, opts)
							if err == nil {
								for chunk := range stream.Chunks {
									if chunk.Err != nil {
										err = chunk.Err
									}
								}
							}
							done <- err
							return
						}
						_, err := e.Execute(ctx, a, req, opts)
						done <- err
					}()
					<-reached
					if stage == "cancel" {
						cancel()
					} else {
						publish()
					}
					unblock()
					err := <-done
					if stage == "cancel" {
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("expected cancellation, got %v", err)
						}
					} else {
						requireCodexContextReset(t, err)
					}
					if len(received) != 0 {
						t.Fatal("sent on invalidated dial")
					}
					return
				}
				input := make(chan coreexecutor.WebsocketInput, 3)
				ctx = coreexecutor.WithWebsocketInput(coreexecutor.WithDownstreamWebsocket(ctx), input)
				if stage == "reselected" {
					opts.Metadata[coreexecutor.CrossAccountFailoverMetadataKey] = true
					req.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
				}
				if stage == "intercept" {
					opts.RequestAfterAuthInterceptor = func(context.Context, coreexecutor.RequestAfterAuthInterceptRequest) coreexecutor.RequestAfterAuthInterceptResponse {
						close(reached)
						<-release
						return coreexecutor.RequestAfterAuthInterceptResponse{}
					}
				}
				stream, err := e.ExecuteStream(ctx, a, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				read := func(event string) {
					t.Helper()
					for c := range stream.Chunks {
						if c.Err != nil {
							t.Fatal(c.Err)
						}
						if event != "error" && ojson.GetBytes(c.Payload, "type").String() == "error" {
							t.Fatalf("unexpected rejection while waiting for %s: %s", event, c.Payload)
						}
						if ojson.GetBytes(c.Payload, "type").String() == event {
							return
						}
					}
					t.Fatal("stream ended before " + event)
				}
				read("response.created")
				if stage == "in-flight" {
					<-reached
					publish()
					unblock()
				}
				read("response.completed")
				if <-received != "response.create" {
					t.Fatal("initial create missing")
				}
				if stage == "queue" {
					input <- coreexecutor.WebsocketInput{Payload: []byte(`{"type":"response.steer","previous_response_id":"resp_1","input":"steer"}`)}
					<-reached
					if <-received != "response.steer" {
						t.Fatal("steer missing")
					}
				}
				if stage == "revoked" {
					publish()
				}
				duplexWrite := stage == "write-create" || stage == "write-steer"
				if duplexWrite {
					testWebsocketWritePayloadHook = func(*websocket.Conn) { close(reached); <-release }
					defer func() { testWebsocketWritePayloadHook = nil }()
				}
				if stage == "write-steer" {
					input <- coreexecutor.WebsocketInput{Payload: []byte(`{"type":"response.steer","event_id":"next","previous_response_id":"resp_1","input":"steer"}`)}
				} else {
					input <- coreexecutor.WebsocketInput{Payload: []byte(`{"type":"response.create","event_id":"next","previous_response_id":"resp_1","input":[{"role":"user","content":"next"}]}`)}
				}
				if stage == "queue" {
					// A locally rejected sentinel proves the preceding create has been queued.
					input <- coreexecutor.WebsocketInput{Payload: []byte(`{"type":"unsupported"}`)}
					read("error")
					publish()
					unblock()
				}
				if stage == "intercept" || duplexWrite {
					<-reached
					publish()
					unblock()
				}
				if stage == "reselected" {
					read("response.completed")
					if <-received != "response.create" {
						t.Fatal("continuation of the new socket did not reach upstream")
					}
					return
				}
				var terminal error
				for chunk := range stream.Chunks {
					if chunk.Err != nil {
						terminal = chunk.Err
					}
					if len(received) > 0 {
						t.Fatal("stale create reached the wire")
					}
				}
				if stage == "revoked" {
					if terminal == nil || terminal.Error() != "websocket credential is no longer enabled" {
						t.Fatalf("revocation: %v", terminal)
					}
					return
				}
				var failure *coreexecutor.UpstreamWebsocketTurnError
				if !errors.As(terminal, &failure) || !failure.Idle || len(failure.Abandoned) != 1 || failure.Abandoned[0].EventID != "next" {
					t.Fatalf("lost unsent event correlation: %#v", failure)
				}
				requireCodexContextReset(t, failure.Abandoned[0])
			})
		}
	}
}

func TestCodexOAuthQueuedCancellation(t *testing.T) {
	for _, stage := range []string{"request", "request-stream", "writer"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, req, opts := codexIdentityFixture("http://127.0.0.1:1")
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
				e := NewCodexWebsocketsExecutor(identityConfig())
				e.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
				s := e.getOrCreateSession(t.Name())
				defer e.CloseExecutionSession(t.Name())
				slot := &s.reqMu
				if stage == "writer" {
					slot = &s.writeMu
				}
				slot.Lock()
				defer slot.Unlock()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					switch stage {
					case "writer":
						refused, sent := writeCodexTurn(ctx, s, &websocket.Conn{}, nil, func() error {
							t.Error("cancelled writer registered a submission")
							return errors.New("unexpected commit")
						})
						if sent != nil {
							t.Errorf("cancelled writer tried the transport: %v", sent)
						}
						done <- refused
					case "request-stream":
						_, err := e.ExecuteStream(ctx, a, req, opts)
						done <- err
					default:
						_, err := e.Execute(ctx, a, req, opts)
						done <- err
					}
				}()
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("queue was not occupied")
				}
				cancel()
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("queue cancellation returned %v", err)
					}
				default:
					t.Fatal("cancelled operation still waiting behind a live turn")
				}
			})
		})
	}
}

func TestCodexOAuthCancelledWriteGateKeepsConnection(t *testing.T) {
	var handshakes atomic.Int32
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handshakes.Add(1)
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			if _, _, errRead := conn.ReadMessage(); errRead != nil {
				return
			}
			received.Add(1)
			if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(identityDone)); errWrite != nil {
				return
			}
		}
	}))
	defer server.Close()

	a, req, opts := codexIdentityFixture(server.URL)
	opts.Metadata = map[string]any{
		coreexecutor.ExecutionSessionMetadataKey: t.Name(),
		coreexecutor.CallerScopeMetadataKey:      "cancel-gate-client",
	}
	e := NewCodexWebsocketsExecutor(identityConfig())
	e.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
	defer e.CloseExecutionSession(t.Name())

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	testWebsocketWritePayloadHook = func(*websocket.Conn) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	defer func() { testWebsocketWritePayloadHook = nil }()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, errExecute := e.Execute(ctx, a, req, opts)
		done <- errExecute
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the post-admission write gate")
	}
	cancel()
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled request returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled request did not return")
	}

	if _, errExecute := e.Execute(t.Context(), a, req, opts); errExecute != nil {
		t.Fatalf("next turn on the retained connection failed: %v", errExecute)
	}
	if got := handshakes.Load(); got != 1 {
		t.Fatalf("websocket handshakes = %d, want 1", got)
	}
	if got := received.Load(); got != 1 {
		t.Fatalf("upstream received turns = %d, want only the post-cancellation turn", got)
	}
}

func TestCodexOAuthSocketOwnership(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, path := range []string{"sync", "stream", "duplex"} {
			t.Run(mode+"/"+path, func(t *testing.T) {
				url, wire := codexIdentityTestUpstream(t, false, path == "duplex")
				a, req, opts := codexIdentityFixture(url)
				a.Metadata["codex_convergence_mode"] = mode
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name(), coreexecutor.CallerScopeMetadataKey: "test-client"}
				cfg := identityConfig()
				cfg.Codex.ResponseSteering = path == "duplex"
				manager := coreauth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				current, errRegister := manager.Register(t.Context(), a)
				if errRegister != nil {
					t.Fatal(errRegister)
				}
				ctx, cancel := context.WithCancel(t.Context())
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
				defer exec.CloseExecutionSession(t.Name())
				defer cancel()
				ctx = manager.WithCodexWebsocketLookup(ctx, manager.GetByID)
				publish := func(replacement *coreauth.Auth) {
					t.Helper()
					updated, errUpdate := manager.Update(ctx, replacement)
					if errUpdate != nil || updated == nil {
						t.Fatalf("publish credential: %v", errUpdate)
					}
					current = updated
				}
				var result *coreexecutor.StreamResult
				input := make(chan coreexecutor.WebsocketInput, 1)
				if path == "duplex" {
					ctx = coreexecutor.WithWebsocketInput(coreexecutor.WithDownstreamWebsocket(ctx), input)
				}
				send := func(payload []byte) error {
					turn := req
					turn.Payload = payload
					if path == "sync" {
						_, err := exec.Execute(ctx, current, turn, opts)
						return err
					}
					if path == "duplex" && result != nil {
						input <- coreexecutor.WebsocketInput{Payload: payload}
					} else {
						var err error
						result, err = exec.ExecuteStream(ctx, current, turn, opts)
						if err != nil {
							return err
						}
					}
					complete := false
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							return chunk.Err
						}
						if bytes.Contains(chunk.Payload, []byte("response.completed")) {
							complete = true
							if path == "duplex" {
								break
							}
						}
					}
					if !complete {
						t.Fatal("missing response.completed")
					}
					return nil
				}
				if err := send(req.Payload); err != nil {
					t.Fatal(err)
				}
				first := <-wire
				rotated := current.Clone()
				rotated.Metadata["access_token"] = "synthetic-rotated"
				publish(rotated)
				updated := *cfg
				updated.Codex.IdentityConvergence.Mode = "off"
				manager.SetConfig(&updated)
				if live, _, ok := coreauth.CodexWebsocketLookup(ctx, a.ID); !ok || live == nil || live.Metadata["access_token"] != "synthetic-rotated" {
					t.Fatal("rotation was not published")
				}
				next := ojson.NewDoc(req.Payload)
				_ = next.Set("type", "response.create")
				_ = next.Set("previous_response_id", "resp_1")
				if err := send(next.Bytes()); err != nil {
					t.Fatal(err)
				}
				if got := <-wire; got.conn != first.conn || ojson.GetBytes(got.body, "previous_response_id").String() != "resp_1" {
					t.Fatal("same owner lost its continuation")
				}
				replacement := current.Clone()
				replacement.Metadata["account_id"] = "account-B"
				publish(replacement)
				live, config, ok := coreauth.CodexWebsocketLookup(ctx, a.ID)
				if !ok || live == nil || live.Metadata["account_id"] != "account-B" || config == nil || config.Codex.IdentityConvergence.Mode != "off" {
					t.Fatal("live state not applied")
				}
				sendIdentityRequest(t, "http", config, live, req, opts)
				if got := <-wire; got.headers.Get("Chatgpt-Account-Id") != "account-B" {
					t.Fatal("HTTP did not select the replacement")
				}
				err := send(next.Bytes())
				if len(wire) != 0 {
					got := <-wire
					t.Fatalf("old continuation reached upstream on socket %d (original %d), error=%v", got.conn, first.conn, err)
				}
				requireCodexContextReset(t, err)
				if path != "duplex" {
					if err := send(req.Payload); err != nil {
						t.Fatal(err)
					}
					if got := <-wire; got.conn == first.conn || got.headers.Get("Chatgpt-Account-Id") != "account-B" {
						t.Fatal("explicit context did not bind a new socket")
					}
				}
			})
		}
	}
}

func TestCodexOAuthIdleChange(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, change := range []string{
			"disable-enable", "replace-restore", "switch-back", "disable", "delete", "revoke",
			"global", "global-back", "global-header-back", "credential-header-back", "irrelevant-header-back",
			"installation", "installation-back", "proxy-back", "credential-proxy-back", "unrelated", "no-session", "masked",
		} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				cfg := identityConfig()
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceMode(mode)
				url, wire := codexIdentityServer(t)
				a, req, opts := codexIdentityFixture(url)
				if change == "no-session" {
					opts.Headers = nil
				}
				if change == "masked" {
					a.Metadata["codex_convergence_mode"] = mode
				}
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name(), coreexecutor.CallerScopeMetadataKey: "same"}
				m := coreauth.NewManager(nil, nil, nil)
				m.SetConfig(cfg)
				selected, errRegister := m.Register(t.Context(), a)
				if errRegister != nil {
					t.Fatal(errRegister)
				}
				ctx := m.WithCodexWebsocketLookup(t.Context(), m.GetByID)
				e := NewCodexWebsocketsExecutor(cfg)
				e.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
				defer e.CloseExecutionSession(t.Name())
				if _, err := e.Execute(ctx, selected, req, opts); err != nil {
					t.Fatal(err)
				}
				first := <-wire
				other := map[string]string{"off": "device", "device": "off"}[mode]
				updated := selected.Clone()
				update := func(next *coreauth.Auth) {
					t.Helper()
					if _, err := m.Update(ctx, next); err != nil {
						t.Fatal(err)
					}
				}
				switch change {
				case "disable", "disable-enable":
					updated.Disabled = true
					updated.Status = coreauth.StatusDisabled
					update(updated)
				case "delete":
					m.Remove(ctx, selected.ID)
				case "revoke":
					m.MarkResult(ctx, coreauth.Result{AuthID: selected.ID, Provider: "codex", AccessToken: selected.Metadata["access_token"].(string), Error: &coreauth.Error{Code: "unauthorized", HTTPStatus: 401}})
					if revoked, ok := m.GetByID(selected.ID); !ok || !coreauth.CodexOAuthRevoked(revoked) {
						t.Fatal("revocation not published")
					}
				case "replace-restore":
					updated.Metadata["chatgpt_user_id"] = "replacement"
					update(updated)
				case "switch-back":
					updated.Metadata["codex_convergence_mode"] = other
					update(updated)
				case "global", "global-back", "global-header-back", "installation", "installation-back", "proxy-back", "masked", "unrelated":
					next := *cfg
					switch change {
					case "installation", "installation-back":
						next.Codex.IdentityConvergence.InstallationID = "different"
					case "global-header-back":
						next.CodexHeaderDefaults.UserAgent = "changed"
					case "proxy-back":
						next.ProxyURL = "http://127.0.0.1:1"
					case "global", "global-back", "masked":
						next.Codex.IdentityConvergence.Mode = config.CodexConvergenceMode(other)
					}
					next.Debug = !cfg.Debug
					m.SetConfig(&next)
					if change == "global-back" || change == "global-header-back" || change == "installation-back" || change == "proxy-back" {
						m.SetConfig(cfg)
					}
				case "credential-proxy-back":
					updated.ProxyURL = "http://127.0.0.1:1"
					update(updated)
					update(selected.Clone())
				case "credential-header-back", "irrelevant-header-back":
					changed := selected.Clone()
					name := "Thread-Id"
					if change == "irrelevant-header-back" {
						name = "X-Other"
					}
					changed.Attributes["header:"+name] = "different"
					update(changed)
					if published, ok := m.GetByID(selected.ID); !ok || (published.CodexContinuityGeneration() != selected.CodexContinuityGeneration()) != (change == "credential-header-back") {
						t.Fatal("adding an override did not respect the handshake field boundary")
					}
					update(selected.Clone())
				}
				if change == "disable-enable" || change == "replace-restore" || change == "switch-back" {
					update(selected.Clone())
				}
				live, _, _ := coreauth.CodexWebsocketLookup(ctx, selected.ID)
				if live == nil {
					live = selected
				}
				d := ojson.NewDoc(req.Payload)
				_ = d.Set("previous_response_id", "resp_1")
				req.Payload = d.Bytes()
				_, err := e.Execute(ctx, live, req, opts)
				if (change == "installation" || change == "installation-back") && mode == "off" {
					if err != nil || (<-wire).conn != first.conn {
						t.Fatalf("disabled mapping observed installation: %v", err)
					}
					return
				}
				switch change {
				case "unrelated", "no-session", "masked", "irrelevant-header-back", "proxy-back":
					if err != nil || (<-wire).conn != first.conn {
						t.Fatalf("lost continuity: %v", err)
					}
				case "disable", "delete", "revoke":
					if err == nil || err.Error() != "websocket credential is no longer enabled" {
						t.Fatalf("expected denial, got %v", err)
					}
				default:
					requireCodexContextReset(t, err)
				}
				if len(wire) != 0 {
					t.Fatal("stale continuation was sent")
				}
			})
		}
	}
}

func TestCodexOAuthRebuild(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, change := range []string{"member", "epoch", "caller", "explicit", "header", "session", "alias", "model", "loss", "mode", "filter"} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				url, wire := codexIdentityServer(t)
				cfg := identityConfig()
				cfg.Codex.IdentityConvergence.InstallationID = "fixed"
				a, req, opts := codexIdentityFixture(url)
				a.Metadata["codex_convergence_mode"] = mode
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
				req.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: "caller"}
				caller := "caller"
				if change == "explicit" {
					opts.WebsocketCallerScope = &caller
				}
				if change == "alias" {
					a.Attributes["header:Session_id"] = "$Input-Session"
					opts.Headers.Set("Input-Session", "explicit-cache")
				}
				modelHeader := func(value string) {
					req.Model = "test-codex-ownership"
					registry.GetGlobalRegistry().RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: req.Model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Conversation_id": value}}}})
				}
				if change == "model" {
					modelHeader("first")
					defer registry.GetGlobalRegistry().UnregisterClient(t.Name())
				}
				e := NewCodexWebsocketsExecutor(cfg)
				e.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
				defer e.CloseExecutionSession(t.Name())
				send := func(raw []byte) error {
					r := req
					r.Payload = raw
					_, err := e.Execute(t.Context(), a, r, opts)
					return err
				}
				if err := send(req.Payload); err != nil {
					t.Fatal(err)
				}
				first := <-wire
				a = a.Clone()
				switch change {
				case "member", "filter":
					a.Metadata["chatgpt_user_id"] = "someone-else"
				case "epoch":
					a.RegistrationEpoch++
				case "caller":
					req.Metadata[coreexecutor.CallerScopeMetadataKey] = "replacement"
				case "explicit":
					caller = "replacement"
				case "header":
					a.Attributes["header:Thread-Id"] = "other"
				case "session":
					opts.Headers.Set("Session-Id", "other")
				case "alias":
					opts.Headers.Set("Input-Session", "second")
				case "model":
					modelHeader("second")
				case "mode":
					a.Metadata["codex_convergence_mode"] = map[string]string{"off": "device", "device": "off"}[mode]
				case "loss":
					sess := e.getOrCreateSession(t.Name())
					sess.connMu.Lock()
					c := sess.conn
					sess.connMu.Unlock()
					e.invalidateUpstreamConnWithoutDisconnectNotify(sess, c, "test", nil)
				}
				if change == "filter" {
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"previous_response_id"}}}
				}
				prev := ojson.NewDoc(req.Payload)
				_ = prev.Set("previous_response_id", "resp_1")
				for _, payload := range [][]byte{prev.Bytes(), []byte(`{"model":"gpt-5.5","type":"response.append","input":[]}`), []byte(`{"model":"gpt-5.5","input":[{"type":"function_call_output","call_id":"old","output":"stale"}]}`), []byte(`{"model":"gpt-5.5","input":[]}`)} {
					err := send(payload)
					if len(wire) > 0 {
						t.Fatal("unsafe continuation reached upstream")
					}
					requireCodexContextReset(t, err)
				}
				if err := send(req.Payload); err != nil {
					t.Fatal(err)
				}
				if got := <-wire; got.conn == first.conn {
					t.Fatal("stale connection reused after explicit reset")
				}
			})
		}
	}
}

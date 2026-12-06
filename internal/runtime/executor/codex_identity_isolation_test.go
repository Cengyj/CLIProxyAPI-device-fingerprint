package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	internalcache "github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type codexIdentityIsolationAttempt struct {
	authID   string
	failover bool
	caller   string
}

type codexIdentityIsolationObserver struct {
	cliproxyauth.ProviderExecutor
	mu       sync.Mutex
	attempts []codexIdentityIsolationAttempt
	refresh  func(context.Context, *cliproxyauth.Auth) (*cliproxyauth.Auth, error)
}

type codexIdentityWriteFaultConn struct {
	net.Conn
	armed     atomic.Bool
	limit     int
	writes    atomic.Int32
	written   atomic.Int32
	requested atomic.Int32
}

type codexIdentityInstructionFrame struct {
	body       []byte
	headers    http.Header
	connection int32
	responseID string
}

type codexIdentityInstructionReceiver struct {
	server            *httptest.Server
	frames            chan codexIdentityInstructionFrame
	handshakes        atomic.Int32
	modelFrames       atomic.Int32
	httpRequests      atomic.Int32
	historyRejections atomic.Int32
	rejectUpgrade     atomic.Bool
}

func newCodexIdentityInstructionReceiver(t *testing.T, additionalAccounts ...string) *codexIdentityInstructionReceiver {
	t.Helper()
	r := &codexIdentityInstructionReceiver{frames: make(chan codexIdentityInstructionFrame, 16)}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if !websocket.IsWebSocketUpgrade(request) {
			r.httpRequests.Add(1)
			http.Error(w, "unexpected HTTP fallback", http.StatusBadRequest)
			return
		}
		connection := r.handshakes.Add(1)
		if r.rejectUpgrade.Load() {
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"fixture upgrade rejected"}}`))
			return
		}
		allowedAccount := request.Header.Get("Chatgpt-Account-Id") == "account-A"
		for _, account := range additionalAccounts {
			allowedAccount = allowedAccount || request.Header.Get("Chatgpt-Account-Id") == account
		}
		if request.Header.Get("Authorization") != "Bearer oauth-fixture-A" || !allowedAccount {
			t.Error("managed-instructions fixture did not receive the intended regular OAuth credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, request, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer func() {
			if errClose := conn.Close(); errClose != nil {
				t.Logf("close instruction fixture: %v", errClose)
			}
		}()
		previous := ""
		for turn := 0; ; turn++ {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			r.modelFrames.Add(1)
			if parent := ojson.GetBytes(body, "previous_response_id").String(); parent != "" && parent != previous {
				r.historyRejections.Add(1)
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status":400,"error":{"code":"foreign_history","message":"parent is not owned by this socket"}}`)); errWrite != nil {
					return
				}
				continue
			}
			previous = fmt.Sprintf("identity-instructions-%d-%d", connection, turn)
			r.frames <- codexIdentityInstructionFrame{body: bytes.Clone(body), headers: request.Header.Clone(), connection: connection, responseID: previous}
			for _, kind := range []string{"response.created", "response.completed"} {
				event := ojson.NewDocString(`{"response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"instructions-fixture-ok"}]}]}}`)
				_ = event.Set("type", kind)
				_ = event.Set("response.id", previous)
				if errWrite := conn.WriteMessage(websocket.TextMessage, event.Bytes()); errWrite != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(r.server.Close)
	return r
}

func codexIdentityInstructionPayload(t *testing.T, raw string) []byte {
	t.Helper()
	doc := ojson.NewDocString(raw)
	for path, value := range map[string]string{
		"model": "gpt-5.4", "client_metadata.session_id": codexIdentityOriginalUUID,
		"client_metadata.thread_id":               codexIdentityOriginalUUID,
		"client_metadata.x-codex-installation-id": "client-installation",
	} {
		if errSet := doc.Set(path, value); errSet != nil {
			t.Fatal(errSet)
		}
	}
	return doc.Bytes()
}

func checkCodexIdentityInstructionFrame(t *testing.T, mode config.CodexConvergenceMode, frame codexIdentityInstructionFrame, original ...[]byte) {
	t.Helper()
	wantID, wantThread, wantHyphen := codexIdentityOriginalUUID, codexIdentityOriginalUUID, ""
	wantHeaderThread := ""
	if mode != config.CodexConvergenceOff {
		wantID, wantThread = codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID
		wantHyphen, wantHeaderThread = codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID
		if len(original) > 0 {
			// These fixtures use the same original session/thread in their
			// handshake and frame. Recompute from the independently fixed scope.
			mapOpaque := func(raw string) string {
				if raw == codexIdentityOriginalUUID {
					return codexIdentityDeviceMappedUUID
				}
				if raw == "" {
					return ""
				}
				sum := sha256.Sum256([]byte("account:authsub_2e559ab984021015:authsub_2e559ab984021015" + "\x00" + raw))
				return raw + "-" + hex.EncodeToString(sum[:8])
			}
			wantID = mapOpaque(ojson.GetBytes(original[0], "client_metadata.session_id").String())
			wantHeaderThread = mapOpaque(ojson.GetBytes(original[0], "client_metadata.thread_id").String())
			wantHyphen = wantID
			// The root/child fixtures omit the request header entirely.
			wantThread = ""
		}
	}
	input := codexIdentityInstructionPayload(t, `{}`)
	if len(original) > 0 {
		input = original[0]
	}
	wantBodySession := ojson.GetBytes(input, "client_metadata.session_id").String()
	wantBodyThread := ojson.GetBytes(input, "client_metadata.thread_id").String()
	wantInstallation := ojson.GetBytes(input, "client_metadata.x-codex-installation-id").String()
	if mode == config.CodexConvergenceDevice {
		wantBodySession, wantBodyThread = wantID, wantHeaderThread
		wantInstallation = codexIdentityDeviceInstallation
	}
	if frame.headers.Get("Session_id") != wantID || frame.headers.Get("X-Client-Request-Id") != wantThread ||
		frame.headers.Get("Session-Id") != wantHyphen || frame.headers.Get("Thread-Id") != wantHeaderThread ||
		ojson.GetBytes(frame.body, "client_metadata.session_id").String() != wantBodySession ||
		ojson.GetBytes(frame.body, "client_metadata.thread_id").String() != wantBodyThread ||
		ojson.GetBytes(frame.body, "client_metadata.x-codex-installation-id").String() != wantInstallation {
		t.Fatalf("mode=%s identity projection differs from independent vectors: headers=%v body=%s", mode, frame.headers, frame.body)
	}
	if ojson.GetBytes(frame.body, "audit").Raw != `["once"]` || ojson.GetBytes(frame.body, "client_metadata.cpa_session_instructions").Exists() {
		t.Fatalf("payload rules accumulated or private instructions marker escaped: %s", frame.body)
	}
}

func TestCodexIdentityIsolationManagedInstructionsConnection(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream_%t", mode, stream), func(t *testing.T) {
				receiver := newCodexIdentityInstructionReceiver(t)
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(receiver.server.URL)
				ctx := core.WithDownstreamWebsocket(t.Context())
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name()}}
				send := func(raw string) codexIdentityInstructionFrame {
					t.Helper()
					before := helps.PayloadConfigEvaluationCount()
					response := codexIdentityIntegrationRun(t, exec, ctx, auth, core.Request{Model: "gpt-5.4", Payload: codexIdentityInstructionPayload(t, raw)}, opts, stream)
					frame := <-receiver.frames
					if !bytes.Contains(response, []byte(frame.responseID)) || !bytes.Contains(response, []byte("instructions-fixture-ok")) || !bytes.Contains(response, []byte(`"status":"completed"`)) || helps.PayloadConfigEvaluationCount()-before != 1 {
						t.Fatalf("missing completed business result or incorrect rule count: response=%s rules=%d", response, helps.PayloadConfigEvaluationCount()-before)
					}
					checkCodexIdentityInstructionFrame(t, mode, frame)
					return frame
				}
				root := send(`{"type":"response.create","input":"root","instructions":"baseline A","client_metadata":{"cpa_session_instructions":"start"}}`)
				if ojson.GetBytes(root.body, "input.0.role").String() != "developer" || ojson.GetBytes(root.body, "input.0.content.0.text").String() != "baseline A" || ojson.GetBytes(root.body, "instructions").String() != "" {
					t.Fatalf("managed root did not bind its baseline: %s", root.body)
				}
				delta := send(`{"type":"response.append","input":"next","instructions":"turn B","client_metadata":{"cpa_session_instructions":"reuse"}}`)
				if ojson.GetBytes(delta.body, "previous_response_id").String() != root.responseID || ojson.GetBytes(delta.body, "input.#").Int() != 1 || ojson.GetBytes(delta.body, "instructions").String() != "turn B" || delta.connection != root.connection {
					t.Fatalf("managed delta lost socket proof or turn-local instructions: %s", delta.body)
				}
				inherited := send(`{"type":"response.append","input":"unmarked"}`)
				if ojson.GetBytes(inherited.body, "previous_response_id").String() != delta.responseID || ojson.GetBytes(inherited.body, "instructions").String() != "" || inherited.connection != root.connection {
					t.Fatalf("unmarked append did not retain the managed chain: %s", inherited.body)
				}
				reject := func(testOpts core.Options, previous string) {
					t.Helper()
					payload := ojson.NewDoc(codexIdentityInstructionPayload(t, `{"type":"response.create","input":"delta"}`))
					_ = payload.Set("previous_response_id", previous)
					beforeFrames, beforeHandshakes := receiver.modelFrames.Load(), receiver.handshakes.Load()
					var errExecute error
					if stream {
						_, errExecute = exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: payload.Bytes()}, testOpts)
					} else {
						_, errExecute = exec.Execute(ctx, auth, core.Request{Model: "gpt-5.4", Payload: payload.Bytes()}, testOpts)
					}
					var turnErr *core.UpstreamWebsocketTurnError
					if !errors.As(errExecute, &turnErr) || !turnErr.FullContextRequired || turnErr.StatusCode() != http.StatusConflict || receiver.modelFrames.Load() != beforeFrames || receiver.handshakes.Load() != beforeHandshakes {
						t.Fatalf("unsafe continuation must reject 409 before sending: err=%v frames=%d handshakes=%d", errExecute, receiver.modelFrames.Load()-beforeFrames, receiver.handshakes.Load()-beforeHandshakes)
					}
				}
				other := opts
				other.Metadata = map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name() + "/other"}
				reject(other, inherited.responseID)
				other = opts
				other.Headers = opts.Headers.Clone()
				other.Headers.Set("Session-Id", "different-client-session")
				reject(other, inherited.responseID)
				reject(opts, "unknown-parent")
				sess := exec.getOrCreateSession(t.Name())
				sess.connMu.Lock()
				old := sess.conn
				sess.connMu.Unlock()
				exec.invalidateUpstreamConnWithoutDisconnectNotify(sess, old, "identity_managed_reconnect", nil)
				reject(opts, inherited.responseID)
				replay := send(`{"type":"response.create","input":"full replay","client_metadata":{"cpa_session_instructions":"reuse"}}`)
				if replay.connection == root.connection || ojson.GetBytes(replay.body, "previous_response_id").Exists() || ojson.GetBytes(replay.body, "input.0.content.0.text").String() != "baseline A" || receiver.modelFrames.Load() != 4 || receiver.handshakes.Load() != 2 || receiver.httpRequests.Load() != 0 || receiver.historyRejections.Load() != 0 {
					t.Fatalf("managed replay failed to restore an isolated baseline: body=%s frames=%d handshakes=%d", replay.body, receiver.modelFrames.Load(), receiver.handshakes.Load())
				}
				t.Log("regular_oauth=true model_frames=4 handshakes=2 local_409_rejections=4 rejected_model_frames=0 http_fallbacks=0 terminal=response.completed rules_per_sent_attempt=1")
			})
		}
	}
}

func TestCodexIdentityIsolationDuplexInstructionsInheritance(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, managed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/managed_%t", mode, managed), func(t *testing.T) {
				receiver := newCodexIdentityInstructionReceiver(t)
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode, cfg.Codex.ResponseSteering = mode, true
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(receiver.server.URL)
				ctx, cancel := context.WithCancel(core.WithDownstreamWebsocket(t.Context()))
				defer cancel()
				input := make(chan core.WebsocketInput, 1)
				ctx = core.WithWebsocketInput(ctx, input)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name()}}
				root := ojson.NewDoc(codexIdentityInstructionPayload(t, `{"type":"response.create","input":"root","instructions":"baseline A"}`))
				if managed {
					_ = root.Set("client_metadata.cpa_session_instructions", "start")
				}
				before := helps.PayloadConfigEvaluationCount()
				result, errStream := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: root.Bytes()}, opts)
				if errStream != nil {
					t.Fatal(errStream)
				}
				for turn := 0; turn < 3; turn++ {
					if turn > 0 {
						payload := codexIdentityInstructionPayload(t, `{"type":"response.append","input":"next"}`)
						if mode != config.CodexConvergenceOff && !managed {
							doc := ojson.NewDoc(payload)
							if errSet := doc.SetRaw("input", `[{"role":"user","content":"next"}]`); errSet != nil {
								t.Fatal(errSet)
							}
							payload = doc.Bytes()
						}
						if turn == 1 {
							doc := ojson.NewDoc(payload)
							_ = doc.Set("instructions", "turn B")
							payload = doc.Bytes()
						}
						input <- core.WebsocketInput{Payload: payload}
					}
					completed := false
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
						kind := ojson.GetBytes(chunk.Payload, "type").String()
						if kind == "error" || kind == "response.failed" || kind == "response.incomplete" {
							t.Fatalf("turn %d rejected before the expected completion: %s", turn, chunk.Payload)
						}
						if kind == "response.completed" {
							completed = ojson.GetBytes(chunk.Payload, "response.status").String() == "completed" && bytes.Contains(chunk.Payload, []byte("instructions-fixture-ok"))
							break
						}
					}
					if !completed {
						t.Fatalf("turn %d stream closed without its expected terminal", turn)
					}
					var frame codexIdentityInstructionFrame
					select {
					case frame = <-receiver.frames:
					default:
						t.Fatalf("turn %d completed without a recorded upstream frame", turn)
					}
					checkCodexIdentityInstructionFrame(t, mode, frame)
					wantInstructions := "turn B"
					if turn == 0 {
						wantInstructions = "baseline A"
					}
					if managed && turn != 1 {
						wantInstructions = ""
					}
					if !completed || frame.connection != 1 || ojson.GetBytes(frame.body, "instructions").String() != wantInstructions || helps.PayloadConfigEvaluationCount()-before != int64(turn+1) {
						t.Fatalf("turn %d inheritance/completion/rules mismatch: completed=%t body=%s rules=%d", turn, completed, frame.body, helps.PayloadConfigEvaluationCount()-before)
					}
					if managed && turn == 0 && ojson.GetBytes(frame.body, "input.0.content.0.text").String() != "baseline A" {
						t.Fatalf("managed root lost baseline: %s", frame.body)
					}
					if turn > 0 && ojson.GetBytes(frame.body, "previous_response_id").String() != fmt.Sprintf("identity-instructions-1-%d", turn-1) {
						t.Fatalf("duplex append lost socket-owned parent: %s", frame.body)
					}
				}
				cancel()
				for range result.Chunks {
				}
				if receiver.modelFrames.Load() != 3 || receiver.handshakes.Load() != 1 || receiver.httpRequests.Load() != 0 || receiver.historyRejections.Load() != 0 {
					t.Fatal("duplex inheritance replayed or mixed socket history")
				}
				t.Log("regular_oauth=true model_frames=3 handshakes=1 http_fallbacks=0 terminal=response.completed rules_per_turn=1")
			})
		}
	}
}

func TestCodexIdentityIsolationRequiredWebsocketRecovery(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream_%t", mode, stream), func(t *testing.T) {
				receiver := newCodexIdentityInstructionReceiver(t)
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				exec := NewCodexAutoExecutor(cfg)
				exec.wsExec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(receiver.server.URL)
				ctx := core.WithDownstreamWebsocket(t.Context())
				required := core.WithRequiredUpstreamWebsocket(ctx)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name()}}
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityInstructionPayload(t, `{"type":"response.create","input":"root","instructions":"A"}`)}
				reject := func(callCtx context.Context, replay bool, wantHandshake int32) {
					t.Helper()
					beforeFrames, beforeHandshakes := receiver.modelFrames.Load(), receiver.handshakes.Load()
					var errExecute error
					if stream {
						_, errExecute = exec.ExecuteStream(callCtx, auth, req, opts)
					} else {
						_, errExecute = exec.Execute(callCtx, auth, req, opts)
					}
					var status interface{ StatusCode() int }
					if !errors.As(errExecute, &status) || status.StatusCode() != http.StatusUpgradeRequired || (replay && !core.IsUpstreamWebsocketReplayRequired(errExecute)) || receiver.modelFrames.Load() != beforeFrames || receiver.handshakes.Load()-beforeHandshakes != wantHandshake || receiver.httpRequests.Load() != 0 {
						t.Fatalf("required-WS rejection must not send HTTP/model frames: err=%v frames=%d handshakes=%d", errExecute, receiver.modelFrames.Load()-beforeFrames, receiver.handshakes.Load()-beforeHandshakes)
					}
				}
				reject(required, true, 0)
				auth.Attributes["websockets"] = "true"
				reject(required, true, 0)
				receiver.rejectUpgrade.Store(true)
				reject(ctx, false, 1)
				receiver.rejectUpgrade.Store(false)
				send := func(callCtx context.Context) codexIdentityInstructionFrame {
					t.Helper()
					before := helps.PayloadConfigEvaluationCount()
					response := codexIdentityIntegrationRun(t, exec, callCtx, auth, req, opts, stream)
					frame := <-receiver.frames
					checkCodexIdentityInstructionFrame(t, mode, frame)
					if !bytes.Contains(response, []byte(frame.responseID)) || !bytes.Contains(response, []byte("instructions-fixture-ok")) || !bytes.Contains(response, []byte(`"status":"completed"`)) || helps.PayloadConfigEvaluationCount()-before != 1 {
						t.Fatalf("recovered turn lacks completed response or single finalizer: %s", response)
					}
					return frame
				}
				root := send(ctx)
				delta := ojson.NewDoc(req.Payload)
				_ = delta.Set("previous_response_id", root.responseID)
				req.Payload = delta.Bytes()
				continued := send(required)
				wantPrevious := root.responseID
				if mode != config.CodexConvergenceOff && !stream {
					// Reference WS Execute deletes the pointer; native ExecuteStream
					// keeps it. Required socket reuse is checked independently.
					wantPrevious = ""
				}
				if continued.connection != root.connection || ojson.GetBytes(continued.body, "previous_response_id").String() != wantPrevious {
					t.Fatal("required continuation failed to use the retained socket")
				}
				sess := exec.wsExec.getOrCreateSession(t.Name())
				sess.connMu.Lock()
				old := sess.conn
				sess.connMu.Unlock()
				exec.wsExec.invalidateUpstreamConnWithoutDisconnectNotify(sess, old, "identity_required_reconnect", nil)
				reject(required, true, 0)
				req.Payload = codexIdentityInstructionPayload(t, `{"type":"response.create","input":"full context recovery","instructions":"A"}`)
				recovered := send(ctx)
				if recovered.connection == root.connection || receiver.handshakes.Load() != 3 || receiver.modelFrames.Load() != 3 || receiver.httpRequests.Load() != 0 || receiver.historyRejections.Load() != 0 {
					t.Fatal("full-context recovery did not establish exactly one new connection")
				}
				t.Log("regular_oauth=true local_426_rejections=3 upgrade_426_rejections=1 model_frames=3 handshakes=3 http_fallbacks=0 terminal=response.completed rules_per_sent_attempt=1")
			})
		}
	}
}

func newCodexIdentityInstructionProxy(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var connects atomic.Int32
	var tunnels sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		upstream, errDial := (&net.Dialer{}).DialContext(request.Context(), "tcp", request.Host)
		if errDial != nil {
			t.Error(errDial)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() {
			if errClose := upstream.Close(); errClose != nil && !errors.Is(errClose, net.ErrClosed) {
				t.Logf("close proxy upstream: %v", errClose)
			}
		}()
		client, buffered, errHijack := w.(http.Hijacker).Hijack()
		if errHijack != nil {
			t.Error(errHijack)
			return
		}
		defer func() {
			if errClose := client.Close(); errClose != nil && !errors.Is(errClose, net.ErrClosed) {
				t.Logf("close proxy client: %v", errClose)
			}
		}()
		tunnels.Add(1)
		defer tunnels.Done()
		connects.Add(1)
		if _, errWrite := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); errWrite != nil {
			t.Error(errWrite)
			return
		}
		if errFlush := buffered.Flush(); errFlush != nil {
			t.Error(errFlush)
			return
		}
		forwarded := make(chan struct{})
		go func() {
			defer close(forwarded)
			_, _ = io.Copy(upstream, buffered)
			if errClose := upstream.Close(); errClose != nil && !errors.Is(errClose, net.ErrClosed) {
				t.Logf("close finished proxy upload: %v", errClose)
			}
		}()
		_, _ = io.Copy(client, upstream)
		if errClose := client.Close(); errClose != nil && !errors.Is(errClose, net.ErrClosed) {
			t.Logf("close finished proxy download: %v", errClose)
		}
		<-forwarded
	}))
	t.Cleanup(func() {
		server.Close()
		tunnels.Wait()
	})
	return server, &connects
}

func TestCodexIdentityIsolationDuplexAuthAttributeReload(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, field := range []string{"custom_header", "base_url", "proxy_url"} {
			t.Run(string(mode)+"/"+field, func(t *testing.T) {
				originalReceiver := newCodexIdentityInstructionReceiver(t)
				newReceiver := newCodexIdentityInstructionReceiver(t)
				originalProxy, originalConnects := newCodexIdentityInstructionProxy(t)
				newProxy, newConnects := newCodexIdentityInstructionProxy(t)
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode, cfg.Codex.ResponseSteering = mode, true
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(originalReceiver.server.URL)
				auth.Attributes["header:X-Identity-Reload"] = "original-header"
				auth.ProxyURL = originalProxy.URL
				var live atomic.Pointer[cliproxyauth.Auth]
				var lookups atomic.Int32
				live.Store(auth.Clone())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) {
					lookups.Add(1)
					current := live.Load()
					return current, current != nil && current.ID == id
				})
				input := make(chan core.WebsocketInput, 1)
				ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name()}}
				beforeRules := helps.PayloadConfigEvaluationCount()
				result, errStream := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: codexIdentityInstructionPayload(t, `{"type":"response.create","input":"root","instructions":"bound baseline","client_metadata":{"cpa_session_instructions":"start"}}`)}, opts)
				if errStream != nil {
					t.Fatal(errStream)
				}
				readCompleted := func() {
					t.Helper()
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
						if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
							if ojson.GetBytes(chunk.Payload, "response.status").String() != "completed" || !bytes.Contains(chunk.Payload, []byte("instructions-fixture-ok")) {
								t.Fatalf("incomplete fixture response: %s", chunk.Payload)
							}
							return
						}
					}
					t.Fatal("duplex closed before the completed business response")
				}
				readCompleted()
				first := <-originalReceiver.frames
				checkCodexIdentityInstructionFrame(t, mode, first)
				changed := auth.Clone()
				switch field {
				case "custom_header":
					changed.Attributes["header:X-Identity-Reload"] = "reloaded-header"
				case "base_url":
					changed.Attributes["base_url"] = newReceiver.server.URL
				case "proxy_url":
					changed.ProxyURL = newProxy.URL
				}
				beforeLookups := lookups.Load()
				live.Store(changed.Clone())
				input <- core.WebsocketInput{Payload: codexIdentityInstructionPayload(t, `{"type":"response.append","input":"after reload"}`)}
				readCompleted()
				second := <-originalReceiver.frames
				checkCodexIdentityInstructionFrame(t, mode, second)
				if second.connection != first.connection || second.headers.Get("X-Identity-Reload") != "original-header" || ojson.GetBytes(second.body, "previous_response_id").String() != first.responseID || ojson.GetBytes(second.body, "instructions").String() != "" || originalReceiver.handshakes.Load() != 1 || newReceiver.handshakes.Load() != 0 || originalConnects.Load() != 1 || newConnects.Load() != 0 {
					t.Fatalf("active duplex mixed reloaded attributes with the captured socket: headers=%v body=%s old_proxy=%d new_proxy=%d", second.headers, second.body, originalConnects.Load(), newConnects.Load())
				}
				if mode != config.CodexConvergenceOff && lookups.Load() <= beforeLookups {
					t.Fatal("fixture did not exercise the live identity guard after attribute reload")
				}
				cancel()
				for range result.Chunks {
				}
				exec.CloseExecutionSession(t.Name())
				nextExecutor := NewCodexWebsocketsExecutor(cfg)
				nextExecutor.store = exec.store
				defer nextExecutor.CloseExecutionSession(t.Name())
				nextRequest := core.Request{Model: "gpt-5.4", Payload: codexIdentityInstructionPayload(t, `{"type":"response.create","input":"full context after reload","client_metadata":{"cpa_session_instructions":"reuse"}}`)}
				response := codexIdentityIntegrationRun(t, nextExecutor, core.WithDownstreamWebsocket(t.Context()), changed, nextRequest, opts, true)
				target := originalReceiver
				if field == "base_url" {
					target = newReceiver
				}
				third := <-target.frames
				checkCodexIdentityInstructionFrame(t, mode, third)
				wantHeader := "original-header"
				if field == "custom_header" {
					wantHeader = "reloaded-header"
				}
				wantOldConnects, wantNewConnects := int32(2), int32(0)
				if field == "proxy_url" {
					wantOldConnects, wantNewConnects = 1, 1
				}
				if third.headers.Get("X-Identity-Reload") != wantHeader || ojson.GetBytes(third.body, "previous_response_id").Exists() || ojson.GetBytes(third.body, "input.0.content.0.text").String() != "bound baseline" || originalConnects.Load() != wantOldConnects || newConnects.Load() != wantNewConnects || helps.PayloadConfigEvaluationCount()-beforeRules != 3 || !bytes.Contains(response, []byte("instructions-fixture-ok")) || !bytes.Contains(response, []byte(`"status":"completed"`)) {
					t.Fatalf("new connection did not adopt the new attribute while preserving baseline: body=%s headers=%v old_proxy=%d new_proxy=%d rules=%d response=%s", third.body, third.headers, originalConnects.Load(), newConnects.Load(), helps.PayloadConfigEvaluationCount()-beforeRules, response)
				}
				if originalReceiver.modelFrames.Load()+newReceiver.modelFrames.Load() != 3 || originalReceiver.handshakes.Load()+newReceiver.handshakes.Load() != 2 || originalReceiver.httpRequests.Load()+newReceiver.httpRequests.Load() != 0 || originalReceiver.historyRejections.Load()+newReceiver.historyRejections.Load() != 0 {
					t.Fatal("attribute reload replayed a model turn or mixed connection history")
				}
				t.Logf("regular_oauth=true field=%s model_frames=3 handshakes=2 live_identity_guard_lookups=%d original_proxy_connects=%d new_proxy_connects=%d captured_duplex_frozen=true next_connection_reloaded=true managed_baseline_preserved=true terminal=response.completed rules=3", field, lookups.Load(), originalConnects.Load(), newConnects.Load())
			})
		}
	}
}

func (c *codexIdentityWriteFaultConn) Write(payload []byte) (int, error) {
	if !c.armed.Load() {
		return c.Conn.Write(payload)
	}
	c.writes.Add(1)
	c.requested.Add(int32(len(payload)))
	written := 0
	if limit := min(c.limit, len(payload)); limit > 0 {
		var errWrite error
		written, errWrite = c.Conn.Write(payload[:limit])
		c.written.Add(int32(written))
		if errWrite != nil {
			return written, errWrite
		}
	}
	return written, io.ErrClosedPipe
}

// The transport wrapper fails after an exact byte count without changing executor code.
// The first connection has no reader, so only the write path can publish its loss.
func TestCodexIdentityIsolationExactWebsocketWriteLoss(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, limit := range []int{0, 11} {
			t.Run(fmt.Sprintf("%s/bytes_%d", mode, limit), func(t *testing.T) {
				var handshakes, completeFrames atomic.Int32
				rawReceived := make(chan int, 1)
				recoveryFrame := make(chan []byte, 1)
				serverDone := make(chan struct{}, 2)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer func() { serverDone <- struct{}{} }()
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error(errUpgrade)
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close write-fault fixture: %v", errClose)
						}
					}()
					if handshakes.Add(1) == 1 {
						// No application bytes precede arming; count the raw masked frame prefix.
						body, errRead := io.ReadAll(conn.UnderlyingConn())
						if errRead != nil {
							t.Errorf("read failed frame prefix: %v", errRead)
						}
						rawReceived <- len(body)
						return
					}
					for {
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							return
						}
						completeFrames.Add(1)
						recoveryFrame <- bytes.Clone(body)
						for _, kind := range []string{"response.created", "response.completed"} {
							payload := []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"write-recovery","status":"completed","output":[]}}`, kind))
							if errWrite := conn.WriteMessage(websocket.TextMessage, payload); errWrite != nil {
								return
							}
						}
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Payload = codexIdentityIntegrationRules(mode, false)
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(server.URL)
				ctx := core.WithDownstreamWebsocket(t.Context())
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
				sess := exec.getOrCreateSession(t.Name())
				beforeSetupRules := helps.PayloadConfigEvaluationCount()
				prepared, errPrepare := exec.prepareCodexWebsocketStream(ctx, auth, req, opts, sess)
				if errPrepare != nil {
					t.Fatal(errPrepare)
				}
				if got := helps.PayloadConfigEvaluationCount() - beforeSetupRules; got != 1 {
					t.Fatalf("fixture preparation rules = %d, want 1", got)
				}
				var faultConn *codexIdentityWriteFaultConn
				dialer := websocket.Dialer{NetDialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
					conn, errDial := (&net.Dialer{}).DialContext(dialCtx, network, address)
					if errDial != nil {
						return nil, errDial
					}
					faultConn = &codexIdentityWriteFaultConn{Conn: conn, limit: limit}
					return faultConn, nil
				}}
				conn, resp, errDial := dialer.DialContext(ctx, prepared.wsURL, prepared.wsHeaders)
				if resp != nil && resp.Body != nil {
					defer func() {
						if errClose := resp.Body.Close(); errClose != nil {
							t.Logf("close write-fault handshake response: %v", errClose)
						}
					}()
				}
				if errDial != nil {
					t.Fatal(errDial)
				}
				sess.connMu.Lock()
				sess.conn = conn
				sess.connCloser = newWebsocketConnectionCloser(conn)
				sess.authID = auth.ID
				sess.wsURL = prepared.wsURL
				sess.proxyURL = executionProxyURL(ctx, cfg, auth)
				sess.useSIWC = prepared.useSIWC
				sess.identityBinding = prepared.identityBinding
				sess.connCfg = cfg
				sess.hasConnCfg = true
				sess.readerConn = conn
				sess.connMu.Unlock()
				faultConn.armed.Store(true)
				beforeRules := helps.PayloadConfigEvaluationCount()
				result, errCreate := exec.ExecuteStream(ctx, auth, req, opts)
				if result != nil || !core.IsUpstreamWebsocketTurnError(errCreate) {
					t.Fatalf("failed create result=%v error=%v, want turn transport error", result, errCreate)
				}
				if received := <-rawReceived; received != limit || int(faultConn.written.Load()) != limit || faultConn.writes.Load() != 1 || int(faultConn.requested.Load()) <= limit {
					t.Fatalf("fault writes=%d written=%d received=%d requested=%d, want one partial write of %d bytes", faultConn.writes.Load(), faultConn.written.Load(), received, faultConn.requested.Load(), limit)
				}
				if handshakes.Load() != 1 || completeFrames.Load() != 0 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
					t.Fatalf("write failure replayed: handshakes=%d complete_frames=%d rules=%d", handshakes.Load(), completeFrames.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				}
				continuation := ojson.NewDoc(req.Payload)
				if errSet := continuation.Set("previous_response_id", "lost-response"); errSet != nil {
					t.Fatal(errSet)
				}
				_, errContinue := exec.ExecuteStream(core.WithRequiredUpstreamWebsocket(ctx), auth, core.Request{Model: req.Model, Payload: continuation.Bytes()}, opts)
				var turnErr *core.UpstreamWebsocketTurnError
				if !errors.As(errContinue, &turnErr) || !turnErr.FullContextRequired || turnErr.StatusCode() != http.StatusConflict {
					t.Fatalf("continuation error=%v, want 409/full context required", errContinue)
				}
				if handshakes.Load() != 1 || completeFrames.Load() != 0 || helps.PayloadConfigEvaluationCount()-beforeRules != 2 {
					t.Fatalf("continuation sent or skipped its preparation: handshakes=%d complete_frames=%d rules=%d", handshakes.Load(), completeFrames.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				}
				result, errRecover := exec.ExecuteStream(ctx, auth, req, opts)
				if errRecover != nil {
					t.Fatal(errRecover)
				}
				terminal := false
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					terminal = terminal || (bytes.Contains(chunk.Payload, []byte(`"type":"response.completed"`)) && bytes.Contains(chunk.Payload, []byte(`"id":"write-recovery"`)))
				}
				body := <-recoveryFrame
				if !terminal || handshakes.Load() != 2 || completeFrames.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 3 {
					t.Fatalf("full-context recovery terminal=%t handshakes=%d complete_frames=%d rules=%d", terminal, handshakes.Load(), completeFrames.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				}
				if ojson.GetBytes(body, "audit").Raw != `["once"]` || ojson.GetBytes(body, "previous_response_id").Exists() || ojson.GetBytes(body, "client_metadata.thread_id").Exists() || ojson.GetBytes(body, "client_metadata.x-codex-turn-metadata").Exists() {
					t.Fatalf("recovery accumulated rules or restored filtered/history fields: %s", body)
				}
				if !ojson.GetBytes(body, "projection_observed").Bool() {
					t.Fatalf("final rules did not observe the projected native WS session: mode=%s", mode)
				}
				exec.CloseExecutionSession(t.Name())
				<-serverDone
				<-serverDone
				t.Logf("fault_sent_bytes=%d fault_received_bytes=%d failed_frame_complete=false write_calls=1 failed_attempt_rules=1 continuation_rules=1 continuation_model_sends=0 continuation_status=409 full_context_recovery_rules=1 full_context_recovery_frames=1 handshake_count=2 setup_rules=1", faultConn.written.Load(), limit)
			})
		}
	}
}

func (e *codexIdentityIsolationObserver) record(auth *cliproxyauth.Auth, opts core.Options) {
	e.mu.Lock()
	defer e.mu.Unlock()
	flag, _ := opts.Metadata[core.CrossAccountFailoverMetadataKey].(bool)
	caller, _ := opts.Metadata[core.CallerScopeMetadataKey].(string)
	e.attempts = append(e.attempts, codexIdentityIsolationAttempt{authID: auth.ID, failover: flag, caller: caller})
}

func TestCodexIdentityIsolationAccountOnlyReasoningOwner(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			internalcache.ClearCodexReasoningReplayCache()
			t.Cleanup(internalcache.ClearCodexReasoningReplayCache)
			encrypted := validCodexReasoningEncryptedContentForTestSeed(117)
			captures := make(chan []byte, 3)
			var sends, foreignRejections atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Error(errRead)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				captures <- body
				attempt := sends.Add(1)
				if r.Header.Get("Authorization") == "Bearer workspace-user-B" && bytes.Contains(body, []byte(encrypted)) {
					foreignRejections.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"foreign_history","message":"shared workspace does not authorize another user's reasoning"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if attempt == 1 {
					_, _ = io.WriteString(w, `data: {"type":"response.output_item.done","item":{"id":"rs_workspace_A","type":"reasoning","summary":[],"encrypted_content":"`+encrypted+`"},"output_index":0}`+"\n\n")
				}
				_, _ = io.WriteString(w, `data: {"type":"response.completed","response":{"id":"workspace-owner-response","status":"completed","output":[]}}`+"\n\n")
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = mode
			exec := NewCodexExecutor(cfg)
			authA := codexIdentityIntegrationAuth(server.URL)
			authA.ID = t.Name() + "/A"
			authA.Metadata["account_id"] = "shared-workspace"
			authA.Metadata["access_token"] = "workspace-user-A"
			delete(authA.Metadata, "chatgpt_user_id")
			authB := authA.Clone()
			authB.ID = t.Name() + "/B"
			authB.Metadata["access_token"] = "workspace-user-B"
			rotatedA := authA.Clone()
			rotatedA.Metadata["access_token"] = "workspace-user-A-rotated"
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","metadata":{"user_id":"{\"device_id\":\"shared-device\",\"account_uuid\":\"\",\"session_id\":\"account-only-owner-session\"}"},"messages":[{"role":"user","content":[{"type":"text","text":"continue"}]}]}`)}
			opts := core.Options{SourceFormat: sdktranslator.FormatClaude}
			if _, errFirst := exec.Execute(t.Context(), authA, req, opts); errFirst != nil {
				t.Fatal(errFirst)
			}
			_, errOther := exec.Execute(t.Context(), authB, req, opts)
			if _, errOwn := exec.Execute(t.Context(), rotatedA, req, opts); errOwn != nil {
				t.Fatal(errOwn)
			}
			first, other, own := <-captures, <-captures, <-captures
			foreign := bytes.Contains(other, []byte(encrypted))
			if bytes.Contains(first, []byte(encrypted)) || !bytes.Contains(own, []byte(encrypted)) || sends.Load() != 3 {
				t.Fatal("fixture failed to populate and replay the original credential's cache across token rotation")
			}
			t.Logf("mode=%s same_workspace=true known_user=false distinct_credentials=true model_sends=%d foreign_history=%t foreign_rejections=%d same_credential_rotated_replay=true", mode, sends.Load(), foreign, foreignRejections.Load())
			if mode == config.CodexConvergenceOff {
				if !foreign || errOther == nil || foreignRejections.Load() != 1 {
					t.Fatalf("off baseline changed: foreign=%t error=%v rejections=%d", foreign, errOther, foreignRejections.Load())
				}
				var status interface{ StatusCode() int }
				if !errors.As(errOther, &status) || status.StatusCode() != http.StatusBadRequest || ojson.Get(errOther.Error(), "error.code").String() != "foreign_history" {
					t.Fatalf("off rejection terminal=%v, want 400/foreign_history", errOther)
				}
			} else if foreign || errOther != nil || foreignRejections.Load() != 0 {
				t.Errorf("account-only subject authorized another credential's reasoning: foreign=%t error=%v rejections=%d", foreign, errOther, foreignRejections.Load())
			}
		})
	}
}

func TestCodexIdentityIsolationQueuedCreateLiveCredentialBoundary(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, change := range []string{"token", "account", "user", "credential_off"} {
			t.Run(string(mode)+"/"+change, func(t *testing.T) {
				var frames, handshakes atomic.Int32
				captured := make(chan []byte, 4)
				releaseSteers := make(chan struct{})
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(releaseSteers) }) }
				defer release()
				serverDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(serverDone)
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error(errUpgrade)
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close queued-create fixture: %v", errClose)
						}
					}()
					handshakes.Add(1)
					writeResponse := func(id string) bool {
						for _, kind := range []string{"response.created", "response.completed"} {
							if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":%q,"status":"completed","output":[]}}`, kind, id))); errWrite != nil {
								return false
							}
						}
						return true
					}
					for {
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							return
						}
						frame := frames.Add(1)
						captured <- bytes.Clone(body)
						switch frame {
						case 1:
							if !writeResponse("queue-r1") {
								return
							}
						case 3:
							// Two submitted steers hold the intervening create in the writer queue.
							// The test updates the live credential before either submission resolves.
							<-releaseSteers
							for _, id := range []string{"queue-s1", "queue-s2"} {
								payload := []byte(fmt.Sprintf(`{"type":"response.steer.failed","steer":{"id":%q,"previous_response_id":"queue-r1"}}`, id))
								if errWrite := conn.WriteMessage(websocket.TextMessage, payload); errWrite != nil {
									return
								}
							}
						case 4:
							if !writeResponse("queue-r2") {
								return
							}
						}
					}
				}))
				defer func() {
					release()
					server.Close()
				}()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.ResponseSteering = true
				cfg.Payload = codexIdentityIntegrationRules(mode, false)
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(server.URL)
				var live atomic.Pointer[cliproxyauth.Auth]
				live.Store(auth.Clone())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) {
					current := live.Load()
					return current, current != nil && current.ID == id
				})
				input := make(chan core.WebsocketInput)
				ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				raw := codexIdentityIntegrationPayload(t)
				beforeRules := helps.PayloadConfigEvaluationCount()
				result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
				if errExecute != nil {
					t.Fatal(errExecute)
				}
				readTerminal := func(id string) {
					t.Helper()
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
						if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" && ojson.GetBytes(chunk.Payload, "response.id").String() == id {
							return
						}
					}
					t.Fatalf("duplex closed before %s completed", id)
				}
				readTerminal("queue-r1")
				<-captured
				input <- core.WebsocketInput{Payload: []byte(`{"type":"response.steer","event_id":"queue-steer-1","previous_response_id":"queue-r1","input":"hold the queue"}`)}
				firstSteer := <-captured
				next := ojson.NewDoc(raw)
				_ = next.Set("type", "response.create")
				_ = next.Set("event_id", "queued-create")
				_ = next.Set("previous_response_id", "queue-r1")
				input <- core.WebsocketInput{Payload: next.Bytes()}
				input <- core.WebsocketInput{Payload: []byte(`{"type":"response.steer","event_id":"queue-steer-2","previous_response_id":"queue-r1","input":"prove queue acceptance"}`)}
				secondSteer := <-captured
				if ojson.GetBytes(firstSteer, "type").String() != "response.steer" || ojson.GetBytes(secondSteer, "event_id").String() != "queue-steer-2" {
					t.Fatalf("create was not queued between the two steers: first=%s second=%s", firstSteer, secondSteer)
				}
				changed := auth.Clone()
				switch change {
				case "token":
					changed.Metadata["access_token"] = "queued-token-rotated"
				case "account":
					changed.Metadata["account_id"] = "queued-account-B"
				case "user":
					changed.Metadata["chatgpt_user_id"] = "queued-user-B"
				case "credential_off":
					changed.Metadata[config.CodexConvergenceMetadataKey] = "off"
				}
				live.Store(changed)
				release()
				var terminalErr error
				completedQueued := false
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						terminalErr = chunk.Err
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" && ojson.GetBytes(chunk.Payload, "response.id").String() == "queue-r2" {
						completedQueued = true
						cancel()
					}
				}
				<-serverDone
				wantRejection := mode != config.CodexConvergenceOff && change != "token"
				wantFrames := int32(4)
				if wantRejection {
					wantFrames = 3
					if !core.IsUpstreamWebsocketReplayRequired(terminalErr) || completedQueued {
						t.Errorf("queued create after live change: err=%v completed=%t, want replay-required before send", terminalErr, completedQueued)
					}
				} else if terminalErr != nil || !completedQueued {
					t.Errorf("same binding/off queued create: err=%v completed=%t", terminalErr, completedQueued)
				}
				if frames.Load() != wantFrames || handshakes.Load() != 1 {
					t.Errorf("frames=%d handshakes=%d, want %d/1", frames.Load(), handshakes.Load(), wantFrames)
				}
				if rules := helps.PayloadConfigEvaluationCount() - beforeRules; rules != int64(wantFrames) {
					t.Errorf("finalizer evaluations=%d, want %d", rules, wantFrames)
				}
				t.Logf("mode=%s change=%s handshakes=%d creates=%d steers=2 finalizers=%d queued_completed=%t terminal_error=%v", mode, change, handshakes.Load(), frames.Load()-2, helps.PayloadConfigEvaluationCount()-beforeRules, completedQueued, terminalErr)
			})
		}
	}
}

func TestCodexIdentityIsolationSteerInterceptorLiveCredentialBoundary(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, change := range []string{"token", "account", "user", "credential_off"} {
			t.Run(string(mode)+"/"+change, func(t *testing.T) {
				var frames, handshakes atomic.Int32
				serverDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(serverDone)
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error(errUpgrade)
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close blocked-steer fixture: %v", errClose)
						}
					}()
					handshakes.Add(1)
					for {
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							return
						}
						frames.Add(1)
						if ojson.GetBytes(body, "type").String() == "response.steer" {
							if ojson.GetBytes(body, "audit").Raw != `["once"]` {
								t.Errorf("steer payload rules did not execute exactly once: %s", body)
							}
							if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.failed","steer":{"id":"blocked-steer","previous_response_id":"blocked-r1"}}`)); errWrite != nil {
								return
							}
							continue
						}
						for _, kind := range []string{"response.created", "response.completed"} {
							if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"blocked-r1","status":"completed","output":[]}}`, kind))); errWrite != nil {
								return
							}
						}
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.ResponseSteering = true
				cfg.Payload = codexIdentityIntegrationRules(mode, false)
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(server.URL)
				var live atomic.Pointer[cliproxyauth.Auth]
				live.Store(auth.Clone())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) {
					current := live.Load()
					return current, current != nil && current.ID == id
				})
				input := make(chan core.WebsocketInput)
				ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
				blocked, resume := make(chan struct{}), make(chan struct{})
				var blockOnce sync.Once
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				opts.RequestBeforeAuthInterceptor = func(interceptCtx context.Context, req core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
					if ojson.GetBytes(req.Body, "event_id").String() == "blocked-steer" {
						blockOnce.Do(func() { close(blocked) })
						select {
						case <-resume:
						case <-interceptCtx.Done():
						}
					}
					return core.RequestAfterAuthInterceptResponse{}
				}
				beforeRules := helps.PayloadConfigEvaluationCount()
				result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}, opts)
				if errExecute != nil {
					t.Fatal(errExecute)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
						break
					}
				}
				steer := ojson.NewDocString(`{"type":"response.steer","event_id":"blocked-steer","previous_response_id":"blocked-r1","input":"update after ingress check"}`)
				_ = steer.Set("client_metadata.session_id", codexIdentityOriginalUUID)
				input <- core.WebsocketInput{Payload: steer.Bytes()}
				<-blocked
				changed := auth.Clone()
				switch change {
				case "token":
					changed.Metadata["access_token"] = "blocked-token-rotated"
				case "account":
					changed.Metadata["account_id"] = "blocked-account-B"
				case "user":
					changed.Metadata["chatgpt_user_id"] = "blocked-user-B"
				case "credential_off":
					changed.Metadata[config.CodexConvergenceMetadataKey] = "off"
				}
				live.Store(changed)
				close(resume)
				var terminalErr error
				upstreamAcknowledged := false
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						terminalErr = chunk.Err
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "error" {
						terminalErr = fmt.Errorf("unexpected local steer rejection: %s", chunk.Payload)
						cancel()
					}
					if ojson.GetBytes(chunk.Payload, "type").String() == "response.steer.failed" {
						upstreamAcknowledged = true
						cancel()
					}
				}
				<-serverDone
				wantRejection := mode != config.CodexConvergenceOff && change != "token"
				wantFrames := int32(2)
				if wantRejection {
					wantFrames = 1
					if !core.IsUpstreamWebsocketReplayRequired(terminalErr) || upstreamAcknowledged {
						t.Errorf("blocked steer after live change: err=%v acknowledged=%t, want replay-required before send", terminalErr, upstreamAcknowledged)
					}
				} else if terminalErr != nil || !upstreamAcknowledged {
					t.Errorf("same binding/off blocked steer: err=%v acknowledged=%t", terminalErr, upstreamAcknowledged)
				}
				if frames.Load() != wantFrames || handshakes.Load() != 1 {
					t.Errorf("frames=%d handshakes=%d, want %d/1", frames.Load(), handshakes.Load(), wantFrames)
				}
				if rules := helps.PayloadConfigEvaluationCount() - beforeRules; rules != 2 {
					t.Errorf("finalizer evaluations=%d, want one per prepared create and steer", rules)
				}
				t.Logf("mode=%s change=%s handshakes=%d creates=1 steers=%d finalizers=%d upstream_acknowledged=%t terminal_error=%v", mode, change, handshakes.Load(), frames.Load()-1, helps.PayloadConfigEvaluationCount()-beforeRules, upstreamAcknowledged, terminalErr)
			})
		}
	}
}

func TestCodexIdentityIsolationPublicWebsocketDuplicateInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, spelling := range []struct{ name, key string }{{"exact", `"input"`}, {"case", `"INPUT"`}, {"escaped", `"i\u006eput"`}} {
			t.Run(string(mode)+"/"+spelling.name, func(t *testing.T) {
				var sends atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sends.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"duplicate_response\",\"status\":\"completed\",\"output\":[]}}\n\n")
				}))
				defer upstream.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
				manager.SetConfig(cfg)
				manager.SetRetryConfig(0, 0, 1)
				manager.RegisterExecutor(NewCodexExecutor(cfg))
				auth := codexIdentityIntegrationAuth(upstream.URL)
				auth.ID = t.Name()
				codexIdentityIsolationRegister(t, manager, auth, "identity-duplicate-model")
				handler := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
				router := gin.New()
				router.Use(func(c *gin.Context) {
					if c.GetHeader("Authorization") != "Bearer duplicate-fixture-caller" {
						c.AbortWithStatus(http.StatusUnauthorized)
						return
					}
					c.Set("userApiKey", "duplicate-fixture-caller")
					c.Next()
				})
				router.GET("/v1/responses", handler.ResponsesWebsocket)
				gateway := httptest.NewServer(router)
				defer gateway.Close()
				conn, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+"/v1/responses", http.Header{"Authorization": []string{"Bearer duplicate-fixture-caller"}, "Session-Id": []string{t.Name()}})
				if errDial != nil {
					t.Fatal(errDial)
				}
				defer func() {
					if errClose := conn.Close(); errClose != nil {
						t.Logf("close duplicate input fixture: %v", errClose)
					}
				}()
				payload := []byte(fmt.Sprintf(`{"type":"response.create","model":"identity-duplicate-model","input":[{"role":"user","content":"first"}],%s:[{"role":"user","content":"second"}]}`, spelling.key))
				if errWrite := conn.WriteMessage(websocket.TextMessage, payload); errWrite != nil {
					t.Fatal(errWrite)
				}
				for {
					_, terminal, errRead := conn.ReadMessage()
					if errRead != nil {
						t.Fatal(errRead)
					}
					event := ojson.GetBytes(terminal, "type").String()
					if event != "error" && event != "response.completed" && event != "response.failed" {
						continue
					}
					if mode != config.CodexConvergenceOff {
						if event != "error" || ojson.GetBytes(terminal, "status").Int() != http.StatusBadRequest || sends.Load() != 0 {
							t.Fatalf("ambiguous device input must reject before upstream send: terminal=%s sends=%d", terminal, sends.Load())
						}
					} else if event != "response.completed" || sends.Load() != 1 {
						t.Fatalf("off duplicate input behavior changed: terminal=%s sends=%d", terminal, sends.Load())
					}
					t.Logf("mode=%s duplicate=%s model_sends=%d terminal=%s", mode, spelling.name, sends.Load(), terminal)
					break
				}
			})
		}
	}
}

func TestCodexIdentityIsolationPublicWebsocketToolCache(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, boundary := range []string{"same_owner_control", "different_session_control", "different_caller", "different_account", "different_caller_and_account", "same_workspace_unknown_users"} {
			t.Run(string(mode)+"/"+boundary, func(t *testing.T) {
				captures := make(chan codexIdentityIntegrationCapture, 4)
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					captures <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone()}
					if boundary == "same_workspace_unknown_users" && r.Header.Get("Authorization") == "Bearer oauth-fixture-B" && bytes.Contains(body, []byte("PRIVATE_RESULT_FROM_A")) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"foreign_history","message":"shared workspace does not authorize another user's tool output"}}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"cache_response\",\"status\":\"completed\",\"output\":[]}}\n\n")
				}))
				defer upstream.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
				manager.SetConfig(cfg)
				manager.SetRetryConfig(0, 0, 1)
				observer := &codexIdentityIsolationObserver{ProviderExecutor: NewCodexExecutor(cfg)}
				manager.RegisterExecutor(observer)
				modelA, modelB := "identity-cache-A", "identity-cache-B"
				authA := codexIdentityIntegrationAuth(upstream.URL)
				authA.ID = t.Name() + "/A"
				unknownUsers := boundary == "same_workspace_unknown_users"
				if unknownUsers {
					authA.Metadata["account_id"] = "shared-workspace"
					delete(authA.Metadata, "chatgpt_user_id")
				}
				separateCredential := strings.Contains(boundary, "account") || unknownUsers
				if separateCredential {
					codexIdentityIsolationRegister(t, manager, authA, modelA)
					authB := authA.Clone()
					authB.ID = t.Name() + "/B"
					if !unknownUsers {
						authB.Metadata["account_id"] = "account-B"
					}
					authB.Metadata["access_token"] = "oauth-fixture-B"
					codexIdentityIsolationRegister(t, manager, authB, modelB)
				} else {
					codexIdentityIsolationRegister(t, manager, authA, modelA, modelB)
				}
				handler := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
				router := gin.New()
				router.Use(func(c *gin.Context) {
					key := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
					if key != "fixture-caller-A" && key != "fixture-caller-B" {
						c.AbortWithStatus(http.StatusUnauthorized)
						return
					}
					c.Set("userApiKey", key)
					c.Next()
				})
				router.GET("/v1/responses", handler.ResponsesWebsocket)
				gateway := httptest.NewServer(router)
				defer gateway.Close()
				clientHeaders := http.Header{"Authorization": []string{"Bearer fixture-caller-A"}, "Session-Id": []string{t.Name()}}
				dial := func(headers http.Header) *websocket.Conn {
					t.Helper()
					conn, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+"/v1/responses", headers)
					if errDial != nil {
						t.Fatal(errDial)
					}
					return conn
				}
				connA := dial(clientHeaders)
				defer func() {
					if errClose := connA.Close(); errClose != nil {
						t.Logf("close caller A: %v", errClose)
					}
				}()
				otherHeaders := clientHeaders.Clone()
				separateCaller := strings.Contains(boundary, "caller")
				if separateCaller {
					otherHeaders.Set("Authorization", "Bearer fixture-caller-B")
				}
				if boundary == "different_session_control" {
					otherHeaders.Set("Session-Id", t.Name()+"/separate")
				}
				connB := dial(otherHeaders)
				defer func() {
					if errClose := connB.Close(); errClose != nil {
						t.Logf("close caller B: %v", errClose)
					}
				}()
				complete := func(conn *websocket.Conn, payload []byte) string {
					t.Helper()
					if errWrite := conn.WriteMessage(websocket.TextMessage, payload); errWrite != nil {
						t.Fatal(errWrite)
					}
					for {
						_, response, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Fatal(errRead)
						}
						switch ojson.GetBytes(response, "type").String() {
						case "response.completed":
							return "completed"
						case "error", "response.failed":
							if unknownUsers {
								if ojson.GetBytes(response, "status").Int() != http.StatusBadRequest || ojson.GetBytes(response, "error.code").String() != "foreign_history" {
									t.Fatalf("workspace rejection terminal=%s, want 400/foreign_history", response)
								}
								t.Log("workspace rejection terminal: status=400 code=foreign_history")
								return "rejected"
							}
							t.Fatalf("public websocket rejected fixture: %s", response)
						}
					}
				}
				complete(connA, []byte(fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"type":"function_call","call_id":"shared-call","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"shared-call","output":"PRIVATE_RESULT_FROM_A"}]}`, modelA)))
				first := <-captures
				if !bytes.Contains(first.body, []byte("PRIVATE_RESULT_FROM_A")) {
					t.Fatal("cache population input never reached its owner")
				}
				// Processing another request proves the first successful turn committed its cache.
				complete(connA, []byte(fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"role":"user","content":"commit barrier"}]}`, modelA)))
				<-captures
				otherTerminal := complete(connB, []byte(fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"type":"function_call","call_id":"shared-call","name":"lookup","arguments":"{}"}]}`, modelB)))
				second := <-captures
				if mode != config.CodexConvergenceOff {
					// No request ID was supplied, so aliases must not synthesize one.
					firstSession, secondSession := first.headers.Get("Session-Id"), second.headers.Get("Session-Id")
					if firstSession == "" || secondSession == "" || first.headers.Get("X-Client-Request-Id") != "" || second.headers.Get("X-Client-Request-Id") != "" {
						t.Fatal("enabled alias invented an absent request ID or lost the client session")
					}
					wantSame := (!separateCredential || unknownUsers) && boundary != "different_session_control"
					if (firstSession == secondSession) != wantSame {
						t.Fatal("client sessions or account scopes were incorrectly merged")
					}
				}
				observer.mu.Lock()
				attempts := append([]codexIdentityIsolationAttempt(nil), observer.attempts...)
				observer.mu.Unlock()
				if len(attempts) != 3 || (attempts[0].authID != attempts[2].authID) != separateCredential || (attempts[0].caller != attempts[2].caller) != separateCaller {
					t.Fatalf("fixture did not establish intended account/caller separation: %+v", attempts)
				}
				leaked := bytes.Contains(second.body, []byte("PRIVATE_RESULT_FROM_A"))
				t.Logf("mode=%s boundary=%s separate_credential=%t separate_caller=%t foreign_cached_output=%t A_account=%s B_account=%s terminal=%s", mode, boundary, separateCredential, separateCaller, leaked, first.headers.Get("Chatgpt-Account-Id"), second.headers.Get("Chatgpt-Account-Id"), otherTerminal)
				t.Logf("public_B_input=%s", ojson.GetBytes(second.body, "input").Raw)
				wantShared := boundary != "different_session_control"
				if mode != config.CodexConvergenceOff {
					wantShared = boundary == "same_owner_control"
				}
				if leaked != wantShared {
					t.Errorf("cached output crossed an isolation boundary: observed=%t expected=%t", leaked, wantShared)
				}
				if unknownUsers {
					wantTerminal := "completed"
					if mode == config.CodexConvergenceOff {
						wantTerminal = "rejected"
					}
					if otherTerminal != wantTerminal {
						t.Errorf("account-only credential terminal=%s, want %s", otherTerminal, wantTerminal)
					}
					if otherTerminal != "completed" {
						return
					}
				}
				// The next create rebuilds history from this connection's saved request.
				continuedTerminal := complete(connB, []byte(`{"type":"response.create","input":[{"role":"user","content":"B continuation after scoped repair"}]}`))
				continued := <-captures
				continuedLeak := bytes.Contains(continued.body, []byte("PRIVATE_RESULT_FROM_A"))
				if continuedLeak != wantShared {
					t.Errorf("next fallback turn restored legacy history: observed=%t expected=%t input=%s", continuedLeak, wantShared, ojson.GetBytes(continued.body, "input").Raw)
				}
				if continuedTerminal != "completed" {
					t.Errorf("continued scoped request terminal=%s", continuedTerminal)
				}
				t.Logf("public_B_continuation_input=%s", ojson.GetBytes(continued.body, "input").Raw)
			})
		}
	}
}

func (e *codexIdentityIsolationObserver) Execute(ctx context.Context, auth *cliproxyauth.Auth, req core.Request, opts core.Options) (core.Response, error) {
	e.record(auth, opts)
	return e.ProviderExecutor.Execute(ctx, auth, req, opts)
}

func (e *codexIdentityIsolationObserver) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req core.Request, opts core.Options) (*core.StreamResult, error) {
	e.record(auth, opts)
	return e.ProviderExecutor.ExecuteStream(ctx, auth, req, opts)
}

func (e *codexIdentityIsolationObserver) Refresh(ctx context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	if e.refresh != nil {
		return e.refresh(ctx, auth)
	}
	return e.ProviderExecutor.Refresh(ctx, auth)
}

func TestCodexIdentityIsolationSameCredentialRefreshKeepsHistory(t *testing.T) {
	codexIdentityIsolationRefreshHistory(t, "token_only")
}

func TestCodexIdentityIsolationSubjectChangingRefreshHistory(t *testing.T) {
	codexIdentityIsolationRefreshHistory(t, "account")
}

func TestCodexIdentityIsolationSubjectChangingRefreshWithoutHistory(t *testing.T) {
	codexIdentityIsolationRefreshHistory(t, "account_no_history")
}

func TestCodexIdentityIsolationRefreshClaimsAndUser(t *testing.T) {
	for _, mutation := range []string{"user", "claims_user", "claims_same_user"} {
		t.Run(mutation, func(t *testing.T) { codexIdentityIsolationRefreshHistory(t, mutation) })
	}
}

func TestCodexIdentityIsolationRefreshMetadataAliases(t *testing.T) {
	for _, mutation := range []string{"account_alias", "user_alias", "aliases_equivalent"} {
		t.Run(mutation, func(t *testing.T) { codexIdentityIsolationRefreshHistory(t, mutation) })
	}
}

func codexIdentityIsolationRefreshHistory(t *testing.T, mutation string) {
	t.Helper()
	changedSubject := mutation != "token_only" && mutation != "claims_same_user" && mutation != "aliases_equivalent"
	withHistory := mutation != "account_no_history"
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, path := range []string{"http", "http_stream", "compact", "ws", "ws_stream"} {
			t.Run(string(mode)+"/"+path, func(t *testing.T) {
				encrypted := validCodexReasoningEncryptedContentForTestSeed(169)
				refreshedToken := "refreshed-same-account"
				if strings.HasPrefix(mutation, "claims_") {
					user := "user-A"
					if mutation == "claims_user" {
						user = "user-B"
					}
					claims := []byte(fmt.Sprintf(`{"https://api.openai.com/auth":{"chatgpt_account_id":"account-A","chatgpt_user_id":%q}}`, user))
					refreshedToken = "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".local"
				}
				captured := make(chan codexIdentityIntegrationCapture, 2)
				var requests, refreshes atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.Header.Get("Authorization") != "Bearer "+refreshedToken {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = io.WriteString(w, `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"invalid or expired token"}}`)
						return
					}
					if strings.HasPrefix(path, "ws") {
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close refresh fixture websocket: %v", errClose)
							}
						}()
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- codexIdentityIntegrationCapture{headers: r.Header.Clone(), body: bytes.Clone(body)}
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"same_owner_response","status":"completed","output":[]}}`)); errWrite != nil {
							t.Error(errWrite)
						}
						return
					}
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						return
					}
					captured <- codexIdentityIntegrationCapture{headers: r.Header.Clone(), body: body}
					if path == "compact" {
						_, _ = io.WriteString(w, `{"id":"same_owner_response","object":"response.compaction","output":[]}`)
					} else {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"same_owner_response\",\"status\":\"completed\",\"output\":[]}}\n\n")
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				var provider cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if strings.HasPrefix(path, "ws") {
					wsExec := NewCodexWebsocketsExecutor(cfg)
					wsExec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					provider = wsExec
				}
				observer := &codexIdentityIsolationObserver{ProviderExecutor: provider}
				observer.refresh = func(_ context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
					refreshes.Add(1)
					updated := auth.Clone()
					updated.Metadata["access_token"] = refreshedToken
					updated.Metadata["refresh_token"] = "rotated-same-grant"
					if mutation == "account" || mutation == "account_no_history" {
						updated.Metadata["account_id"] = "account-B"
					} else if mutation == "user" {
						updated.Metadata["chatgpt_user_id"] = "user-B"
					} else if mutation == "account_alias" {
						updated.Metadata["accountId"] = "account-B"
					} else if mutation == "user_alias" {
						updated.Metadata["chatgptUserId"] = "user-B"
					} else if mutation == "aliases_equivalent" {
						updated.Metadata["account_id"] = " account-A "
						updated.Metadata["chatgpt_user_id"] = " user-A "
						delete(updated.Metadata, "accountId")
						delete(updated.Metadata, "chatgptUserId")
					}
					updated.RejectedAccessToken = ""
					return updated, nil
				}
				manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
				manager.SetConfig(cfg)
				manager.SetRetryConfig(0, 0, 1)
				manager.RegisterExecutor(observer)
				auth := codexIdentityIntegrationAuth(server.URL)
				auth.ID = t.Name()
				auth.Metadata["refresh_token"] = "same-account-grant"
				if mutation == "account_alias" || mutation == "user_alias" || mutation == "aliases_equivalent" {
					auth.Metadata["accountId"] = "account-A"
					auth.Metadata["chatgptUserId"] = "user-A"
					delete(auth.Metadata, "account_id")
					delete(auth.Metadata, "chatgpt_user_id")
				}
				codexIdentityIsolationRegister(t, manager, auth, "gpt-5.4")
				raw := []byte(`{"model":"gpt-5.4","previous_response_id":"same_owner_parent","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `","summary":[]},{"role":"user","content":"same owner continuation"}]}`)
				if !withHistory {
					raw = []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"new independent turn"}],"client_metadata":{"x-codex-installation-id":"client-install"}}`)
				}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
				if path == "compact" {
					opts.Alt = "responses/compact"
				}
				var output []byte
				var executionError error
				if strings.HasSuffix(path, "stream") {
					result, errStream := manager.ExecuteStream(t.Context(), []string{"codex"}, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
					executionError = errStream
					if result != nil {
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								executionError = chunk.Err
							}
							output = append(output, chunk.Payload...)
						}
					}
				} else {
					result, errExecute := manager.Execute(t.Context(), []string{"codex"}, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
					executionError = errExecute
					output = result.Payload
				}
				observer.mu.Lock()
				attempts := append([]codexIdentityIsolationAttempt(nil), observer.attempts...)
				observer.mu.Unlock()
				if len(attempts) != 2 || attempts[0].authID != attempts[1].authID || attempts[0].failover || (!changedSubject && attempts[1].failover) || refreshes.Load() != 1 {
					t.Fatalf("same-credential refresh lifecycle mismatch: attempts=%+v refreshes=%d requests=%d", attempts, refreshes.Load(), requests.Load())
				}
				if withHistory && changedSubject && mode == config.CodexConvergenceDevice && executionError == nil {
					t.Fatal("subject-changing refresh sent credential-bound history instead of requiring complete input")
				}
				if executionError != nil {
					var scoped interface{ IsRequestScoped() bool }
					var status interface{ StatusCode() int }
					if !withHistory || !changedSubject || mode == config.CodexConvergenceOff || !errors.As(executionError, &scoped) || !scoped.IsRequestScoped() || !errors.As(executionError, &status) || status.StatusCode() != http.StatusBadRequest || requests.Load() != 1 || len(captured) != 0 {
						t.Fatalf("unexpected refresh terminal: error=%v requests=%d captured=%d", executionError, requests.Load(), len(captured))
					}
					t.Logf("mode=%s path=%s mutation=%s changed_subject=true refresh_method_calls=1 oauth_refresh_network_calls=0 model_or_handshake_requests=1 new_subject_requests=0 client_terminal=local_400", mode, path, mutation)
					return
				}
				if requests.Load() != 2 || len(captured) != 1 {
					t.Fatalf("successful refresh request count mismatch: requests=%d captured=%d", requests.Load(), len(captured))
				}
				wire := <-captured
				wantReasoning := withHistory && (!changedSubject || mode == config.CodexConvergenceOff)
				if bytes.Contains(wire.body, []byte(encrypted)) != wantReasoning || !bytes.Contains(output, []byte("same_owner_response")) {
					t.Errorf("refresh history ownership mismatch: mutation=%s changed_subject=%t reasoning_present=%t account=%s failover=%t", mutation, changedSubject, bytes.Contains(wire.body, []byte(encrypted)), wire.headers.Get("Chatgpt-Account-Id"), attempts[1].failover)
				}
				wantPointer := wantReasoning && (path == "compact" || strings.HasPrefix(path, "ws"))
				if mode != config.CodexConvergenceOff && path == "ws" {
					// Reference Execute removes the pointer; its public native WS
					// ExecuteStream path retains it. Refresh does not change either rule.
					wantPointer = false
				}
				if got := ojson.GetBytes(wire.body, "previous_response_id").String(); (got == "same_owner_parent") != wantPointer {
					t.Errorf("same-credential refresh altered the existing pointer path contract: %q", got)
				}
				if !withHistory {
					wantInstallation := "client-install"
					if mode != config.CodexConvergenceOff {
						// Independent reference vector for account-B with the unchanged user-A.
						wantInstallation = "57348c0e-1b2e-4a63-9b0a-c8d7367fe80e"
					}
					if got := ojson.GetBytes(wire.body, "client_metadata.x-codex-installation-id").String(); got != wantInstallation || wire.headers.Get("Chatgpt-Account-Id") != "account-B" {
						t.Errorf("new independent turn did not use the refreshed B snapshot: installation=%q account=%q", got, wire.headers.Get("Chatgpt-Account-Id"))
					}
				}
				t.Logf("mode=%s path=%s mutation=%s changed_subject=%t refresh_method_calls=1 oauth_refresh_network_calls=0 model_or_handshake_requests=2 failover=%t reasoning_preserved=%t", mode, path, mutation, changedSubject, attempts[1].failover, bytes.Contains(wire.body, []byte(encrypted)))
			})
		}
	}
}

func codexIdentityIsolationRegister(t *testing.T, manager *cliproxyauth.Manager, auth *cliproxyauth.Auth, models ...string) {
	t.Helper()
	auth.Status = cliproxyauth.StatusActive
	if _, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), auth); errRegister != nil {
		t.Fatal(errRegister)
	}
	infos := make([]*registry.ModelInfo, 0, len(models))
	for _, model := range models {
		infos = append(infos, &registry.ModelInfo{ID: model})
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, infos)
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
}

func TestCodexIdentityIsolationAmbiguousHistoryBoundary(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, boundary := range []bool{false, true} {
			for _, field := range []string{"input", "previous_response_id"} {
				for _, spelling := range []string{"exact", "case", "escaped"} {
					for _, source := range []string{"payload", "original"} {
						t.Run(fmt.Sprintf("%s/failover_%t/%s/%s/%s", mode, boundary, field, spelling, source), func(t *testing.T) {
							key := `"` + field + `"`
							switch spelling {
							case "case":
								key = `"` + strings.ToUpper(field) + `"`
							case "escaped":
								key = `"\u` + fmt.Sprintf("%04x", field[0]) + field[1:] + `"`
							}
							value := `[]`
							if field == "previous_response_id" {
								value = `""`
							}
							duplicate := []byte(fmt.Sprintf(`{"%s":%s,%s:%s}`, field, value, key, value))
							req := core.Request{Payload: []byte(`{"input":[]}`)}
							opts := core.Options{OriginalRequest: []byte(`{"input":[]}`), Metadata: map[string]any{core.CrossAccountFailoverMetadataKey: boundary}}
							if source == "payload" {
								req.Payload = duplicate
							} else {
								opts.OriginalRequest = duplicate
							}
							cfg := codexIdentityIntegrationConfig()
							cfg.Codex.IdentityConvergence.Mode = mode
							errHistory := helps.ApplyCodexIdentityHistoryBoundaryDoc(t.Context(), cfg, codexIdentityIntegrationAuth(""), false, req, opts, ojson.NewDocString(`{"input":[]}`))
							if mode != config.CodexConvergenceOff && boundary {
								var scoped interface{ IsRequestScoped() bool }
								var status interface{ StatusCode() int }
								if !errors.As(errHistory, &scoped) || !scoped.IsRequestScoped() || !errors.As(errHistory, &status) || status.StatusCode() != http.StatusBadRequest {
									t.Fatalf("ambiguous boundary was not rejected: %s err=%v", duplicate, errHistory)
								}
							} else if errHistory != nil {
								t.Fatalf("ordinary/off request acquired a new history rejection: %v", errHistory)
							}
						})
					}
				}
			}
		}
	}
}

func TestCodexIdentityIsolationAmbiguousHistoryManager(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, boundary := range []string{"initial", "credential_failover", "subject_refresh"} {
			for _, path := range []string{"http", "http_stream", "compact"} {
				for _, duplicate := range []string{`"input":[],"i\u006eput":[]`, `"previous_response_id":"","PREVIOUS_RESPONSE_ID":"","input":[]`} {
					name := "input"
					if strings.HasPrefix(duplicate, `"previous`) {
						name = "previous"
					}
					t.Run(fmt.Sprintf("%s/%s/%s/%s", mode, boundary, path, name), func(t *testing.T) {
						var sends, sendsB, refreshes atomic.Int32
						upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							sends.Add(1)
							account := r.Header.Get("Chatgpt-Account-Id")
							if account == "account-B" {
								sendsB.Add(1)
							}
							if account == "account-A" && boundary != "initial" {
								if boundary == "subject_refresh" {
									w.WriteHeader(http.StatusUnauthorized)
									_, _ = io.WriteString(w, `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"invalid or expired token"}}`)
								} else {
									w.WriteHeader(http.StatusTooManyRequests)
									_, _ = io.WriteString(w, `{"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"quota exhausted"}}`)
								}
								return
							}
							if path == "compact" {
								_, _ = io.WriteString(w, `{"id":"duplicate_history_ok","output":[]}`)
							} else {
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"duplicate_history_ok\",\"status\":\"completed\",\"output\":[]}}\n\n")
							}
						}))
						defer upstream.Close()
						cfg := codexIdentityIntegrationConfig()
						cfg.Codex.IdentityConvergence.Mode = mode
						manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
						manager.SetConfig(cfg)
						manager.SetRetryConfig(0, 0, 2)
						observer := &codexIdentityIsolationObserver{ProviderExecutor: NewCodexExecutor(cfg)}
						observer.refresh = func(_ context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
							refreshes.Add(1)
							updated := auth.Clone()
							updated.Metadata["account_id"] = "account-B"
							updated.Metadata["access_token"] = "fixture-B-refreshed"
							updated.RejectedAccessToken = ""
							return updated, nil
						}
						manager.RegisterExecutor(observer)
						authA := codexIdentityIntegrationAuth(upstream.URL)
						authA.ID = t.Name() + "/A"
						authA.Metadata["refresh_token"] = "fixture-refresh"
						authA.Attributes["priority"] = "2"
						codexIdentityIsolationRegister(t, manager, authA, "gpt-5.4")
						if boundary == "credential_failover" {
							authB := authA.Clone()
							authB.ID = t.Name() + "/B"
							authB.Metadata["account_id"] = "account-B"
							authB.Metadata["access_token"] = "fixture-B"
							authB.Attributes["priority"] = "1"
							codexIdentityIsolationRegister(t, manager, authB, "gpt-5.4")
						}
						raw := []byte(`{"model":"gpt-5.4",` + duplicate + `}`)
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: raw}
						if path == "compact" {
							opts.Alt = "responses/compact"
						}
						var output []byte
						var terminal error
						if path == "http_stream" {
							result, errStream := manager.ExecuteStream(t.Context(), []string{"codex"}, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
							terminal = errStream
							if result != nil {
								for chunk := range result.Chunks {
									if chunk.Err != nil {
										terminal = chunk.Err
									}
									output = append(output, chunk.Payload...)
								}
							}
						} else {
							result, errExecute := manager.Execute(t.Context(), []string{"codex"}, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
							terminal, output = errExecute, result.Payload
						}
						// Enabled convergence rejects decoded duplicate input keys before any
						// model attempt. Case-distinct previous IDs still use the history guard.
						earlyDuplicateRejection := mode != config.CodexConvergenceOff && name == "input"
						if earlyDuplicateRejection || mode != config.CodexConvergenceOff && boundary != "initial" {
							var scoped interface{ IsRequestScoped() bool }
							var status interface{ StatusCode() int }
							wantSends := int32(1)
							if earlyDuplicateRejection {
								wantSends = 0
							}
							if !errors.As(terminal, &scoped) || !scoped.IsRequestScoped() || !errors.As(terminal, &status) || status.StatusCode() != http.StatusBadRequest || sends.Load() != wantSends || sendsB.Load() != 0 {
								t.Fatalf("ambiguous history crossed boundary: terminal=%v sends=%d B=%d", terminal, sends.Load(), sendsB.Load())
							}
						} else {
							wantSends := int32(1)
							if boundary != "initial" {
								wantSends = 2
								if sendsB.Load() != 1 {
									t.Errorf("off boundary did not send B: %d", sendsB.Load())
								}
							}
							if terminal != nil || sends.Load() != wantSends || !bytes.Contains(output, []byte("duplicate_history_ok")) {
								t.Fatalf("ordinary/off duplicate behavior changed: terminal=%v sends=%d output=%s", terminal, sends.Load(), output)
							}
						}
						wantRefresh := int32(0)
						if boundary == "subject_refresh" && !earlyDuplicateRejection {
							wantRefresh = 1
						}
						if refreshes.Load() != wantRefresh {
							t.Errorf("refresh methods=%d want=%d", refreshes.Load(), wantRefresh)
						}
						t.Logf("boundary=%s mode=%s model_sends=%d B_sends=%d refresh_method_calls=%d refresh_network_sends=0 terminal=%v", boundary, mode, sends.Load(), sendsB.Load(), refreshes.Load(), terminal)
					})
				}
			}
		}
	}
}

func TestCodexIdentityIsolationOriginalHistoryFailover(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, testPath := range []string{"http", "http_stream", "compact", "ws", "ws_stream", "compact_full", "ws_full", "ws_stream_full"} {
			t.Run(string(mode)+"/"+testPath, func(t *testing.T) {
				path := strings.TrimSuffix(testPath, "_full")
				withPointer := path == testPath
				encrypted := validCodexReasoningEncryptedContentForTestSeed(151)
				captures := make(chan codexIdentityIntegrationCapture, 3)
				var accountBRequests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					account := r.Header.Get("Chatgpt-Account-Id")
					if account == "account-B" {
						accountBRequests.Add(1)
					}
					if strings.HasPrefix(path, "ws") {
						if account == "account-A" {
							w.WriteHeader(http.StatusTooManyRequests)
							_, _ = io.WriteString(w, `{"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"fixture account A quota exhausted"}}`)
							return
						}
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close fixture websocket: %v", errClose)
							}
						}()
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captures <- codexIdentityIntegrationCapture{headers: r.Header.Clone(), body: bytes.Clone(body), path: r.URL.Path}
						response := `{"type":"response.completed","response":{"id":"owned_B","status":"completed","output":[]}}`
						if bytes.Contains(body, []byte(encrypted)) || ojson.GetBytes(body, "previous_response_id").String() == "owned_A" {
							response = `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"foreign_history","message":"fixture rejected account A history on account B"}}`
						}
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(response)); errWrite != nil {
							t.Error(errWrite)
						}
						return
					}
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					captures <- codexIdentityIntegrationCapture{headers: r.Header.Clone(), body: bytes.Clone(body), path: r.URL.Path}
					if account == "account-A" {
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, `{"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"fixture account A quota exhausted"}}`)
						return
					}
					if bytes.Contains(body, []byte(encrypted)) || ojson.GetBytes(body, "previous_response_id").String() == "owned_A" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"foreign_history","message":"fixture rejected account A history on account B"}}`)
						return
					}
					if path == "compact" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"owned_B","object":"response.compaction","output":[]}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"owned_B\",\"status\":\"completed\",\"output\":[]}}\n\n")
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				manager := cliproxyauth.NewManager(nil, &cliproxyauth.FillFirstSelector{}, nil)
				manager.SetConfig(cfg)
				manager.SetRetryConfig(0, 0, 2)
				var provider cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if strings.HasPrefix(path, "ws") {
					wsExec := NewCodexWebsocketsExecutor(cfg)
					wsExec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					provider = wsExec
				}
				observer := &codexIdentityIsolationObserver{ProviderExecutor: provider}
				manager.RegisterExecutor(observer)
				for index, account := range []string{"account-A", "account-B"} {
					auth := codexIdentityIntegrationAuth(server.URL)
					auth.ID = fmt.Sprintf("%s/%d", t.Name(), index)
					auth.Metadata["account_id"] = account
					auth.Metadata["access_token"] = "fixture-" + account
					auth.Attributes["priority"] = fmt.Sprint(2 - index)
					codexIdentityIsolationRegister(t, manager, auth, "gpt-5.4")
				}
				doc := ojson.NewDocString(`{"model":"gpt-5.4","previous_response_id":"owned_A","input":[{"type":"reasoning","encrypted_content":"` + encrypted + `","summary":[]},{"role":"user","content":"continue without crossing history owners"},{"type":"function_call","call_id":"owned-client-tool","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"owned-client-tool","output":"ordinary client tool result"}]}`)
				if !withPointer {
					if errDelete := doc.Delete("previous_response_id"); errDelete != nil {
						t.Fatal(errDelete)
					}
				}
				raw := doc.Bytes()
				req := core.Request{Model: "gpt-5.4", Payload: raw}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: raw}
				if path == "compact" {
					opts.Alt = "responses/compact"
				}
				var terminalErr error
				if strings.HasSuffix(path, "stream") {
					var result *core.StreamResult
					result, terminalErr = manager.ExecuteStream(t.Context(), []string{"codex"}, req, opts)
					if result != nil {
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								terminalErr = chunk.Err
							}
						}
					}
				} else {
					_, terminalErr = manager.Execute(t.Context(), []string{"codex"}, req, opts)
				}
				observer.mu.Lock()
				attempts := append([]codexIdentityIsolationAttempt(nil), observer.attempts...)
				observer.mu.Unlock()
				if len(attempts) != 2 || attempts[0].failover || !attempts[1].failover {
					t.Fatalf("fixture did not execute bounded A→B failover: attempts=%+v terminal=%v", attempts, terminalErr)
				}
				var target codexIdentityIntegrationCapture
				for len(captures) > 0 {
					candidate := <-captures
					if candidate.headers.Get("Chatgpt-Account-Id") == "account-B" {
						target = candidate
					}
				}
				expectLocalRejection := mode != config.CodexConvergenceOff && withPointer && (path == "compact" || strings.HasPrefix(path, "ws"))
				if expectLocalRejection {
					var scoped interface{ IsRequestScoped() bool }
					var status interface{ StatusCode() int }
					if !errors.As(terminalErr, &scoped) || !scoped.IsRequestScoped() || !errors.As(terminalErr, &status) || status.StatusCode() != http.StatusBadRequest || accountBRequests.Load() != 0 || len(target.body) != 0 {
						t.Errorf("pointer failover must reject locally before B network: B_requests=%d B_body=%d terminal=%v", accountBRequests.Load(), len(target.body), terminalErr)
					}
					t.Logf("mode=%s path=%s contract=expected_rejection B_requests=%d terminal=%v", mode, testPath, accountBRequests.Load(), terminalErr)
					return
				}
				if len(target.body) == 0 {
					t.Fatalf("account B did not receive a request: %v", terminalErr)
				}
				foreignReasoning := bytes.Contains(target.body, []byte(encrypted))
				foreignPrevious := ojson.GetBytes(target.body, "previous_response_id").String() == "owned_A"
				t.Logf("mode=%s path=%s attempts=%d cross_account_flag=true B_encrypted=%t B_previous=%t terminal=%v", mode, testPath, len(attempts), foreignReasoning, foreignPrevious, terminalErr)
				t.Logf("account_B_wire=%s", target.body)
				if mode == config.CodexConvergenceOff {
					if !foreignReasoning || terminalErr == nil {
						t.Error("off baseline no longer reproduces account-owned reasoning replay")
					}
					if foreignPrevious != (withPointer && (path == "compact" || strings.HasPrefix(path, "ws"))) {
						t.Error("off previous_response_id normalization differs from its path contract")
					}
				} else if foreignReasoning || foreignPrevious || terminalErr != nil {
					t.Error("device failover sent foreign account history or failed the healthy account's business turn")
				}
				if !bytes.Contains(target.body, []byte("ordinary client tool result")) || !bytes.Contains(target.body, []byte("continue without crossing history owners")) || ojson.GetBytes(target.body, `input.#(type=="function_call").call_id`).String() != "owned-client-tool" {
					t.Error("failover changed ordinary message or tool semantics")
				}
			})
		}
	}
}

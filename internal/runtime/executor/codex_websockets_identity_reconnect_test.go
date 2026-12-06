package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type codexReconnectIdentityState struct {
	binding, source string
	aliases         http.Header
	fallback        bool
}

func codexReconnectIdentityStateFor(sess *codexWebsocketSession) codexReconnectIdentityState {
	sess.connMu.Lock()
	defer sess.connMu.Unlock()
	return codexReconnectIdentityState{
		binding: sess.identityBinding, source: sess.identitySourceBinding,
		aliases: sess.identityCacheHeaders.Clone(), fallback: sess.identitySessionFallback,
	}
}

// A permitted legacy reconnect resends the same prepared attempt. The new socket
// must retain its actual handshake identities so the next turn can reuse it,
// even when that turn has a different cache key or user rules remove metadata.
func TestCodexIdentityWebsocketReconnectPreservesBinding(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			for _, filter := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/filter=%t", mode, stream, filter), func(t *testing.T) {
					var handshakes, sends, writes, finalized atomic.Int32
					headers := make(chan http.Header, 3)
					frames := make(chan []byte, 3)
					serverDone := make(chan struct{}, 3)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						defer func() { serverDone <- struct{}{} }()
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Errorf("upgrade: %v", errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close reconnect receiver: %v", errClose)
							}
						}()
						handshakes.Add(1)
						headers <- r.Header.Clone()
						for {
							_, body, errRead := conn.ReadMessage()
							if errRead != nil {
								return
							}
							turn := sends.Add(1)
							frames <- bytes.Clone(body)
							for _, kind := range []string{"response.created", "response.completed"} {
								event := ojson.NewDocString(`{"response":{"status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
								_ = event.Set("type", kind)
								_ = event.Set("response.id", fmt.Sprintf("reconnect-%d", turn))
								if errWrite := conn.WriteMessage(websocket.TextMessage, event.Bytes()); errWrite != nil {
									t.Errorf("write terminal: %v", errWrite)
									return
								}
							}
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					if filter {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata", "prompt_cache_key"}}}
					}
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer func() {
						exec.CloseExecutionSession(t.Name())
						for count := int32(0); count < handshakes.Load(); count++ {
							<-serverDone
						}
					}()
					sess := exec.getOrCreateSession(t.Name())
					var states []codexReconnectIdentityState
					testWebsocketWritePayloadHook = func(conn *websocket.Conn) {
						states = append(states, codexReconnectIdentityStateFor(sess))
						if writes.Add(1) == 1 {
							// A fixed expired deadline injects a pre-write failure without sleeping.
							if errDeadline := conn.SetWriteDeadline(time.Unix(1, 0)); errDeadline != nil {
								t.Errorf("inject write failure: %v", errDeadline)
							}
						}
					}
					defer func() { testWebsocketWritePayloadHook = nil }()
					auth := codexIdentityIntegrationAuth(server.URL)
					opts := core.Options{
						SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
						Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{
							core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name(),
							core.FinalizedResponseFormatCallbackMetadataKey: func(string) { finalized.Add(1) },
						},
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					beforeRules := helps.PayloadConfigEvaluationCount()
					request := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
					first := codexIdentityIntegrationRun(t, exec, ctx, auth, request, opts, stream)
					if !bytes.Contains(first, []byte(`"status":"completed"`)) {
						t.Errorf("recovered turn has no completed response: %s", first)
					}
					if handshakes.Load() != 2 || sends.Load() != 1 || writes.Load() != 2 || finalized.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
						t.Errorf("reconnect rebuilt or resent unexpectedly: handshakes=%d sends=%d writes=%d finalized=%d rules=%d", handshakes.Load(), sends.Load(), writes.Load(), finalized.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
					}
					if len(states) != 2 || states[0].binding == "" || states[0].source == "" || !reflect.DeepEqual(states[0], states[1]) {
						t.Errorf("reconnect did not retain the prepared handshake binding: states=%+v", states)
					}
					initialHeaders, retryHeaders := <-headers, <-headers
					for _, name := range []string{"X-Codex-Installation-Id", "Session-Id", "Session_id", "Conversation_id", "Thread-Id", "X-Codex-Window-Id", "X-Client-Request-Id", "Version", "Originator", "OpenAI-Beta"} {
						if !reflect.DeepEqual(initialHeaders.Values(name), retryHeaders.Values(name)) {
							t.Errorf("retry handshake changed %s: %q -> %q", name, initialHeaders.Values(name), retryHeaders.Values(name))
						}
					}
					firstFrame := <-frames
					if ojson.GetBytes(firstFrame, "audit").Raw != `["once"]` {
						t.Errorf("retry applied non-idempotent rules again: %s", firstFrame)
					}
					if filter && (ojson.GetBytes(firstFrame, "client_metadata").Exists() || ojson.GetBytes(firstFrame, "prompt_cache_key").Exists()) {
						t.Errorf("retry restored a deleted field: %s", firstFrame)
					}
					if !filter {
						assertCodexDeviceFixtureMetadata(t, request.Payload, firstFrame)
					}

					next := ojson.NewDoc(request.Payload)
					_ = next.Set("prompt_cache_key", "next-turn-cache")
					request.Payload = next.Bytes()
					second := codexIdentityIntegrationRun(t, exec, ctx, auth, request, opts, stream)
					if !bytes.Contains(second, []byte(`"status":"completed"`)) {
						t.Errorf("next turn has no completed response: %s", second)
					}
					if handshakes.Load() != 2 || sends.Load() != 2 || writes.Load() != 3 || finalized.Load() != 2 || helps.PayloadConfigEvaluationCount()-beforeRules != 2 {
						t.Errorf("next turn did not reuse the recovered connection: handshakes=%d sends=%d writes=%d finalized=%d rules=%d", handshakes.Load(), sends.Load(), writes.Load(), finalized.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
					}
					if len(states) != 3 || !reflect.DeepEqual(states[0], states[2]) {
						t.Errorf("next frame replaced the actual handshake identities: states=%+v", states)
					}
					secondFrame := <-frames
					if ojson.GetBytes(secondFrame, "audit").Raw != `["once"]` {
						t.Errorf("next turn evaluated rules more than once: %s", secondFrame)
					}
					if filter {
						if ojson.GetBytes(secondFrame, "client_metadata").Exists() || ojson.GetBytes(secondFrame, "prompt_cache_key").Exists() {
							t.Errorf("next turn restored a deleted field: %s", secondFrame)
						}
					} else if ojson.GetBytes(secondFrame, "prompt_cache_key").String() == ojson.GetBytes(firstFrame, "prompt_cache_key").String() {
						t.Error("next turn's cache key was incorrectly replaced by the handshake cache")
					}
					t.Logf("reconnect evidence: logical_turns=2 handshakes=%d model_frames=%d write_attempts=%d payload_rule_evaluations=%d finalized_callbacks=%d", handshakes.Load(), sends.Load(), writes.Load(), helps.PayloadConfigEvaluationCount()-beforeRules, finalized.Load())
				})
			}
		}
	}
}

// The public native downstream branch must still report a write failure without
// replaying a possibly delivered create. The binding fix cannot widen retries.
func TestCodexIdentityWebsocketReconnectDoesNotReplayDownstream(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice, config.CodexConvergenceOff} {
		for _, fault := range []string{"closed", "timeout", "partial_timeout"} {
			t.Run(string(mode)+"/"+fault, func(t *testing.T) {
				var handshakes, sends, writes, partialBytes atomic.Int32
				partialReady := make(chan struct{})
				var partialOnce sync.Once
				releasePartial := func() { partialOnce.Do(func() { close(partialReady) }) }
				serverDone := make(chan struct{}, 3)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer func() { serverDone <- struct{}{} }()
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Errorf("upgrade: %v", errUpgrade)
						releasePartial()
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close downstream receiver: %v", errClose)
						}
					}()
					connection := handshakes.Add(1)
					if connection == 1 && fault == "partial_timeout" {
						defer releasePartial()
						_, reader, errReader := conn.NextReader()
						if errReader != nil {
							t.Errorf("read partial frame: %v", errReader)
							return
						}
						n, errRead := io.ReadFull(reader, make([]byte, 8192))
						partialBytes.Store(int32(n))
						releasePartial()
						if errRead != nil {
							t.Errorf("read partial frame prefix: %v", errRead)
							return
						}
						if _, errRest := io.ReadAll(reader); errRest == nil {
							t.Error("fault injection unexpectedly delivered a complete frame")
						}
						return
					}
					for {
						if _, _, errRead := conn.ReadMessage(); errRead != nil {
							return
						}
						sends.Add(1)
						for _, kind := range []string{"response.created", "response.completed"} {
							event := ojson.NewDocString(`{"response":{"id":"next-full-turn","status":"completed","output":[]}}`)
							_ = event.Set("type", kind)
							if errWrite := conn.WriteMessage(websocket.TextMessage, event.Bytes()); errWrite != nil {
								t.Errorf("write next terminal: %v", errWrite)
								return
							}
						}
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				compression := false
				cfg.Codex.WebsocketCompression = &compression
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer func() {
					exec.CloseExecutionSession(t.Name())
					for count := int32(0); count < handshakes.Load(); count++ {
						<-serverDone
					}
				}()
				var firstConn *websocket.Conn
				testWebsocketWritePayloadHook = func(conn *websocket.Conn) {
					if writes.Add(1) != 1 {
						return
					}
					firstConn = conn
					switch fault {
					case "closed":
						if errClose := conn.Close(); errClose != nil {
							t.Errorf("inject close: %v", errClose)
						}
					case "timeout":
						if errDeadline := conn.SetWriteDeadline(time.Unix(1, 0)); errDeadline != nil {
							t.Errorf("inject write timeout: %v", errDeadline)
						}
					}
				}
				testWebsocketWriteChunkHook = func(index, _ int) {
					if fault == "partial_timeout" && writes.Load() == 1 && index == 1 {
						<-partialReady
						if errDeadline := firstConn.SetWriteDeadline(time.Unix(1, 0)); errDeadline != nil {
							t.Errorf("inject partial write timeout: %v", errDeadline)
						}
					}
				}
				defer func() { testWebsocketWritePayloadHook, testWebsocketWriteChunkHook = nil, nil }()
				beforeRules := helps.PayloadConfigEvaluationCount()
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				ctx := core.WithDownstreamWebsocket(t.Context())
				auth := codexIdentityIntegrationAuth(server.URL)
				doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
				if fault == "partial_timeout" {
					_ = doc.Set("input.0.content", strings.Repeat("payload-", 16*1024))
				}
				request := core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}
				result, errExecute := exec.ExecuteStream(ctx, auth, request, opts)
				if errExecute == nil && result != nil {
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							errExecute = chunk.Err
						}
					}
				}
				// Off deliberately preserves the original unclassified-timeout retry.
				wantLegacyRetry := mode == config.CodexConvergenceOff && fault != "closed"
				wantHandshakes, wantWrites, wantSends := int32(1), int32(1), int32(0)
				if wantLegacyRetry {
					wantHandshakes, wantWrites, wantSends = 2, 2, 1
					if errExecute != nil {
						t.Errorf("off changed existing timeout recovery: %v", errExecute)
					}
				} else if fault == "closed" {
					if !core.IsUpstreamWebsocketTurnError(errExecute) {
						t.Errorf("closed connection error = %v, want original turn error", errExecute)
					}
				} else {
					var timeout net.Error
					if !errors.As(errExecute, &timeout) || !timeout.Timeout() {
						t.Errorf("write timeout error = %v, want original timeout", errExecute)
					}
				}
				if handshakes.Load() != wantHandshakes || sends.Load() != wantSends || writes.Load() != wantWrites || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
					t.Errorf("downstream write policy mismatch: handshakes=%d sends=%d writes=%d rules=%d want=%d/%d/%d/1", handshakes.Load(), sends.Load(), writes.Load(), helps.PayloadConfigEvaluationCount()-beforeRules, wantHandshakes, wantSends, wantWrites)
				}
				if fault == "partial_timeout" && partialBytes.Load() < 8192 {
					t.Error("partial fault lacks received prefix evidence")
				}
				t.Logf("failure evidence: mode=%s fault=%s handshakes=%d model_frames=%d partial_bytes=%d write_attempts=%d payload_rule_evaluations=%d", mode, fault, handshakes.Load(), sends.Load(), partialBytes.Load(), writes.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				if t.Failed() {
					return
				}
				request.Payload = codexIdentityIntegrationPayload(t)
				next := codexIdentityIntegrationRun(t, exec, ctx, auth, request, opts, true)
				if !bytes.Contains(next, []byte(`"status":"completed"`)) || handshakes.Load() != 2 || writes.Load() != wantWrites+1 || sends.Load() != wantSends+1 || helps.PayloadConfigEvaluationCount()-beforeRules != 2 {
					t.Errorf("next full-context turn did not recover: response=%s handshakes=%d sends=%d writes=%d rules=%d", next, handshakes.Load(), sends.Load(), writes.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				}
				t.Logf("next-turn evidence: mode=%s fault=%s handshakes=%d model_frames=%d write_attempts=%d payload_rule_evaluations=%d", mode, fault, handshakes.Load(), sends.Load(), writes.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
			})
		}
	}
}

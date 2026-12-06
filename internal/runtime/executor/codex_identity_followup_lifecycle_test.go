package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// This exercises actual local HTTP and WebSocket receivers. It does not replace
// the public-route deployment evidence or the separate TLS transport evidence.
func TestCodexIdentityFollowupActualAuthBranch(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, path := range []string{"http", "sse", "ws"} {
			for _, branch := range []string{"api_key", "siwc", "mixed_codex_client", "oauth"} {
				t.Run(fmt.Sprintf("%s/%s/%s", mode, path, branch), func(t *testing.T) {
					captured := make(chan codexIdentityIntegrationCapture, 2)
					var sends atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sends.Add(1)
						terminal := []byte(`{"type":"response.completed","response":{"id":"followup-branch-response","status":"completed","output":[]}}`)
						if path == "ws" {
							conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if errUpgrade != nil {
								t.Error(errUpgrade)
								return
							}
							defer func() { _ = conn.Close() }()
							_, body, errRead := conn.ReadMessage()
							if errRead != nil {
								t.Error(errRead)
								return
							}
							captured <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone()}
							if errWrite := conn.WriteMessage(websocket.TextMessage, terminal); errWrite != nil {
								t.Error(errWrite)
							}
							return
						}
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: %s\n\n", terminal)
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					auth := codexIdentityIntegrationAuth(server.URL)
					headers := codexIdentityIntegrationHeaders()
					// Installation is optional on both sides; supply it explicitly so
					// this scenario observes the actual branch's header projection.
					headers.Set("X-Codex-Installation-Id", "client-installation")
					wantToken := "oauth-fixture-A"
					projected := branch == "oauth" || branch == "mixed_codex_client"
					if branch == "api_key" {
						auth.Attributes["api_key"] = "synthetic-api-key"
						wantToken = "synthetic-api-key"
					}
					if branch == "siwc" || branch == "mixed_codex_client" {
						auth.Metadata["use_siwc"] = true
						auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc", "client_id": "oaiapp_fixture"}
						wantToken = "synthetic-siwc"
						if branch == "mixed_codex_client" {
							headers.Set("User-Agent", "codex_cli_rs/0.155.0")
							wantToken = "oauth-fixture-A"
						}
					}
					req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: headers, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					run := func(current *config.Config) codexIdentityIntegrationCapture {
						var provider cliproxyauth.ProviderExecutor = NewCodexExecutor(current)
						ctx := t.Context()
						if path == "ws" {
							exec := NewCodexWebsocketsExecutor(current)
							exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
							defer exec.CloseExecutionSession(t.Name())
							provider = exec
							ctx = core.WithDownstreamWebsocket(ctx)
						}
						output := codexIdentityIntegrationRun(t, provider, ctx, auth, req, opts, path != "http")
						if !bytes.Contains(output, []byte("followup-branch-response")) {
							t.Fatal("model request did not reach its expected response terminal")
						}
						return <-captured
					}
					wire := run(cfg)
					if wire.headers.Get("Authorization") != "Bearer "+wantToken {
						t.Fatal("wrong actual authentication branch reached the receiver")
					}
					wantSession := codexIdentityOriginalUUID
					if projected {
						wantSession = codexIdentityDeviceMappedUUID
					}
					if got := ojson.GetBytes(wire.body, "client_metadata.session_id").String(); got != wantSession {
						t.Errorf("body session=%q want=%q", got, wantSession)
					}
					if projected {
						if wire.headers.Get("X-Codex-Installation-Id") != codexIdentityDeviceInstallation {
							t.Error("enabled ordinary OAuth did not project the independently calculated installation")
						}
						if path == "ws" {
							assertCodexDeviceFixtureMetadata(t, req.Payload, wire.body)
						}
					} else {
						off := *cfg
						off.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
						baseline := run(&off)
						// The WebSocket challenge is a transport nonce, not identity data.
						wire.headers.Del("Sec-Websocket-Key")
						baseline.headers.Del("Sec-Websocket-Key")
						if !bytes.Equal(wire.body, baseline.body) || !reflect.DeepEqual(wire.headers, baseline.headers) {
							t.Error("out-of-scope request differs from the paired off body or headers")
						}
					}
					wantSends := int32(1)
					if !projected {
						wantSends = 2
					}
					if sends.Load() != wantSends {
						t.Errorf("model or handshake requests=%d want=%d", sends.Load(), wantSends)
					}
					t.Logf("mode=%s path=%s branch=%s projected=%t model_or_handshake_requests=%d terminal=completed evidence_level=component_local_network", mode, path, branch, projected, sends.Load())
				})
			}
		}
	}
}

func TestCodexIdentityFollowupLiveModeTransitions(t *testing.T) {
	modes := []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice}
	for _, before := range modes {
		for _, after := range modes {
			if before == after {
				continue
			}
			for _, frameType := range []string{"response.create", "response.steer"} {
				t.Run(fmt.Sprintf("%s_to_%s/%s", before, after, frameType), func(t *testing.T) {
					var sends, handshakes atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() { _ = conn.Close() }()
						handshakes.Add(1)
						for {
							_, body, errRead := conn.ReadMessage()
							if errRead != nil {
								return
							}
							turn := sends.Add(1)
							if got := ojson.GetBytes(body, "audit").Raw; got != `["once"]` {
								t.Errorf("non-idempotent final rule=%s want one application", got)
							}
							for _, kind := range []string{"response.created", "response.completed"} {
								if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"followup-mode-r%d","status":"completed","output":[]}}`, kind, turn))); errWrite != nil {
									return
								}
							}
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = before
					cfg.Codex.ResponseSteering = true
					cfg.Payload = config.PayloadConfig{Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}}
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := codexIdentityIntegrationAuth(server.URL)
					var liveConfig atomic.Pointer[config.Config]
					liveConfig.Store(cfg)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) { return auth, auth.ID == id })
					ctx = cliproxyauth.WithWebsocketConvergencePolicy(ctx, func(current *cliproxyauth.Auth, useSIWC bool) cliproxyauth.CodexConvergencePolicySnapshot {
						return codexIdentityIntegrationLivePolicy(liveConfig.Load(), current, useSIWC)
					})
					input := make(chan core.WebsocketInput, 1)
					ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					raw := codexIdentityIntegrationPayload(t)
					beforeRules := helps.PayloadConfigEvaluationCount()
					result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
					if errExecute != nil {
						t.Fatal(errExecute)
					}
					completed := false
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
						if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
							completed = true
							break
						}
					}
					if !completed {
						t.Fatal("initial request did not complete")
					}
					updated := *cfg
					updated.Codex.IdentityConvergence.Mode = after
					liveConfig.Store(&updated)
					next := ojson.NewDoc(raw)
					for key, value := range map[string]any{"type": frameType, "previous_response_id": "followup-mode-r1"} {
						if errSet := next.Set(key, value); errSet != nil {
							t.Fatal(errSet)
						}
					}
					if strings.HasSuffix(frameType, "steer") {
						for _, key := range []string{"model", "instructions", "prompt_cache_key"} {
							if errDelete := next.Delete(key); errDelete != nil {
								t.Fatal(errDelete)
							}
						}
					}
					input <- core.WebsocketInput{Payload: next.Bytes()}
					var terminalErr error
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							terminalErr = chunk.Err
						}
						if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
							t.Error("changed policy silently reused the original handshake")
							cancel()
						}
					}
					cancel()
					exec.CloseExecutionSession(t.Name())
					if !core.IsUpstreamWebsocketReplayRequired(terminalErr) || handshakes.Load() != 1 || sends.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
						t.Fatalf("policy boundary error=%v handshakes=%d frames=%d rules=%d", terminalErr, handshakes.Load(), sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
					}
					resumed := NewCodexWebsocketsExecutor(&updated)
					resumed.store = exec.store
					defer resumed.CloseExecutionSession(t.Name())
					output := codexIdentityIntegrationRun(t, resumed, core.WithDownstreamWebsocket(t.Context()), auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts, true)
					if !bytes.Contains(output, []byte("followup-mode-r2")) || sends.Load() != 2 || handshakes.Load() != 2 || helps.PayloadConfigEvaluationCount()-beforeRules != 2 {
						t.Error("full-input recovery did not establish exactly one new handshake and business attempt")
					}
					t.Logf("before=%s after=%s frame=%s old_connection_successors=0 replay_required=true recovery_handshakes=1 total_frames=%d rules=%d evidence_level=component_local_network", before, after, frameType, sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				})
			}
		}
	}
}

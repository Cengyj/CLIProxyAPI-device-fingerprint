package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// The fixture publishes one immutable config per callback. The callback uses
// the supplied live credential, including its override and actual auth branch.
func codexIdentityIntegrationLivePolicy(cfg *config.Config, auth *cliproxyauth.Auth, useSIWC bool) cliproxyauth.CodexConvergencePolicySnapshot {
	mode, source := cliproxyauth.CodexConvergencePolicy(cfg, auth, useSIWC)
	snapshot := cliproxyauth.CodexConvergencePolicySnapshot{Mode: mode, Source: source}
	if mode != config.CodexConvergenceOff && cfg != nil {
		snapshot.Identity = cfg.Codex.IdentityConvergence
		snapshot.HeaderDefaults = cfg.CodexHeaderDefaults
	}
	return snapshot
}

func TestCodexIdentityDuplexGlobalOffToDeviceRequiresReplay(t *testing.T) {
	for _, frameType := range []string{"response.create", "response.steer"} {
		t.Run(frameType, func(t *testing.T) {
			var sends, handshakes atomic.Int32
			captured := make(chan codexIdentityIntegrationCapture, 2)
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
						t.Logf("close live-policy fixture: %v", errClose)
					}
				}()
				handshakes.Add(1)
				for {
					_, body, errRead := conn.ReadMessage()
					if errRead != nil {
						return
					}
					turn := sends.Add(1)
					captured <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone(), path: r.URL.Path}
					for _, kind := range []string{"response.created", "response.completed"} {
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"live-policy-r%d","status":"completed","output":[]}}`, kind, turn))); errWrite != nil {
							return
						}
					}
				}
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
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
				t.Fatal("off initial request ended without response.completed")
			}
			first := <-captured
			if ojson.GetBytes(first.body, "client_metadata.session_id").String() != codexIdentityOriginalUUID || ojson.GetBytes(first.body, "prompt_cache_key").String() != "user-cache-key" || ojson.GetBytes(first.body, "audit").Raw != `["once"]` {
				t.Fatalf("off initial body changed identity or repeated final rules: %s", first.body)
			}
			updatedConfig := *cfg
			updatedConfig.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			liveConfig.Store(&updatedConfig)
			next := ojson.NewDoc(raw)
			for key, value := range map[string]any{"type": frameType, "event_id": "live-policy-next", "previous_response_id": "live-policy-r1"} {
				if errSet := next.Set(key, value); errSet != nil {
					t.Fatal(errSet)
				}
			}
			if frameType == "response.steer" {
				for _, field := range []string{"model", "instructions", "prompt_cache_key"} {
					if errDelete := next.Delete(field); errDelete != nil {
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
					t.Error("follow-up completed on the obsolete off handshake")
					cancel()
				}
			}
			cancel()
			exec.CloseExecutionSession(t.Name())
			<-serverDone
			if !core.IsUpstreamWebsocketReplayRequired(terminalErr) {
				t.Errorf("off to device boundary error=%v, want replay-required", terminalErr)
			}
			if handshakes.Load() != 1 || sends.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
				t.Errorf("changed global policy sent a new frame or evaluated new business rules: handshakes=%d frames=%d rules=%d, want 1/1/1", handshakes.Load(), sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
			}
			t.Logf("initial_mode=off current_mode=device next=%s handshakes=%d model_frames=%d subsequent_frames=0 replay_required=%t", frameType, handshakes.Load(), sends.Load(), core.IsUpstreamWebsocketReplayRequired(terminalErr))
		})
	}
}

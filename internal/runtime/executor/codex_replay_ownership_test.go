package executor

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
	internalcache "github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	translator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Only the first request publishes replay material. Every follow-up uses the
// same tool ID, so both presence and absence of the owner's items are observable.
func TestCodexOAuthReplayBelongsToCallerAndCredential(t *testing.T) {
	for _, mode := range []string{"device", "session", "full", "off"} {
		t.Run(mode, func(t *testing.T) {
			internalcache.ClearCodexReasoningReplayCache()
			t.Cleanup(internalcache.ClearCodexReasoningReplayCache)
			captures := make(chan []byte, 1)
			ciphertext := validCodexReasoningEncryptedContentForTestSeed(33)
			respond := func(raw []byte, send func(string)) {
				captures <- raw
				if !bytes.Contains(raw, []byte("function_call_output")) {
					send(`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","summary":[],"encrypted_content":"` + ciphertext + `"}}`)
					send(`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`)
				}
				send(`{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.4","output":[]}}`)
			}
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if websocket.IsWebSocketUpgrade(r) {
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					for {
						_, raw, err := conn.ReadMessage()
						if err != nil {
							return
						}
						respond(raw, func(event string) {
							if err := conn.WriteMessage(websocket.TextMessage, []byte(event)); err != nil {
								t.Error(err)
							}
						})
					}
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				respond(raw, func(event string) { _, _ = io.WriteString(w, "data: "+event+"\n\n") })
			}))
			defer sink.Close()

			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}}
			exec := NewCodexAutoExecutor(cfg)
			exec.wsExec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(coreauth.CloseAllExecutionSessionsID)
			auth := fingerprintHTTPAuth(sink.URL)
			auth.Attributes["codex_installation_id"] = "a756a0d1-5b63-41a5-bb01-43abe35c0aaa"
			auth.Metadata["chatgpt_user_id"] = "member"
			auth.Metadata["plan_type"] = "team"
			auth.RegistrationEpoch = 1
			refreshed := auth.Clone()
			refreshed.Metadata["access_token"] = "renewed-test-token"
			refreshed.CredentialVersion++
			member := auth.Clone()
			member.Metadata["chatgpt_user_id"] = "another-member"
			otherAuth := auth.Clone()
			otherAuth.ID += "-another"
			reRegistered := auth.Clone()
			reRegistered.RegistrationEpoch++

			const initial = `{"model":"gpt-5.4","messages":[{"role":"user","content":"call lookup"}]}`
			const next = `{"model":"gpt-5.4","messages":[{"role":"user","content":"call lookup"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]}]}`
			run := func(selected *coreauth.Auth, caller, session, agent, body string, ws, stream bool) []byte {
				t.Helper()
				opts := core.Options{SourceFormat: translator.FormatClaude, Headers: make(http.Header), Metadata: map[string]any{core.CallerScopeMetadataKey: caller}}
				opts.Headers.Set(helps.ClaudeCodeSessionHeader, session)
				opts.Headers.Set(helps.ClaudeCodeAgentHeader, agent)
				req := core.Request{Model: "gpt-5.4", Payload: []byte(body)}
				var transport coreauth.ProviderExecutor = exec.httpExec
				if ws {
					transport = exec.wsExec
				}
				if stream {
					result, err := transport.ExecuteStream(t.Context(), selected, req, opts)
					if err != nil {
						t.Fatal(err)
					}
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
					}
				} else if _, err := transport.Execute(t.Context(), selected, req, opts); err != nil {
					t.Fatal(err)
				}
				return <-captures
			}
			const session, agent = "shared:agent:child", "leaf"
			run(auth, "caller-a", session, agent, initial, false, false)
			for _, tc := range []struct {
				name, caller, session, agent string
				auth                         *coreauth.Auth
				ws, stream, owned            bool
			}{
				{"caller", "caller-b", session, agent, auth, false, true, false},
				{"member", "caller-a", session, agent, member, true, false, false},
				{"registration", "caller-a", session, agent, reRegistered, true, true, false},
				{"record", "caller-a", session, agent, otherAuth, false, false, false},
				{"session-agent-boundary", "caller-a", "shared", "child:agent:leaf", auth, false, false, false},
				{"missing-caller", "", session, agent, auth, false, false, false},
				{"refresh", "caller-a", session, agent, refreshed, true, true, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					raw := run(tc.auth, tc.caller, tc.session, tc.agent, next, tc.ws, tc.stream)
					want := tc.owned || mode == "off"
					if got := bytes.Contains(raw, []byte(ciphertext)); got != want {
						t.Errorf("owner reasoning present=%t, want %t", got, want)
					}
					if got := bytes.Contains(raw, []byte(`"type":"function_call"`)); got != want {
						t.Errorf("owner function call present=%t, want %t", got, want)
					}
				})
			}
		})
	}
}

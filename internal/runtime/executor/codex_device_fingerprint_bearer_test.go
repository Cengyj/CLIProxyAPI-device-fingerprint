package executor

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexDeviceFingerprintSparseBearerWire(t *testing.T) {
	for _, transport := range []string{"http", "ws"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", transport, stream), func(t *testing.T) {
				const payload = `{"input":[],"client_metadata":{"x-codex-installation-id":"client"}}`
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
				var auth *cliproxyauth.Auth
				var send func(*cliproxyauth.Auth) (http.Header, []byte)
				if transport == "ws" {
					server, frames, _ := newCodexDeviceWSServer(t)
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth = codexDeviceWSAuth(server.URL)
					delete(auth.Metadata, "codex_installation_id")
					opts := managedInstructionsOptions(t)
					send = func(snapshot *cliproxyauth.Auth) (http.Header, []byte) {
						t.Helper()
						if err := runCodexDeviceWSTurn(t, exec, t.Context(), snapshot, opts, payload, stream); err != nil {
							t.Fatal(err)
						}
						wire := <-frames
						return wire.headers, wire.body
					}
				} else {
					server, captured := fingerprintHTTPServer(t, false)
					exec := NewCodexExecutor(cfg)
					auth = fingerprintHTTPAuth(server.URL)
					req := core.Request{Model: "gpt-5.4", Payload: []byte(payload)}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
					send = func(snapshot *cliproxyauth.Auth) (http.Header, []byte) {
						t.Helper()
						fingerprintRunHTTP(t, t.Context(), exec, snapshot, req, opts, stream)
						wire := <-captured
						return wire.headers, wire.body
					}
				}
				auth.ID = "commercial-readd.json"
				auth.Metadata["account_id"] = "acc-team-1"
				auth.Metadata["chatgpt_user_id"] = "user-aaa"
				auth.Metadata["plan_type"] = "team"
				token := func(member string) string {
					return deviceRound3Token(ojson.NewDocString(fmt.Sprintf(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acc-team-1","chatgpt_user_id":"%s"}}`, member)))
				}
				auth.Metadata["access_token"] = token("user-aaa")
				manager := cliproxyauth.NewManager(nil, nil, nil)
				old, err := manager.Register(t.Context(), auth)
				if err != nil {
					t.Fatal(err)
				}
				check := func(label string, snapshot *cliproxyauth.Auth, want string) {
					t.Helper()
					headers, body := send(snapshot)
					if headers.Get("Authorization") != "Bearer "+snapshot.Metadata["access_token"].(string) || headers.Get("ChatGPT-Account-ID") != "acc-team-1" {
						t.Errorf("%s received a different credential on the upstream connection", label)
					}
					got := ojson.GetBytes(body, "client_metadata.x-codex-installation-id").String()
					if got != want || headers.Get("X-Codex-Installation-Id") != want {
						t.Errorf("%s upstream body/header ID = %s/%s, want %s", label, got, headers.Get("X-Codex-Installation-Id"), want)
					}
				}
				const oldMember = "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"
				const fallback = "1f7c8a7d-7eeb-467e-ab70-17efd065999f"
				check("first", old, oldMember)
				next := old.Clone()
				delete(next.Metadata, "chatgpt_user_id")
				delete(next.Metadata, "id_token")
				next.Metadata["access_token"] = token("user-bbb")
				current, err := manager.Update(t.Context(), next)
				if err != nil {
					t.Fatal(err)
				}
				if current.CredentialVersion <= old.CredentialVersion || current.RegistrationEpoch != old.RegistrationEpoch {
					t.Fatal("test did not rotate a credential within the same registration")
				}
				check("new-member", current, fallback)
				if !old.IsRetiredCodexFileCredential() {
					t.Fatal("member replacement left the previous file snapshot active")
				}
				check("new-again", current, fallback)
			})
		}
	}
}

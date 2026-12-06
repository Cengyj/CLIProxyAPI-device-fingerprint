package executor

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Assertions use the headers and frames read by a real socket peer. Header
// construction alone does not establish what a reused or new connection sends.
func TestCodexDeviceWebsocketHeaderWire(t *testing.T) {
	testCodexConvergenceWebsocketHeaderWire(t, []config.CodexConvergenceMode{config.CodexConvergenceDevice}, false)
}

func TestCodexWebsocketCloakingBoundaryWire(t *testing.T) {
	testCodexConvergenceWebsocketHeaderWire(t, []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice}, true)
}

func testCodexConvergenceWebsocketHeaderWire(t *testing.T, modes []config.CodexConvergenceMode, boundaryOnly bool) {
	t.Helper()
	for _, mode := range modes {
		for _, stream := range []bool{false, true} {
			for _, native := range []bool{false, true} {
				for _, disableCloaking := range []bool{false, true} {
					if boundaryOnly && (!native || !disableCloaking) {
						continue
					}
					for _, override := range []string{"none", "auth", "model"} {
						t.Run(fmt.Sprintf("%s/stream=%t/native=%t/disable_cloaking=%t/override=%s", mode, stream, native, disableCloaking, override), func(t *testing.T) {
							captured := make(chan codexIdentityIntegrationCapture, 1)
							completed := []byte(`{"type":"response.completed","response":{"id":"strong-wire-response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
							server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
								if errUpgrade != nil {
									t.Error(errUpgrade)
									return
								}
								defer func() {
									if errClose := conn.Close(); errClose != nil {
										t.Logf("close receiver websocket: %v", errClose)
									}
								}()
								_, body, errRead := conn.ReadMessage()
								if errRead != nil {
									t.Error(errRead)
									return
								}
								captured <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone(), path: r.URL.Path}
								if errWrite := conn.WriteMessage(websocket.TextMessage, completed); errWrite != nil {
									t.Error(errWrite)
								}
							}))
							defer server.Close()
							cfg := codexIdentityIntegrationConfig()
							cfg.Codex.IdentityConvergence.Mode = mode
							cfg.Codex.DisableCodexCloaking = disableCloaking
							auth := codexIdentityIntegrationAuth(server.URL)
							auth.ID = t.Name()
							auth.Attributes["websockets"] = "true"
							operatorHeaders := func(prefix string) map[string]string {
								return map[string]string{
									"Session-Id": prefix + "-hyphen", "Session_id": prefix + "-session", "Conversation_id": prefix + "-conversation",
									"Thread-Id": prefix + "-thread", "X-Codex-Window-Id": prefix + "-window:0",
									"X-Codex-Installation-Id": prefix + "-installation", "X-Client-Request-Id": prefix + "-request",
									"X-Codex-Turn-Metadata": `{"installation_id":"` + prefix + `-installation","turn_id":"` + prefix + `-turn"}`,
								}
							}
							if override != "none" {
								for key, value := range operatorHeaders("auth") {
									auth.Attributes["header:"+key] = value
								}
							}
							if override == "model" {
								reg := registry.GetGlobalRegistry()
								reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: "gpt-5.4", Type: "codex", Config: &registry.ModelConfig{OverrideHeader: operatorHeaders("model")}}})
								t.Cleanup(func() { reg.UnregisterClient(t.Name()) })
							}
							headers := http.Header{
								"Session-Id": {"client-session"}, "Session_id": {"client-underscore"}, "Conversation_id": {"client-conversation"},
								"Thread-Id": {"client-thread"}, "X-Codex-Window-Id": {"client-window:9"}, "X-Codex-Installation-Id": {"client-installation"},
								"X-Client-Request-Id": {"client-request"}, "X-Codex-Turn-Metadata": {`{"installation_id":"client-installation","session_id":"client-session","turn_id":"client-turn"}`},
							}
							if native {
								headers.Set("X-OpenAI-Internal-Codex-Responses-Lite", "true")
							}
							raw := []byte(`{"model":"gpt-5.4","instructions":"keep","prompt_cache_key":"user-cache-key","input":[{"role":"user","content":"hello"}],"client_metadata":{"x-codex-installation-id":"frame-installation","session_id":"frame-session","thread_id":"frame-thread","turn_id":"frame-turn","x-codex-turn-metadata":"{\"installation_id\":\"frame-installation\",\"turn_id\":false}"}}`)
							opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
							if got := helps.IsNativeCodexRequest(raw, opts); got != native {
								t.Fatalf("fixture native request=%t want=%t", got, native)
							}
							exec := NewCodexWebsocketsExecutor(cfg)
							exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
							output := codexIdentityIntegrationRun(t, exec, core.WithDownstreamWebsocket(t.Context()), auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts, stream)
							wire := <-captured
							t.Logf("received identity headers: installation=%q session-hyphen=%q session-underscore=%q conversation=%q thread=%q window=%q request=%q turn=%q", wire.headers.Get("X-Codex-Installation-Id"), wire.headers.Get("Session-Id"), wire.headers.Get("Session_id"), wire.headers.Get("Conversation_id"), wire.headers.Get("Thread-Id"), wire.headers.Get("X-Codex-Window-Id"), wire.headers.Get("X-Client-Request-Id"), wire.headers.Get("X-Codex-Turn-Metadata"))
							if !bytes.Contains(output, []byte("strong-wire-response")) || wire.path != "/responses" {
								t.Fatalf("missing receiver terminal or wrong path: %s %s", wire.path, output)
							}
							metadata := ojson.GetBytes(wire.body, "client_metadata")
							if mode == config.CodexConvergenceOff {
								if metadata.Raw != ojson.GetBytes(raw, "client_metadata").Raw {
									t.Errorf("off changed business frame metadata: %s", metadata.Raw)
								}
							} else {
								// Fixed standalone vectors use the frame source, independently
								// of both original and explicitly configured handshake headers.
								if metadata.Get("x-codex-installation-id").String() != codexIdentityDeviceInstallation || metadata.Get("session_id").String() != "frame-session-7761945389786ab8" || metadata.Get("thread_id").String() != "frame-thread-8cdcdd3b11fc02c3" || metadata.Get("turn_id").String() != "frame-turn" {
									t.Errorf("frame identity did not use its own original fields: %s", metadata.Raw)
								}
								turn := ojson.Parse(metadata.Get("x-codex-turn-metadata").String())
								if turn.Get("installation_id").String() != codexIdentityDeviceInstallation || turn.Get("turn_id").Raw != "false" || turn.Get("session_id").Exists() {
									t.Errorf("embedded turn scope or presence changed: %s", turn.Raw)
								}
							}
							cacheID := "user-cache-key-4ef1f6266d4cba1d"
							if mode == config.CodexConvergenceOff {
								cacheID = "user-cache-key"
							}
							if got := ojson.GetBytes(wire.body, "prompt_cache_key").String(); got != cacheID {
								t.Errorf("cache key=%q want independent reference vector %q", got, cacheID)
							}
							if override != "none" {
								for key, value := range operatorHeaders(override) {
									if got := wire.headers.Get(key); got != value {
										t.Errorf("explicit %s header %s=%q want=%q", override, key, got, value)
									}
								}
								return
							}
							if mode == config.CodexConvergenceOff {
								// The original native uncloaked path forwards these values.
								for _, key := range []string{"Session-Id", "Session_id", "Conversation_id", "Thread-Id", "X-Codex-Window-Id", "X-Client-Request-Id", "X-Codex-Turn-Metadata"} {
									if got := wire.headers.Get(key); got != headers.Get(key) {
										t.Errorf("off changed legacy header %s=%q want=%q", key, got, headers.Get(key))
									}
								}
								if got := wire.headers.Get("X-Codex-Installation-Id"); got != "" {
									t.Errorf("off added installation=%q", got)
								}
								return
							}
							if got := wire.headers.Get("X-Codex-Installation-Id"); got != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
								t.Errorf("installation=%q", got)
							}
							{
								// Independently computed SHA-256 vectors for account-A/user-A.
								want := map[string]string{
									"Session-Id": "client-session-74ed1d76e301f75d", "Session_id": "client-session-74ed1d76e301f75d", "Conversation_id": "client-session-74ed1d76e301f75d",
									"Thread-Id": "client-thread-e68240dde7422351", "X-Codex-Window-Id": "client-window:9-ed391a0d6cee5933",
									"X-Client-Request-Id": "client-request-4a4a4d6785f3ce9b", "X-Codex-Turn-Metadata": "",
								}
								for key, value := range want {
									if got := wire.headers.Get(key); got != value {
										t.Errorf("enabled alias header %s=%q want=%q", key, got, value)
									}
								}
								return
							}
						})
					}
				}
			}
		}
	}
}

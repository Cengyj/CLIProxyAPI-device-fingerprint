package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The reference copies turn metadata on HTTP, but not on fingerprint-enabled
// native WS. Neither transport copies state, timing or Lite in that mode.
// Explicit operator headers are applied after this inbound projection layer.
func TestCodexConvergenceActualHeaderForwarding(t *testing.T) {
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream"} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, source := range []string{"inbound", "auth", "model", "missing_subject"} {
				t.Run(fmt.Sprintf("%s/%s/%s", route, mode, source), func(t *testing.T) {
					isWS := strings.HasPrefix(route, "ws")
					wire := make(chan http.Header, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						wire <- r.Header.Clone()
						if isWS {
							conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if err != nil {
								t.Error(err)
								return
							}
							defer func() { _ = conn.Close() }()
							if _, _, errRead := conn.ReadMessage(); errRead != nil {
								t.Error(errRead)
								return
							}
							_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"r-forward","status":"completed","output":[]}}`))
							return
						}
						_, _ = io.Copy(io.Discard, r.Body)
						if route == "compact" {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"r-forward","object":"response.compaction","output":[]}`)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r-forward\",\"status\":\"completed\",\"output\":[]}}\n\n")
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					auth := codexIdentityIntegrationAuth(server.URL)
					if source == "missing_subject" {
						auth.ID = ""
						delete(auth.Metadata, "account_id")
						delete(auth.Metadata, "chatgpt_user_id")
					}
					headers := codexIdentityIntegrationHeaders()
					const turn = `{"installation_id":"client-installation","turn_id":"client-turn"}`
					headers.Set("X-Codex-Turn-Metadata", turn)
					headers.Set("X-Codex-Turn-State", "client-state")
					headers.Set("X-Responsesapi-Include-Timing-Metrics", "client-timing")
					headers.Set(codexResponsesLiteHeader, "true")
					model := "gpt-header-forward-" + source
					explicit := map[string]string{
						"X-Codex-Turn-Metadata":                 `{"installation_id":"operator-installation","turn_id":"operator-turn"}`,
						"X-Codex-Turn-State":                    "operator-state",
						"X-Responsesapi-Include-Timing-Metrics": "operator-timing",
						codexResponsesLiteHeader:                "operator-lite",
						"X-Client-Request-Id":                   "operator-request",
					}
					if source == "auth" {
						for key, value := range explicit {
							auth.Attributes["header:"+key] = value
						}
					} else if source == "model" {
						reg := registry.GetGlobalRegistry()
						reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: explicit}}})
						defer reg.UnregisterClient(t.Name())
					}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
					if route == "compact" {
						opts.Alt = "responses/compact"
					}
					var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if isWS {
						exec = NewCodexWebsocketsExecutor(cfg)
					}
					codexIdentityIntegrationRun(t, exec, context.Background(), auth, core.Request{Model: model, Payload: []byte(`{"model":"` + model + `","input":[{"role":"user","content":"hi"}]}`)}, opts, route == "sse" || route == "ws_stream")
					h := <-wire
					if source == "auth" || source == "model" {
						for key, want := range explicit {
							if got := h.Get(key); got != want {
								t.Errorf("explicit %s=%q, want %q", key, got, want)
							}
						}
						return
					}
					if mode == config.CodexConvergenceOff {
						for _, key := range []string{"X-Codex-Turn-Metadata", "X-Codex-Turn-State", codexResponsesLiteHeader} {
							if h.Get(key) != headers.Get(key) {
								t.Errorf("off %s=%q, want original %q", key, h.Get(key), headers.Get(key))
							}
						}
						if isWS && h.Get("X-Responsesapi-Include-Timing-Metrics") != "client-timing" {
							t.Errorf("off lost WS timing: %v", h)
						}
						return
					}
					for _, key := range []string{"X-Codex-Turn-State", "X-Responsesapi-Include-Timing-Metrics", codexResponsesLiteHeader} {
						if got := h.Get(key); got != "" {
							t.Errorf("device forwarded excluded inbound %s=%q", key, got)
						}
					}
					if isWS {
						if got := h.Get("X-Codex-Turn-Metadata"); got != "" {
							t.Errorf("device WS forwarded turn metadata %q", got)
						}
					} else {
						got := ojson.Parse(h.Get("X-Codex-Turn-Metadata"))
						wantInstallation := codexIdentityDeviceInstallation
						if source == "missing_subject" {
							wantInstallation = "client-installation"
						}
						if got.Get("installation_id").String() != wantInstallation || got.Get("turn_id").String() != "client-turn" {
							t.Errorf("device HTTP lost turn projection: %s", got.Raw)
						}
					}
					wantRequest := codexIdentityDeviceMappedUUID
					if source == "missing_subject" {
						wantRequest = codexIdentityOriginalUUID
						if isWS {
							wantRequest = ""
						}
					}
					if got := h.Get("X-Client-Request-Id"); got != wantRequest {
						t.Errorf("device lost request projection: %q", got)
					}
				})
			}
		}
	}
}

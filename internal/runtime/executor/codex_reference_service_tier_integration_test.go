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

// The reference's ordinary Responses policy differs from its compact path.
// Receiver evidence also checks that final payload rules remain authoritative.
func TestCodexReferenceServiceTierActualSends(t *testing.T) {
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream"} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, customHeaders := range []bool{false, true} {
				for _, sample := range []string{"default", "pass", "force", "payload_override", "payload_delete"} {
					t.Run(fmt.Sprintf("%s/%s/custom=%t/%s", route, mode, customHeaders, sample), func(t *testing.T) {
						isWS := strings.HasPrefix(route, "ws")
						captured := make(chan codexIdentityIntegrationCapture, 1)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if isWS {
								conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
								if err != nil {
									t.Error(err)
									return
								}
								defer func() { _ = conn.Close() }()
								_, body, errRead := conn.ReadMessage()
								if errRead != nil {
									t.Error(errRead)
									return
								}
								captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()}
								_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"r-tier","status":"completed","output":[]}}`))
								return
							}
							body, errRead := io.ReadAll(r.Body)
							if errRead != nil {
								t.Error(errRead)
								return
							}
							captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()}
							if route == "compact" {
								w.Header().Set("Content-Type", "application/json")
								_, _ = io.WriteString(w, `{"id":"r-tier","object":"response.compaction","output":[]}`)
								return
							}
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r-tier\",\"status\":\"completed\",\"output\":[]}}\n\n")
						}))
						defer server.Close()
						cfg := codexIdentityIntegrationConfig()
						cfg.Codex.IdentityConvergence.Mode = mode
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						auth := codexIdentityIntegrationAuth(server.URL)
						// The 3a1 Responses-to-Codex translator drops flex before
						// execution. Compact uses the Responses target unchanged.
						wantTier := ""
						if route == "compact" {
							wantTier = "flex"
						}
						switch sample {
						case "pass":
							auth.Metadata["codex_service_tier"] = "pass"
							if mode == config.CodexConvergenceDevice || route == "compact" {
								wantTier = "flex"
							}
						case "force":
							auth.Metadata["codex_service_tier"] = "fast"
							if mode == config.CodexConvergenceDevice && route != "compact" {
								wantTier = "priority"
							}
						case "payload_override":
							auth.Metadata["codex_service_tier"] = "drop"
							cfg.Payload.Override[0].Params["service_tier"] = "ultrafast"
							wantTier = "ultrafast"
						case "payload_delete":
							auth.Metadata["codex_service_tier"] = "priority"
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"service_tier"}}}
							wantTier = ""
						}
						const model = "gpt-reference-tier-test"
						if customHeaders {
							auth.Attributes["header:X-Codex-Routing-Hint"] = "auth-hint"
							reg := registry.GetGlobalRegistry()
							reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Codex-Routing-Hint": "model-hint"}}}})
							defer reg.UnregisterClient(t.Name())
						}
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
						if route == "compact" {
							opts.Alt = "responses/compact"
						}
						var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
						if isWS {
							exec = NewCodexWebsocketsExecutor(cfg)
						}
						codexIdentityIntegrationRun(t, exec, context.Background(), auth, core.Request{Model: model, Payload: []byte(`{"model":"` + model + `","input":[{"role":"user","content":"hi"}],"service_tier":"flex"}`)}, opts, route == "sse" || route == "ws_stream")
						wire := <-captured
						doc := ojson.ParseBytes(wire.body)
						if got := doc.Get("service_tier"); got.String() != wantTier || got.Exists() != (wantTier != "") {
							t.Errorf("tier=%s, want %q (absence when empty); body=%s", got.Raw, wantTier, wire.body)
						}
						if got := doc.Get("audit").Raw; got != `["once"]` {
							t.Errorf("payload rules not exactly once: %s", wire.body)
						}
						wantHint := "model=" + model
						if wantTier != "" {
							wantHint += ";tier=" + wantTier
						}
						if mode == config.CodexConvergenceDevice && route == "compact" {
							wantHint = ""
						}
						if customHeaders && (mode == config.CodexConvergenceOff || route == "compact") {
							wantHint = "model-hint"
						}
						if got := wire.headers.Get("X-Codex-Routing-Hint"); got != wantHint {
							t.Errorf("hint=%q want=%q body=%s", got, wantHint, wire.body)
						}
					})
				}
			}
		}
	}
}

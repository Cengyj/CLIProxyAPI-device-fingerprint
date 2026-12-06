package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// These are receiver-level component checks, not public API deployment evidence.
// Product rules originate in the reference codex_auth.go / websocket helper.
func TestCodexClientProfileActualSends(t *testing.T) {
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream", "image_bridge", "image_bridge_stream", "image_direct", "image_direct_stream"} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, preset := range []string{"default", "valid", "conflicting"} {
				t.Run(fmt.Sprintf("%s/%s/preset=%s", route, mode, preset), func(t *testing.T) {
					isWS := strings.HasPrefix(route, "ws")
					isImage := strings.HasPrefix(route, "image_")
					direct := strings.HasPrefix(route, "image_direct")
					stream := route == "sse" || strings.HasSuffix(route, "_stream")
					wire := make(chan http.Header, 1)
					paths := make(chan string, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						wire <- r.Header.Clone()
						paths <- r.URL.Path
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
							_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"r-profile","status":"completed","output":[]}}`))
							return
						}
						_, _ = io.Copy(io.Discard, r.Body)
						if route == "compact" {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"r-profile","object":"response.compaction","output":[]}`)
							return
						}
						if isImage && r.URL.Path != "/responses" && !stream {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}]}`)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						if isImage && r.URL.Path != "/responses" {
							_, _ = io.WriteString(w, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n\n")
							return
						}
						output := `[]`
						if isImage {
							output = `[{"type":"image_generation_call","result":"AA=="}]`
						}
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r-profile\",\"status\":\"completed\",\"output\":"+output+"}}\n\n")
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					if preset == "valid" {
						cfg.CodexHeaderDefaults = config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.100.0 configured", Version: "0.180.0", Originator: "codex_cli_rs", BetaFeatures: "static-beta"}
					}
					if preset == "conflicting" {
						cfg.CodexHeaderDefaults = config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.100.0", Version: "0.300.0", Originator: "static-product", BetaFeatures: "discarded-beta"}
					}
					auth := codexIdentityIntegrationAuth(server.URL)
					auth.Attributes["header:Version"] = "99.1.0"
					auth.Attributes["header:Originator"] = "auth-product"
					auth.Attributes["header:X-Codex-Beta-Features"] = "auth-beta"
					payload := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"hi"}],"reasoning":{"effort":"low"}}`)
					model := "gpt-5.4"
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"User-Agent": {"inbound/99"}, "Originator": {"inbound-product"}, "Openai-Beta": {"inbound-beta"}}}
					if route == "compact" {
						opts.Alt = "responses/compact"
					}
					if isImage {
						model = "custom-image"
						if mode != config.CodexConvergenceOff {
							model = "gpt-image-2.5"
						}
						if direct {
							model = "gpt-image-2"
						}
						doc := ojson.NewDocString(`{"prompt":"draw a circle"}`)
						_ = doc.Set("model", model)
						payload = doc.Bytes()
						opts = codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
					}
					var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if isWS {
						exec = NewCodexWebsocketsExecutor(cfg)
					}
					codexIdentityIntegrationRun(t, exec, context.Background(), auth, core.Request{Model: model, Payload: payload}, opts, stream)
					h := <-wire
					path := <-paths
					if isImage && mode != config.CodexConvergenceOff && path != "/responses" {
						t.Errorf("enabled image path = %q, want /responses", path)
					}
					if mode == config.CodexConvergenceOff {
						if h.Get("Version") != "99.1.0" {
							t.Errorf("off changed custom Version: %v", h)
						}
						return
					}
					wantUA := "codex_cli_rs/0.159.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"
					wantVersion := "0.159.1"
					wantOriginator := "codex_cli_rs"
					wantFeatures := ""
					if preset == "valid" {
						wantUA = "codex_cli_rs/0.100.0 configured"
						wantVersion = "0.180.0"
						wantOriginator = "codex_cli_rs"
						wantFeatures = "static-beta"
					}
					if isWS {
						wantUA = "Go-http-client/1.1"
					}
					if h.Get("User-Agent") != wantUA || h.Get("Version") != wantVersion || h.Get("Originator") != wantOriginator || h.Get("X-Codex-Beta-Features") != wantFeatures {
						t.Errorf("actual product bundle=%v want UA=%q Version=%q Originator=%q features=%q", h, wantUA, wantVersion, wantOriginator, wantFeatures)
					}
					wantBeta := ""
					if isWS {
						wantBeta = "responses_websockets=2026-02-06"
					}
					if h.Get("OpenAI-Beta") != wantBeta {
						t.Errorf("actual beta=%q want %q", h.Get("OpenAI-Beta"), wantBeta)
					}
				})
			}
		}
	}
}

func TestCodexConvergenceFinalHeaderDuplicateRejected(t *testing.T) {
	for _, route := range []string{"http", "sse", "ws", "ws_stream", "compact"} {
		for _, source := range []string{"auth", "model"} {
			t.Run(route+"/"+source, func(t *testing.T) {
				var sends atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); w.WriteHeader(http.StatusBadRequest) }))
				defer server.Close()
				const duplicate = `{"session_id":"first","session_id":"second"}`
				model := "gpt-final-header-duplicate-" + source
				auth := codexIdentityIntegrationAuth(server.URL)
				if source == "auth" {
					auth.Attributes["header:X-Codex-Turn-Metadata"] = duplicate
				} else {
					reg := registry.GetGlobalRegistry()
					reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Codex-Turn-Metadata": duplicate}}}})
					defer reg.UnregisterClient(t.Name())
				}
				cfg := codexIdentityIntegrationConfig()
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
				if route == "compact" {
					opts.Alt = "responses/compact"
				}
				var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if strings.HasPrefix(route, "ws") {
					exec = NewCodexWebsocketsExecutor(cfg)
				}
				req := core.Request{Model: model, Payload: []byte(`{"model":"` + model + `","input":[{"role":"user","content":"hi"}]}`)}
				var err error
				if route == "sse" || route == "ws_stream" {
					_, err = exec.ExecuteStream(t.Context(), auth, req, opts)
				} else {
					_, err = exec.Execute(t.Context(), auth, req, opts)
				}
				var scoped interface {
					StatusCode() int
					IsRequestScoped() bool
				}
				if !errors.As(err, &scoped) || scoped.StatusCode() != http.StatusBadRequest || !scoped.IsRequestScoped() || !strings.Contains(err.Error(), "duplicate JSON key in turn metadata") {
					t.Errorf("expected request-scoped duplicate validation, got %v", err)
				}
				if sends.Load() != 0 {
					t.Errorf("late duplicate reached upstream %d times", sends.Load())
				}
			})
		}
	}
}

func TestCodexConvergenceFinalHeaderUnknownDuplicatesPreserved(t *testing.T) {
	for _, route := range []string{"http", "sse", "ws", "ws_stream", "compact"} {
		for _, source := range []string{"auth", "model"} {
			t.Run(route+"/"+source, func(t *testing.T) {
				const duplicate = `{"unknown":1,"unknown":2,"nested":{"extension":9007199254740993,"extension":9007199254740995}}`
				const completed = `{"type":"response.completed","response":{"id":"r-final-header","status":"completed","output":[]}}`
				var sends atomic.Int32
				wire := make(chan string, 1)
				isWS := strings.HasPrefix(route, "ws")
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sends.Add(1)
					select {
					case wire <- r.Header.Get("X-Codex-Turn-Metadata"):
					default:
						t.Error("unexpected additional request")
					}
					if isWS {
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() { _ = conn.Close() }()
						if _, _, errRead := conn.ReadMessage(); errRead != nil {
							t.Error(errRead)
							return
						}
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(completed)); errWrite != nil {
							t.Error(errWrite)
						}
						return
					}
					_, _ = io.Copy(io.Discard, r.Body)
					if route == "compact" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"r-final-header","object":"response.compaction","output":[]}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: "+completed+"\n\n")
				}))
				defer server.Close()
				model := "gpt-final-header-unknown-" + source
				auth := codexIdentityIntegrationAuth(server.URL)
				if source == "auth" {
					auth.Attributes["header:X-Codex-Turn-Metadata"] = duplicate
				} else {
					reg := registry.GetGlobalRegistry()
					reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Codex-Turn-Metadata": duplicate}}}})
					defer reg.UnregisterClient(t.Name())
				}
				cfg := codexIdentityIntegrationConfig()
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
				if route == "compact" {
					opts.Alt = "responses/compact"
				}
				var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if isWS {
					exec = NewCodexWebsocketsExecutor(cfg)
				}
				doc := ojson.NewDocString(`{"input":[{"role":"user","content":"hi"}]}`)
				_ = doc.Set("model", model)
				output := codexIdentityIntegrationRun(t, exec, t.Context(), auth, core.Request{Model: model, Payload: doc.Bytes()}, opts, route == "sse" || route == "ws_stream")
				if sends.Load() != 1 {
					t.Fatalf("model sends = %d, want 1", sends.Load())
				}
				if got := <-wire; got != duplicate {
					t.Errorf("final header changed: got %s, want %s", got, duplicate)
				}
				if !strings.Contains(string(output), `"id":"r-final-header"`) || (route != "compact" && !strings.Contains(string(output), `"status":"completed"`)) {
					t.Errorf("missing expected terminal response: %s", output)
				}
			})
		}
	}
}

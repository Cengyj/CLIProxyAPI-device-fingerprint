package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The manifest fixture deliberately requires a newer version than the official
// release. Ordinary production-like fixtures with a lower minimum hide a stale
// input-model lookup after suffix handling or a final model override.
func codexFinalModelVersionSource(t *testing.T, auth *cliproxyauth.Auth) *helps.CodexClientVersionSource {
	t.Helper()
	waits := make(chan struct{}, 2)
	source := helps.NewCodexClientVersionSource(t.Context(), helps.CodexClientVersionSourceOptions{
		FetchRelease: func(context.Context, *config.Config) (string, error) { return "rust-v0.210.0", nil },
		FetchManifest: func(context.Context, *config.Config, *cliproxyauth.Auth, string) ([]byte, error) {
			return []byte(`{"models":[{"slug":"gpt-5.6-sol","minimal_client_version":"0.777.0"},{"slug":"gpt-6-astra","minimal_client_version":"0.888.0"}]}`), nil
		},
		Wait: func(ctx context.Context, _ time.Duration) bool {
			select {
			case waits <- struct{}{}:
			case <-ctx.Done():
				return false
			}
			<-ctx.Done()
			return false
		},
	})
	t.Cleanup(source.Stop)
	source.Reconcile(1, codexIdentityIntegrationConfig(), []helps.CodexClientVersionInput{{Auth: auth}})
	for range 2 {
		select {
		case <-waits:
		case <-time.After(5 * time.Second):
			t.Fatal("version fixture workers did not publish their snapshots")
		}
	}
	if got := source.Snapshot(); got.Official() != "0.210.0" || got.Minimum("gpt-6-astra") != "0.888.0" {
		t.Fatalf("version fixture was not ready: %+v", got.Diagnostics())
	}
	return source
}

func TestCodexClientVersionUsesFinalModelActualSends(t *testing.T) {
	const highModel = "gpt-5.6-sol"
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream", "image", "image_stream"} {
		for _, sample := range []string{"plain", "suffix", "override", "override_suffix", "filter", "explicit_high", "off"} {
			isImage := strings.HasPrefix(route, "image")
			if isImage && sample == "suffix" {
				continue
			}
			t.Run(route+"/"+sample, func(t *testing.T) {
				isWS := strings.HasPrefix(route, "ws")
				stream := route == "sse" || strings.HasSuffix(route, "_stream")
				type capture struct {
					headers http.Header
					body    []byte
				}
				wire := make(chan capture, 1)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					output := `[]`
					if isImage {
						output = `[{"type":"image_generation_call","result":"AA=="}]`
					}
					terminal := `{"type":"response.completed","response":{"id":"final-model","status":"completed","output":` + output + `}}`
					if isWS {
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
						wire <- capture{r.Header.Clone(), body}
						_ = conn.WriteMessage(websocket.TextMessage, []byte(terminal))
						return
					}
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						return
					}
					wire <- capture{r.Header.Clone(), body}
					if route == "compact" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"final-model","object":"response.compaction","output":[]}`)
						return
					}
					if isImage && sample == "off" && !stream {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}]}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if isImage && sample == "off" {
						_, _ = io.WriteString(w, "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n\n")
						return
					}
					_, _ = io.WriteString(w, "data: "+terminal+"\n\n")
				}))
				defer server.Close()
				cfg, auth := codexIdentityIntegrationConfig(), codexIdentityIntegrationAuth(server.URL)
				cfg.CodexHeaderDefaults = config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.1.0 (Mac OS 26.3.1; arm64) review", Version: "0.1.0", Originator: "codex_cli_rs"}
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				model, wantModel, wantVersion := highModel, highModel, "0.777.0"
				if isImage {
					model = "gpt-image-2"
				}
				if sample == "suffix" {
					model += "(high)"
				}
				switch sample {
				case "override":
					cfg.Payload.Override[0].Params["model"] = "gpt-6-astra"
					wantModel, wantVersion = "gpt-6-astra", "0.888.0"
				case "override_suffix":
					cfg.Payload.Override[0].Params["model"] = "gpt-6-astra(high)"
					wantModel, wantVersion = "gpt-6-astra(high)", "0.210.0"
				case "filter":
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"model"}}}
					wantModel, wantVersion = "", "0.210.0"
				case "explicit_high":
					cfg.CodexHeaderDefaults.Version = "2.900.0"
					wantVersion = "2.900.0"
				case "off":
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					auth.Attributes["header:Version"] = "0.3.0"
					wantVersion = "0.3.0"
					if isImage {
						wantModel = model
					}
				}
				if isWS && sample != "off" && sample != "explicit_high" {
					// A connection handshake has no per-frame model requirement.
					wantVersion = "0.210.0"
				}
				source := codexFinalModelVersionSource(t, auth)
				var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg).WithClientVersionSource(source)
				if isWS {
					wsExec := NewCodexWebsocketsExecutor(cfg)
					wsExec.CodexExecutor.WithClientVersionSource(source)
					executor = wsExec
				}
				doc := ojson.NewDocString(`{"input":[{"role":"user","content":"verify final model"}],"reasoning":{"effort":"low"}}`)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
				if route == "compact" {
					opts.Alt = "responses/compact"
				}
				if isImage {
					doc = ojson.NewDocString(`{"prompt":"draw a circle"}`)
					opts = codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
				}
				if errSet := doc.Set("model", model); errSet != nil {
					t.Fatal(errSet)
				}
				codexIdentityIntegrationRun(t, executor, t.Context(), auth, core.Request{Model: model, Payload: doc.Bytes()}, opts, stream)
				select {
				case got := <-wire:
					body := ojson.ParseBytes(got.body)
					if actual := body.Get("model"); actual.Exists() != (wantModel != "") || actual.String() != wantModel {
						t.Fatalf("final model=%s want=%q body=%s", actual.Raw, wantModel, got.body)
					}
					if body.Get("audit").Raw != `["once"]` {
						t.Fatalf("final payload rules ran more than once or were skipped: %s", got.body)
					}
					if sample == "suffix" && body.Get("reasoning.effort").String() != "high" {
						t.Fatalf("model normalization lost the suffix effort: %s", got.body)
					}
					if got.headers.Get("Version") != wantVersion {
						t.Fatalf("Version=%q want=%q for actual model %q", got.headers.Get("Version"), wantVersion, wantModel)
					}
					if sample != "off" {
						wantUA := fmt.Sprintf("codex_cli_rs/%s (Mac OS 26.3.1; arm64) review", wantVersion)
						if sample == "explicit_high" {
							wantUA = cfg.CodexHeaderDefaults.UserAgent
						}
						if isWS {
							wantUA = "Go-http-client/1.1"
						}
						if got.headers.Get("User-Agent") != wantUA {
							t.Fatalf("User-Agent=%q want=%q", got.headers.Get("User-Agent"), wantUA)
						}
					}
				default:
					t.Fatal("no actual request captured")
				}
			})
		}
	}
}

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
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexIdentityImageFinalModelHeaders(t *testing.T) {
	const finalModel = "codex-identity-image-final"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: finalModel, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Thread-Id": "operator-final-thread", "X-Identity-Selected-Model": "final"}}}})
	defer reg.UnregisterClient(t.Name())
	for _, direct := range []bool{false, true} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("legacy_direct_model=%t/%s/stream=%t", direct, mode, stream), func(t *testing.T) {
					captured := make(chan codexIdentityIntegrationCapture, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
						w.Header().Set("Content-Type", "text/event-stream")
						if r.URL.Path == "/responses" {
							_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}],\"tool_usage\":{\"image_gen\":{\"total_tokens\":3}}}}\n\n")
						} else if stream {
							_, _ = io.WriteString(w, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\",\"usage\":{\"total_tokens\":3}}\n\n")
						} else {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"total_tokens":3}}`)
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.Payload = config.PayloadConfig{
						Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"model": finalModel, "audit.-1": "once"}}},
						Filter:   []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata", "prompt_cache_key"}}},
					}
					model := "custom-image"
					if mode != config.CodexConvergenceOff {
						model = "gpt-image-2.5"
					}
					if direct {
						model = "gpt-image-2"
					}
					doc := ojson.NewDocString(`{"prompt":"draw fixture","prompt_cache_key":"delete-cache"}`)
					_ = doc.Set("model", model)
					_ = doc.Set("stream", stream)
					opts := codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
					opts.Headers = codexIdentityIntegrationHeaders()
					beforeRules := helps.PayloadConfigEvaluationCount()
					output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), context.Background(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: model, Payload: doc.Bytes()}, opts, stream)
					wire := <-captured
					wantPath := "/responses"
					if mode == config.CodexConvergenceOff && direct {
						wantPath = "/images/generations"
					}
					if wire.path != wantPath {
						t.Errorf("image path = %q, want %q", wire.path, wantPath)
					}
					if got := helps.PayloadConfigEvaluationCount() - beforeRules; got != 1 {
						t.Errorf("payload evaluations = %d, want 1", got)
					}
					if ojson.GetBytes(wire.body, "model").String() != finalModel || ojson.GetBytes(wire.body, "audit").Raw != `["once"]` {
						t.Errorf("final model/append rule changed: %s", wire.body)
					}
					if ojson.GetBytes(wire.body, "client_metadata").Exists() || ojson.GetBytes(wire.body, "prompt_cache_key").Exists() {
						t.Error("filtered image fields restored")
					}
					wantThread, wantSelected := "operator-final-thread", "final"
					if mode == config.CodexConvergenceOff {
						wantThread, wantSelected = codexIdentityOriginalUUID, ""
					}
					if wire.headers.Get("Thread-Id") != wantThread || wire.headers.Get("X-Identity-Selected-Model") != wantSelected {
						t.Errorf("final model headers not selected: thread=%q selected=%q", wire.headers.Get("Thread-Id"), wire.headers.Get("X-Identity-Selected-Model"))
					}
					if !strings.Contains(string(output), `"AA=="`) || !strings.Contains(string(output), `"total_tokens":3`) {
						t.Errorf("image output/usage missing: %s", output)
					}
				})
			}
		}
	}
}

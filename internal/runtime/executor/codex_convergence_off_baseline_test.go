package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The off expectations come from 3a1c49d's compact/image prepareHeaders calls.
// Frozen public captures reproduced 80 image header differences in
// docs/codex-oauth-convergence/revalidation-20261203/ordinary-fields-recheck/
// acceptance/off-diagnostic/model-header-v2-differences.json.
// These receiver tests prevent the final-model improvement from changing off.
func TestCodexConvergenceOffBaselineModelHeaders(t *testing.T) {
	const sourceModel = "gpt-off-baseline-source"
	const finalModel = "gpt-off-baseline-final"
	const directModel = "gpt-image-2"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{
		{ID: sourceModel, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Baseline-Model": "original"}}},
		{ID: directModel, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Baseline-Model": "original"}}},
		{ID: finalModel, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Baseline-Model": "final"}}},
	})
	defer reg.UnregisterClient(t.Name())
	for _, mode := range []config.CodexConvergenceMode{"", config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, operation := range []string{"keep", "override", "delete"} {
			for _, route := range []string{"compact", "bridge", "direct-json", "direct-multipart"} {
				for _, stream := range []bool{false, true} {
					if route == "compact" && stream {
						continue
					}
					t.Run(fmt.Sprintf("mode=%s/%s/%s/stream=%t", mode, operation, route, stream), func(t *testing.T) {
						type capture struct {
							body              []byte
							header            http.Header
							contentType, path string
						}
						received := make(chan capture, 1)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							body, errRead := io.ReadAll(r.Body)
							if errRead != nil {
								t.Error(errRead)
								w.WriteHeader(http.StatusBadRequest)
								return
							}
							received <- capture{body, r.Header.Clone(), r.Header.Get("Content-Type"), r.URL.Path}
							if r.URL.Path == "/responses/compact" {
								w.Header().Set("Content-Type", "application/json")
								_, _ = io.WriteString(w, `{"id":"compact_baseline","object":"response.compaction","output":[],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
							} else if r.URL.Path == "/responses" {
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}],\"tool_usage\":{\"image_gen\":{\"total_tokens\":3}}}}\n\n")
							} else if stream {
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\",\"usage\":{\"total_tokens\":3}}\n\n")
							} else {
								w.Header().Set("Content-Type", "application/json")
								_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"total_tokens":3}}`)
							}
						}))
						defer server.Close()
						cfg := codexIdentityIntegrationConfig()
						cfg.Codex.IdentityConvergence.Mode = mode
						cfg.GPTImage2BaseModel = sourceModel
						models := []config.PayloadModelRule{{Name: "*"}}
						cfg.Payload = config.PayloadConfig{Override: []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once"}}}}
						if operation == "override" {
							cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: models, Params: map[string]any{"model": finalModel}})
						}
						if operation == "delete" {
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"model"}}}
						}
						model := sourceModel
						doc := ojson.NewDocString(`{"input":[{"role":"user","content":"history"}]}`)
						opts := core.Options{Alt: "responses/compact", SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Baseline-Model": {"client-default"}}}
						if route != "compact" {
							model = directModel
							if route == "bridge" {
								model = "custom-image"
								if mode == config.CodexConvergenceDevice {
									model = "gpt-image-2.5"
								}
							}
							doc = ojson.NewDocString(`{"prompt":"draw fixture"}`)
							opts = codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
							opts.Headers = http.Header{"X-Baseline-Model": {"client-default"}}
						}
						if errSet := doc.Set("model", model); errSet != nil {
							t.Fatal(errSet)
						}
						if errSet := doc.Set("stream", stream); errSet != nil {
							t.Fatal(errSet)
						}
						payload := doc.Bytes()
						if route == "direct-multipart" {
							var buffer bytes.Buffer
							writer := multipart.NewWriter(&buffer)
							for key, value := range map[string]string{"model": model, "prompt": "draw fixture"} {
								if errWrite := writer.WriteField(key, value); errWrite != nil {
									t.Fatal(errWrite)
								}
							}
							part, errPart := writer.CreateFormFile("image", "fixture.png")
							if errPart != nil {
								t.Fatal(errPart)
							}
							if _, errWrite := part.Write([]byte("synthetic-image")); errWrite != nil {
								t.Fatal(errWrite)
							}
							if errClose := writer.Close(); errClose != nil {
								t.Fatal(errClose)
							}
							payload = buffer.Bytes()
							opts.Headers.Set("Content-Type", writer.FormDataContentType())
							opts.Metadata[core.RequestPathMetadataKey] = codexImagesEditsPath
						}
						auth := codexIdentityIntegrationAuth(server.URL)
						auth.Attributes["header:X-Baseline-Model"] = "auth-default"
						output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), context.Background(), auth, core.Request{Model: model, Payload: payload}, opts, stream)
						wire := <-received
						wantHeader := "original"
						if mode == config.CodexConvergenceDevice {
							if operation == "override" {
								wantHeader = "final"
							}
							if operation == "delete" {
								wantHeader = "auth-default"
							}
						}
						if got := wire.header.Get("X-Baseline-Model"); got != wantHeader {
							t.Errorf("received model header = %q, want %q (off uses original model; device uses final payload)", got, wantHeader)
						}
						wantModel := sourceModel
						if strings.HasPrefix(route, "direct") && mode != config.CodexConvergenceDevice {
							wantModel = directModel
						}
						if operation == "override" {
							wantModel = finalModel
						}
						if operation == "delete" {
							wantModel = ""
						}
						gotModel := ""
						modelExists := false
						mediaType, parameters, errMedia := mime.ParseMediaType(wire.contentType)
						if errMedia != nil {
							t.Fatal(errMedia)
						}
						if mediaType == "multipart/form-data" {
							reader := multipart.NewReader(bytes.NewReader(wire.body), parameters["boundary"])
							for {
								part, errPart := reader.NextPart()
								if errPart == io.EOF {
									break
								}
								if errPart != nil {
									t.Fatal(errPart)
								}
								raw, errRead := io.ReadAll(part)
								if errRead != nil {
									t.Fatal(errRead)
								}
								if part.FormName() == "model" {
									gotModel = string(raw)
									modelExists = true
								}
								if errClose := part.Close(); errClose != nil {
									t.Fatal(errClose)
								}
							}
						} else {
							gotModel = ojson.GetBytes(wire.body, "model").String()
							modelExists = ojson.GetBytes(wire.body, "model").Exists()
							if ojson.GetBytes(wire.body, "audit").Raw != `["once"]` {
								t.Errorf("payload rule count differs: %s", wire.body)
							}
						}
						if operation == "delete" && modelExists {
							t.Error("final filtered model was restored")
						}
						if gotModel != wantModel {
							t.Errorf("received model = %q, want %q", gotModel, wantModel)
						}
						if route != "compact" && !strings.Contains(string(output), `"AA=="`) {
							t.Errorf("missing image result: %s", output)
						}
						if mode == config.CodexConvergenceDevice && route != "compact" && wire.path != "/responses" {
							t.Errorf("enabled image path = %q, want /responses", wire.path)
						}
						if route == "compact" && wire.path != "/responses/compact" {
							t.Errorf("wrong compact path: %s", wire.path)
						}
					})
				}
			}
		}
	}
}

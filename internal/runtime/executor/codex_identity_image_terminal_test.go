package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexIdentityImageStreamTerminal(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, state := range []string{"empty", "partial", "complete", "error", "malformed"} {
				t.Run(fmt.Sprintf("legacy_direct_model=%t/%s/%s", direct, mode, state), func(t *testing.T) {
					var sends atomic.Int32
					paths := make(chan string, 1)
					wantDirect := mode == config.CodexConvergenceOff && direct
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sends.Add(1)
						paths <- r.URL.Path
						w.Header().Set("Content-Type", "text/event-stream")
						payload := ""
						if r.URL.Path != "/responses" {
							switch state {
							case "partial":
								payload = `{"type":"image_generation.partial_image","b64_json":"AA=="}`
							case "complete":
								payload = `{"type":"image_generation.completed","b64_json":"AA=="}`
							case "error":
								payload = `{"type":"error","error":{"message":"fixture rejection"}}`
							case "malformed":
								payload = `{"type":"image_generation.completed"`
							}
						} else {
							switch state {
							case "partial":
								payload = `{"type":"response.image_generation_call.partial_image","partial_image_b64":"AA==","partial_image_index":0}`
							case "complete":
								payload = `{"type":"response.completed","response":{"status":"completed","output":[{"type":"image_generation_call","result":"AA==","output_format":"png"}]}}`
							case "error":
								payload = `{"type":"error","error":{"message":"fixture rejection","code":"invalid_request_error"}}`
							case "malformed":
								payload = `{"type":"response.created"`
							}
						}
						if payload != "" {
							// Split the event across writes and omit its trailing newline.
							_, _ = io.WriteString(w, "data: "+payload[:len(payload)/2])
							w.(http.Flusher).Flush()
							_, _ = io.WriteString(w, payload[len(payload)/2:])
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					model := "custom-image"
					if mode != config.CodexConvergenceOff {
						model = "gpt-image-2.5"
					}
					if direct {
						model = "gpt-image-2"
					}
					req := core.Request{Model: model, Payload: []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw a fixture","stream":true}`, model))}
					opts := codexOpenAIImageTestOptions(codexImagesGenerationsPath, true)
					result, errStream := NewCodexExecutor(cfg).ExecuteStream(context.Background(), codexIdentityIntegrationAuth(server.URL), req, opts)
					if errStream != nil {
						t.Fatal(errStream)
					}
					var errors []error
					var output strings.Builder
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							errors = append(errors, chunk.Err)
						}
						output.Write(chunk.Payload)
					}
					incomplete := state == "empty" || state == "partial" || state == "malformed"
					wantFailure := mode != config.CodexConvergenceOff && incomplete || !wantDirect && state == "error"
					if (len(errors) > 0) != wantFailure {
						t.Fatalf("errors=%v, wantFailure=%t output=%s", errors, wantFailure, output.String())
					}
					if wantFailure && incomplete {
						if len(errors) != 1 || !strings.Contains(errors[0].Error(), "disconnected before completion") {
							t.Fatalf("missing precise incomplete terminal: %v", errors)
						}
					}
					if state == "complete" && !strings.Contains(output.String(), "AA==") {
						t.Fatalf("image data lost: %s", output.String())
					}
					if wantDirect && state == "error" && !strings.Contains(output.String(), "fixture rejection") {
						t.Fatal("upstream rejection not forwarded")
					}
					wantPath := "/responses"
					if wantDirect {
						wantPath = "/images/generations"
					}
					if path := <-paths; path != wantPath {
						t.Errorf("image path = %q, want %q", path, wantPath)
					}
					if sends.Load() != 1 {
						t.Fatalf("stream replayed %d times", sends.Load())
					}
				})
			}
		}
	}
}

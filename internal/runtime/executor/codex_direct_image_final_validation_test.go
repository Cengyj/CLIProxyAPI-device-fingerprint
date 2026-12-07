package executor

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexDirectImageFinalValidationBoundary(t *testing.T) {
	for _, scope := range []string{"device", "device_without_subject", "off", "api_key"} {
		for _, stream := range []bool{false, true} {
			for _, multipartInput := range []bool{false, true} {
				for _, stage := range []string{"valid", "original_duplicate", "final_duplicate", "final_delete"} {
					if multipartInput && stage == "original_duplicate" {
						// Multipart scalar repetition is not a duplicate JSON member.
						continue
					}
					t.Run(fmt.Sprintf("%s/stream=%t/multipart=%t/%s", scope, stream, multipartInput, stage), func(t *testing.T) {
						var sends atomic.Int32
						captured := make(chan []byte, 1)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							sends.Add(1)
							body, errRead := io.ReadAll(r.Body)
							if errRead != nil {
								t.Error(errRead)
							}
							captured <- body
							if r.URL.Path != "/images/edits" {
								t.Errorf("stored references used %q, want direct Images", r.URL.Path)
							}
							if stream {
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\",\"usage\":{\"input_tokens\":2,\"output_tokens\":3,\"total_tokens\":5}}\n\n")
							} else {
								w.Header().Set("Content-Type", "application/json")
								_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}`)
							}
						}))
						defer server.Close()

						cfg := codexIdentityIntegrationConfig()
						auth := codexIdentityIntegrationAuth(server.URL)
						device := strings.HasPrefix(scope, "device")
						if scope == "device_without_subject" {
							auth.ID = ""
							auth.Metadata = map[string]any{"access_token": "synthetic-token"}
						} else if scope == "off" {
							cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
						} else if scope == "api_key" {
							auth.Attributes["api_key"] = "synthetic-key"
						}
						models := []config.PayloadModelRule{{Name: "*"}}
						cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "prompt": "operator-final"}}}
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata.thread_id"}}}
						if stage == "final_duplicate" {
							cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: models, Params: map[string]any{"client_metadata": `{"session_id":"first","session_id":"second"}`}}}
						}
						if stage == "final_delete" {
							cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "prompt")
						}
						metadata := `{"session_id":"client-session","thread_id":"client-thread"}`
						if stage == "original_duplicate" {
							metadata = `{"session_id":"first","session_id":"second"}`
						}
						body := []byte(`{"model":"gpt-image-2","prompt":"original","images":[{"file_id":"file-source"}],"mask":{"file_id":"file-mask"},"client_metadata":` + metadata + `}`)
						opts := codexOpenAIImageTestOptions(codexImagesEditsPath, stream)
						opts.Headers = http.Header{"Content-Type": {"application/json"}}
						if multipartInput {
							var buffer bytes.Buffer
							writer := multipart.NewWriter(&buffer)
							for _, field := range [][2]string{{"model", "gpt-image-2"}, {"prompt", "original"}, {"images.0.file_id", "file-source"}, {"mask[file_id]", "file-mask"}, {"client_metadata.session_id", "client-session"}, {"client_metadata.thread_id", "client-thread"}} {
								if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
									t.Fatal(errWrite)
								}
							}
							if errClose := writer.Close(); errClose != nil {
								t.Fatal(errClose)
							}
							body = buffer.Bytes()
							opts.Headers.Set("Content-Type", writer.FormDataContentType())
						}
						req := core.Request{Model: "gpt-image-2", Payload: body}
						original := bytes.Clone(body)
						executor := NewCodexExecutor(cfg)
						beforeRules := helps.PayloadConfigEvaluationCount()
						var errExecute error
						var result []byte
						if stream {
							var response *core.StreamResult
							response, errExecute = executor.ExecuteStream(t.Context(), auth, req, opts)
							if errExecute == nil {
								for chunk := range response.Chunks {
									if chunk.Err != nil {
										errExecute = chunk.Err
									}
									result = append(result, chunk.Payload...)
								}
							}
						} else {
							var response core.Response
							response, errExecute = executor.Execute(t.Context(), auth, req, opts)
							result = response.Payload
						}
						wantReject := device && strings.HasSuffix(stage, "duplicate")
						wantRules := int64(1)
						if wantReject && stage == "original_duplicate" {
							wantRules = 0
						}
						if gotRules := helps.PayloadConfigEvaluationCount() - beforeRules; gotRules != wantRules {
							t.Fatalf("final rules evaluated %d times, want %d", gotRules, wantRules)
						}
						if !bytes.Equal(body, original) {
							t.Fatal("request preparation mutated shared original input")
						}
						if wantReject {
							status, statusOK := errExecute.(interface{ StatusCode() int })
							local, localOK := errExecute.(interface{ IsLocalRequestValidation() bool })
							if errExecute == nil || !statusOK || status.StatusCode() != http.StatusBadRequest || !localOK || !local.IsLocalRequestValidation() || !strings.Contains(errExecute.Error(), "duplicate JSON key") || sends.Load() != 0 {
								t.Fatalf("duplicate must stop locally before sending: error=%v sends=%d", errExecute, sends.Load())
							}
							return
						}
						if errExecute != nil || sends.Load() != 1 || !strings.Contains(string(result), "AA==") {
							t.Fatalf("direct result: error=%v sends=%d body=%s", errExecute, sends.Load(), result)
						}
						wire := <-captured
						if ojson.GetBytes(wire, "audit").Raw != `["once"]` || ojson.GetBytes(wire, "client_metadata.thread_id").Exists() {
							t.Fatalf("final append or deletion changed: %s", wire)
						}
						if (stage == "final_delete" && ojson.GetBytes(wire, "prompt").Exists()) || (stage != "final_delete" && ojson.GetBytes(wire, "prompt").String() != "operator-final") {
							t.Fatalf("final prompt override/deletion changed: %s", wire)
						}
						if ojson.GetBytes(wire, "images").Raw != `[{"file_id":"file-source"}]` || ojson.GetBytes(wire, "mask.file_id").String() != "file-mask" {
							t.Fatalf("stored media lost: %s", wire)
						}
						if stage == "final_duplicate" && !strings.Contains(string(wire), `"session_id":"first","session_id":"second"`) {
							t.Fatalf("excluded branch changed final raw override: %s", wire)
						}
					})
				}
			}
		}
	}
}

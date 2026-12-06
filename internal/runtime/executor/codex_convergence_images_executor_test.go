package executor

import (
	"bytes"
	"context"
	"errors"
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

func TestCodexConvergenceImagesMultipartSourcePresenceRulesRemainFinal(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			for _, instructionRule := range []string{"override", "delete"} {
				t.Run(fmt.Sprintf("%s/stream=%t/%s", mode, stream, instructionRule), func(t *testing.T) {
					var input bytes.Buffer
					writer := multipart.NewWriter(&input)
					for _, field := range [][2]string{{"model", "gpt-image-2"}, {"prompt", "edit source fixture"}, {"quality", "high"}, {"n", "1"}} {
						if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
							t.Fatal(errWrite)
						}
					}
					for _, field := range []string{"image", "mask"} {
						part, errPart := writer.CreateFormFile(field, field+".png")
						if errPart != nil {
							t.Fatal(errPart)
						}
						if _, errWrite := part.Write([]byte{0, 1, 2}); errWrite != nil {
							t.Fatal(errWrite)
						}
					}
					if errClose := writer.Close(); errClose != nil {
						t.Fatal(errClose)
					}
					var sends atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sends.Add(1)
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						doc := ojson.NewDoc(body)
						if doc.Get("audit").Raw != `["once"]` || doc.Get("quality").Exists() || doc.Get("tools.0.quality").Exists() {
							t.Errorf("final append or filter failed: %s", body)
						}
						if instructionRule == "delete" && doc.Get("instructions").Exists() || instructionRule == "override" && doc.Get("instructions").String() != "operator-final" {
							t.Errorf("final instructions changed: %s", body)
						}
						if mode == config.CodexConvergenceDevice {
							if doc.Get("prompt").Exists() {
								t.Errorf("default restored prompt already supplied in source multipart: %s", body)
							}
							if r.URL.Path != "/responses" || doc.Get("tools.0.action").String() != "edit" || doc.Get("input.0.content.1.image_url").String() != "data:application/octet-stream;base64,AAEC" || doc.Get("tools.0.input_image_mask.image_url").String() != "data:application/octet-stream;base64,AAEC" {
								t.Errorf("prepared image or mask changed: %s %s", r.URL.Path, body)
							}
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"source-image\",\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}]}}\n\n")
						} else if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\"}\n\n")
						} else {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}]}`)
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.DisableImageGeneration = config.DisableImageGenerationOff
					models := []config.PayloadModelRule{{Name: "*"}}
					cfg.Payload = config.PayloadConfig{
						Default:  []config.PayloadRule{{Models: models, Params: map[string]any{"prompt": "must-not-default-supplied-prompt"}}},
						Override: []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "instructions": "operator-final"}}},
						Filter:   []config.PayloadFilterRule{{Models: models, Params: []string{"quality", "tools.0.quality"}}},
					}
					if instructionRule == "delete" {
						cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "instructions")
					}
					opts := codexOpenAIImageTestOptions(codexImagesEditsPath, stream)
					opts.Headers = http.Header{"Content-Type": {writer.FormDataContentType()}}
					req := core.Request{Model: "gpt-image-2", Payload: input.Bytes()}
					before := helps.PayloadConfigEvaluationCount()
					output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), t.Context(), codexIdentityIntegrationAuth(server.URL), req, opts, stream)
					if sends.Load() != 1 || helps.PayloadConfigEvaluationCount()-before != 1 || !bytes.Contains(output, []byte("AA==")) {
						t.Fatalf("send/finalizer/terminal mismatch: sends=%d rules=%d body=%s", sends.Load(), helps.PayloadConfigEvaluationCount()-before, output)
					}
				})
			}
		}
	}
}

func TestCodexConvergenceImagesBatchUsesReferenceWireAndOneFinalizerPerImage(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			for _, count := range []int{1, 2, 4} {
				t.Run(fmt.Sprintf("%s/stream=%t/n=%d", mode, stream, count), func(t *testing.T) {
					var sends atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						index := sends.Add(1)
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						if r.URL.Path != "/responses" || ojson.GetBytes(body, "audit").Raw != `["once"]` {
							t.Errorf("wrong route or repeated finalizer: %s %s", r.URL.Path, body)
						}
						for _, path := range []string{"n", "client_metadata", "prompt_cache_key", "tools.0.size", "tools.0.input_fidelity"} {
							if ojson.GetBytes(body, path).Exists() {
								t.Errorf("unexpected final field %s", path)
							}
						}
						if ojson.GetBytes(body, "input.0.content.0.text").String() != "draw a fixture\n\nPreferred image size: 1024x1024." || ojson.GetBytes(body, "tools.0.style").String() != "vivid" || ojson.GetBytes(body, "tools.0.quality").String() != "high" {
							t.Errorf("reference image fields differ: %s", body)
						}
						if ojson.GetBytes(body, "reasoning.effort").String() != "low" {
							t.Error("user final effort override was lost")
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"image-%d\",\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\",\"revised_prompt\":\"image-%d\",\"output_format\":\"png\"}],\"tool_usage\":{\"image_gen\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}}\n\n", index, index)
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.DisableImageGeneration = config.DisableImageGenerationOff
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.Payload = config.PayloadConfig{
						Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once", "reasoning.effort": "low"}}},
						Filter:   []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata", "prompt_cache_key"}}},
					}
					raw := fmt.Sprintf(`{"model":"gpt-image-2","prompt":"draw a fixture","n":%d,"size":"1024x1024","quality":" HIGH ","style":"vivid","input_fidelity":"high","stream":%t}`, count, stream)
					opts := codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
					opts.Headers = codexIdentityIntegrationHeaders()
					before := helps.PayloadConfigEvaluationCount()
					output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), t.Context(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-image-2", Payload: []byte(raw)}, opts, stream)
					if sends.Load() != int32(count) || helps.PayloadConfigEvaluationCount()-before != int64(count) {
						t.Fatalf("sends=%d rule evaluations=%d, want %d", sends.Load(), helps.PayloadConfigEvaluationCount()-before, count)
					}
					if stream {
						if strings.Count(string(output), `"type":"image_generation.completed"`) != count {
							t.Fatalf("missing per-image terminal: %s", output)
						}
					} else if len(ojson.GetBytes(output, "data").Array()) != count || ojson.GetBytes(output, "usage.total_tokens").Int() != int64(3*count) {
						t.Fatalf("batch image/usage aggregation lost data: %s", output)
					}
				})
			}
		}
	}
}

func TestCodexConvergenceImageBatchFailureIsNotReplayable(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if sends.Add(1) == 2 {
					http.Error(w, "second image rejected", http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}]}}\n\n")
			}))
			defer server.Close()
			exec := NewCodexExecutor(codexIdentityIntegrationConfig())
			opts := codexOpenAIImageTestOptions(codexImagesGenerationsPath, stream)
			req := core.Request{Model: "gpt-image-2", Payload: []byte(`{"model":"gpt-image-2","prompt":"draw","n":4}`)}
			var failure error
			if stream {
				result, err := exec.ExecuteStream(t.Context(), codexIdentityIntegrationAuth(server.URL), req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						failure = chunk.Err
					}
				}
			} else {
				_, failure = exec.Execute(t.Context(), codexIdentityIntegrationAuth(server.URL), req, opts)
			}
			var requestError interface {
				IsRequestStop() bool
				IsRequestScoped() bool
			}
			if !errors.As(failure, &requestError) || !requestError.IsRequestStop() || !requestError.IsRequestScoped() || sends.Load() != 2 {
				t.Fatalf("batch can be replayed or continued: sends=%d err=%v", sends.Load(), failure)
			}
		})
	}
}

func TestCodexConvergenceImageBatchCancellationStopsNextImage(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.image_generation_call.partial_image\",\"partial_image_b64\":\"AA==\",\"partial_image_index\":0}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	exec := NewCodexExecutor(codexIdentityIntegrationConfig())
	result, err := exec.ExecuteStream(ctx, codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-image-2", Payload: []byte(`{"model":"gpt-image-2","prompt":"draw","n":4}`)}, codexOpenAIImageTestOptions(codexImagesGenerationsPath, true))
	if err != nil {
		t.Fatal(err)
	}
	for range result.Chunks {
		cancel()
	}
	if sends.Load() != 1 {
		t.Fatalf("canceled batch issued %d image requests", sends.Load())
	}
}

func TestCodexConvergenceImageStoredFileReferencesRetainDirectCapability(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				body, _ := io.ReadAll(r.Body)
				if r.URL.Path != "/images/edits" || ojson.GetBytes(body, "images.0.file_id").String() != "file-source" || ojson.GetBytes(body, "mask.file_id").String() != "file-mask" {
					t.Errorf("stored media reference was lost: %s %s", r.URL.Path, body)
				}
				if ojson.GetBytes(body, "audit").Raw != `["once"]` {
					t.Errorf("direct media finalizer changed: %s", body)
				}
				if mode != config.CodexConvergenceOff && r.Header.Get("X-Codex-Installation-Id") != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
					t.Error("direct capability missed the reference installation vector")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}]}`)
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = mode
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
			opts := codexOpenAIImageTestOptions(codexImagesEditsPath, false)
			opts.Headers = codexIdentityIntegrationHeaders()
			opts.Headers.Set("X-Codex-Installation-Id", "client-installation")
			req := core.Request{Model: "gpt-image-2", Payload: []byte(`{"model":"gpt-image-2","prompt":"edit","images":[{"file_id":"file-source"}],"mask":{"file_id":"file-mask"}}`)}
			response, err := NewCodexExecutor(cfg).Execute(t.Context(), codexIdentityIntegrationAuth(server.URL), req, opts)
			if err != nil || sends.Load() != 1 || !strings.Contains(string(response.Payload), "AA==") {
				t.Fatalf("direct media failed: sends=%d err=%v response=%s", sends.Load(), err, response.Payload)
			}
		})
	}
}

func TestCodexConvergenceImageModelKeepsReferenceSpellingAndMainRouting(t *testing.T) {
	for _, tc := range []struct{ body, route, want string }{
		{"gpt-image-2", "gpt-image-2", "gpt-image-2"},
		{"GPT-IMAGE-2", "gpt-image-2", "GPT-IMAGE-2"},
		{"codex/gpt-image-2", "codex/gpt-image-2", "gpt-image-2"},
		{"image-alias", "gpt-image-2.5", "gpt-image-2.5"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			exec := NewCodexExecutor(codexIdentityIntegrationConfig())
			req := core.Request{Model: tc.route, Payload: []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw"}`, tc.body))}
			prepared, _, err := exec.prepareConvergedOpenAIImage(codexIdentityIntegrationAuth("http://unused.invalid"), req, codexOpenAIImageTestOptions(codexImagesGenerationsPath, false), false)
			if err != nil {
				t.Fatal(err)
			}
			if got := prepared.Doc.Get("tools.0.model").String(); got != tc.want {
				t.Fatalf("tool model=%q, want %q", got, tc.want)
			}
		})
	}
}

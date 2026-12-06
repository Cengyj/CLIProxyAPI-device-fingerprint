package openai

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const promptBoundaryAlias = "fixture-prompt-boundary-image"

func newPromptBoundaryHarness(t *testing.T, cfg *config.Config, auths []*coreauth.Auth, stream bool) *indexedImageHarness {
	t.Helper()
	h := newIndexedImageHarness(t, cfg, auths, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == "/responses" {
			writeIndexedImageCompletion(w)
			return
		}
		if stream {
			prefix := "image_edit"
			if r.URL.Path == "/images/generations" {
				prefix = "image_generation"
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"%s.completed\",\"b64_json\":\"AA==\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}\n\n", prefix)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	})
	h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: promptBoundaryAlias}}})
	for _, auth := range auths {
		models := []*registry.ModelInfo{
			{ID: promptBoundaryAlias, Object: "model", OwnedBy: auth.Provider, Type: auth.Provider},
			{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
			{ID: "gpt-5.4", Object: "model", OwnedBy: "openai", Type: "codex"},
		}
		if auth.Provider == "codex" {
			// Match real published OAuth alias metadata, not an image-type shortcut.
			models[0] = &registry.ModelInfo{ID: promptBoundaryAlias, SourceModelID: "gpt-image-2", MetadataModelID: "gpt-image-2", OAuthAlias: promptBoundaryAlias, OAuthAliasSource: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"}
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, models)
		h.manager.RefreshSchedulerEntry(auth.ID)
	}
	return h
}

func promptBoundaryWire(t *testing.T, format, model string, stream, direct bool, prompts []string) ([]byte, string) {
	t.Helper()
	if format == "multipart" {
		fields := [][2]string{{"model", model}, {"stream", fmt.Sprint(stream)}}
		for _, prompt := range prompts {
			fields = append(fields, [2]string{"prompt", prompt})
		}
		if direct {
			fields = append(fields, [2]string{"images.0.file_id", "file-source"}, [2]string{"mask[file_id]", "file-mask"})
		}
		return indexedImageMultipart(t, fields, []indexedImageUpload{{field: "image[0]", data: []byte{1}}})
	}
	doc := ojson.NewDocString(`{"images":[{"image_url":"data:application/octet-stream;base64,AQ=="}]}`)
	_ = doc.Set("model", model)
	_ = doc.Set("stream", stream)
	if len(prompts) > 0 {
		_ = doc.Set("prompt", prompts[0])
	}
	if direct {
		_ = doc.SetRaw("images", `[{"file_id":"file-source"},{"image_url":"data:application/octet-stream;base64,AQ=="}]`)
		_ = doc.SetRaw("mask", `{"file_id":"file-mask"}`)
	}
	return doc.Bytes(), "application/json"
}

func assertPromptBoundaryRejection(t *testing.T, response *httptest.ResponseRecorder, sends []indexedImageCapture) {
	t.Helper()
	if response.Code != http.StatusBadRequest || len(sends) != 0 {
		t.Fatalf("missing prompt must stop before model send: status=%d sends=%+v body=%s", response.Code, sends, response.Body.String())
	}
	message := ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String()
	if message != "prompt is required" && message != "Invalid request: prompt is required" {
		t.Fatalf("wrong rejection cause: %s", response.Body.String())
	}
	if ojson.GetBytesNoCopy(response.Body.Bytes(), "error.type").String() != "invalid_request_error" {
		t.Fatalf("wrong request error type: %s", response.Body.String())
	}
}

func assertPromptBoundarySend(t *testing.T, sent indexedImageCapture, direct bool, expectedPrompt string) {
	t.Helper()
	doc := ojson.NewDoc(sent.body)
	if direct {
		if sent.path != "/images/edits" || doc.Get("model").String() != "gpt-image-2" || doc.Get("images.0.file_id").String() != "file-source" || doc.Get("images.1.image_url").String() != "data:application/octet-stream;base64,AQ==" || doc.Get("mask.file_id").String() != "file-mask" || doc.Get("prompt").String() != expectedPrompt {
			t.Fatalf("direct image model, source or prompt changed: %s %s", sent.path, sent.body)
		}
	} else if sent.path != "/responses" || doc.Get("model").String() != "gpt-5.4" || doc.Get("tools.0.model").String() != "gpt-image-2" || doc.Get("tools.0.action").String() != "edit" || doc.Get("input.0.content.0.text").String() != expectedPrompt || doc.Get("input.0.content.1.image_url").String() != "data:application/octet-stream;base64,AQ==" {
		t.Fatalf("bridge model, source or prompt changed: %s %s", sent.path, sent.body)
	}
	if doc.Get("audit").Raw != `["once"]` {
		t.Fatalf("final payload was not applied exactly once: %s", sent.body)
	}
}

func TestCodexDeviceImagePromptBoundary(t *testing.T) {
	prompts := []struct {
		name   string
		values []string
		valid  bool
	}{
		{"valid", []string{"edit source image"}, true},
		{"missing", nil, false},
		{"empty", []string{""}, false},
		{"blank", []string{" \t\r\n "}, false},
	}
	for _, format := range []string{"json", "multipart"} {
		for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
			for _, stream := range []bool{false, true} {
				for _, direct := range []bool{false, true} {
					for _, prompt := range prompts {
						t.Run(fmt.Sprintf("%s/%s/stream=%t/direct=%t/%s", format, model, stream, direct, prompt.name), func(t *testing.T) {
							cfg := indexedImageConfig(config.CodexConvergenceDevice)
							cfg.Payload.Default = nil
							cfg.Payload.Override[0].Params["quality"] = "final-quality"
							cfg.Payload.Filter[0].Params = nil
							current := &coreauth.Auth{Provider: "codex"}
							h := newPromptBoundaryHarness(t, cfg, []*coreauth.Auth{current}, stream)
							wire, contentType := promptBoundaryWire(t, format, model, stream, direct, prompt.values)
							original := bytes.Clone(wire)
							response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
							if !prompt.valid {
								assertPromptBoundaryRejection(t, response, h.sent())
								wire, contentType = promptBoundaryWire(t, format, model, stream, direct, []string{"edit source image"})
								response = performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
							}
							assertIndexedImageTerminal(t, response, stream)
							sent := h.sent()
							if len(sent) != 1 {
								t.Fatalf("expected only the valid request to send: %+v", sent)
							}
							assertPromptBoundarySend(t, sent[0], direct, "edit source image")
							if prompt.valid && !bytes.Equal(wire, original) {
								t.Fatal("shared request source changed")
							}
						})
					}
				}
			}
		}
	}
}

func TestCodexDeviceImagePromptFinalRules(t *testing.T) {
	for _, format := range []string{"json", "multipart"} {
		for _, stream := range []bool{false, true} {
			for _, direct := range []bool{false, true} {
				for _, rule := range []string{"default cannot supply missing input", "delete valid prompt", "override valid prompt"} {
					t.Run(fmt.Sprintf("%s/stream=%t/direct=%t/%s", format, stream, direct, rule), func(t *testing.T) {
						cfg := indexedImageConfig(config.CodexConvergenceDevice)
						field := "prompt"
						if !direct {
							field = "input.0.content.0.text"
						}
						prompts := []string{"original prompt"}
						switch rule {
						case "default cannot supply missing input":
							prompts = nil
						case "delete valid prompt":
							cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, field)
						case "override valid prompt":
							cfg.Payload.Override[0].Params[field] = "operator final prompt"
						}
						h := newPromptBoundaryHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, stream)
						wire, contentType := promptBoundaryWire(t, format, promptBoundaryAlias, stream, direct, prompts)
						response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
						if prompts == nil {
							assertPromptBoundaryRejection(t, response, h.sent())
							return
						}
						assertIndexedImageTerminal(t, response, stream)
						sent := h.sent()
						if len(sent) != 1 {
							t.Fatalf("final rule request sends=%d", len(sent))
						}
						got := ojson.NewDoc(sent[0].body)
						if got.Get("audit").Raw != `["once"]` || rule == "delete valid prompt" && got.Get(field).Exists() || rule == "override valid prompt" && got.Get(field).String() != "operator final prompt" {
							t.Fatalf("final payload rule was repeated, restored or overwritten: %s", sent[0].body)
						}
					})
				}
			}
		}
	}
}

func TestCodexDeviceImagePromptUsesSelectedScope(t *testing.T) {
	policies := []struct {
		name     string
		global   config.CodexConvergenceMode
		auth     *coreauth.Auth
		decoy    bool
		device   bool
		selected bool
	}{
		{"default off", "", &coreauth.Auth{Provider: "codex"}, false, false, false},
		{"explicit off", config.CodexConvergenceOff, &coreauth.Auth{Provider: "codex"}, false, false, false},
		{"credential device", config.CodexConvergenceOff, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}}, false, true, true},
		{"credential off", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}, false, false, true},
		{"null inherits", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: nil}}, false, true, true},
		{"empty inherits", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: " "}}, false, true, true},
		{"selected off beside device", config.CodexConvergenceOff, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}, true, false, true},
		{"selected API key beside device", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Attributes: map[string]string{"api_key": "fixture-key"}}, true, false, true},
		{"selected other provider beside device", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "openai-compatibility", Attributes: map[string]string{"api_key": "fixture-key", "compat_name": "openai-compatibility", "provider_key": "openai-compatibility"}}, true, false, true},
		{"SIWC data image uses outer OAuth", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "fixture-siwc"}}}, false, true, true},
	}
	for _, policy := range policies {
		for _, format := range []string{"json", "multipart"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", policy.name, format, stream), func(t *testing.T) {
					primary := policy.auth.Clone()
					if primary.Attributes == nil {
						primary.Attributes = map[string]string{}
					}
					primary.Attributes["priority"] = "100"
					auths := []*coreauth.Auth{primary}
					if policy.decoy {
						auths = append(auths, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}})
					}
					h := newPromptBoundaryHarness(t, indexedImageConfig(policy.global), auths, stream)
					wire, contentType := promptBoundaryWire(t, format, promptBoundaryAlias, stream, true, nil)
					response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
					if policy.device {
						assertPromptBoundaryRejection(t, response, h.sent())
					} else {
						assertUnsupportedImagesModelResponse(t, response, promptBoundaryAlias)
						if len(h.sent()) != 0 {
							t.Fatal("excluded alias sent a model request")
						}
					}
					picks := h.selector.selected()
					if policy.selected && (len(picks) != 1 || picks[0] != primary.ID) || !policy.selected && len(picks) != 0 {
						t.Fatalf("validation selected another credential or changed ingress priority: %v", picks)
					}
				})
			}
		}
	}
}

func TestCodexDeviceImagePromptStopsCredentialRetryAndRecovers(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, action := range []string{"continue", "continue-and-cooldown"} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, action), func(t *testing.T) {
				auths := []*coreauth.Auth{
					{Provider: "codex", Metadata: map[string]any{"request_scoped_errors": []config.RequestScopedErrorRule{{Status: 400, Match: []string{"prompt is required"}, Action: action}}}},
					{Provider: "codex"},
				}
				h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), auths, stream)
				h.manager.SetRetryConfig(3, 0, 0)
				wire, contentType := promptBoundaryWire(t, "json", promptBoundaryAlias, stream, true, nil)
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				assertPromptBoundaryRejection(t, response, h.sent())
				picks := h.selector.selected()
				if len(picks) != 1 || picks[0] != auths[0].ID {
					t.Fatalf("request-local invalid input retried across credentials: %v", picks)
				}
				current, ok := h.manager.GetByID(auths[0].ID)
				if !ok {
					t.Fatal("selected credential disappeared after invalid input")
				}
				if current.Unavailable || !current.NextRetryAfter.IsZero() {
					t.Fatalf("invalid prompt cooled down credential: status=%s unavailable=%t retryAfter=%v", current.Status, current.Unavailable, current.NextRetryAfter)
				}
				for model, state := range current.ModelStates {
					if state != nil && (state.Unavailable || !state.NextRetryAfter.IsZero()) {
						t.Fatalf("invalid prompt cooled down model %s: %+v", model, state)
					}
				}
				wire, contentType = promptBoundaryWire(t, "json", promptBoundaryAlias, stream, true, []string{"edit source image"})
				recovery := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				assertIndexedImageTerminal(t, recovery, stream)
				picks = h.selector.selected()
				if len(picks) != 2 || picks[1] != auths[0].ID || len(h.sent()) != 1 {
					t.Fatalf("next valid request did not recover on same credential: picks=%v sends=%d", picks, len(h.sent()))
				}
				assertPromptBoundarySend(t, h.sent()[0], true, "edit source image")
			})
		}
	}
}

func TestCodexDeviceImagePromptRepeatedMultipartScalar(t *testing.T) {
	for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
		for _, stream := range []bool{false, true} {
			for _, prompts := range [][]string{{"", "later valid prompt"}, {" \t ", "later valid prompt"}} {
				t.Run(fmt.Sprintf("%s/stream=%t/first=%q", model, stream, prompts[0]), func(t *testing.T) {
					h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, stream)
					wire, contentType := promptBoundaryWire(t, "multipart", model, stream, true, prompts)
					response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
					assertPromptBoundaryRejection(t, response, h.sent())
				})
			}
		}
	}
}

func TestCodexDeviceStoredMaskRequiresImage(t *testing.T) {
	for _, format := range []string{"json", "multipart"} {
		for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", format, model, stream), func(t *testing.T) {
					h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, stream)
					doc := ojson.NewDocString(`{"prompt":"edit source image","mask":{"file_id":"file-mask"}}`)
					_ = doc.Set("model", model)
					_ = doc.Set("stream", stream)
					wire, contentType := doc.Bytes(), "application/json"
					if format == "multipart" {
						wire, contentType = indexedImageMultipart(t, [][2]string{{"model", model}, {"stream", fmt.Sprint(stream)}, {"prompt", "edit source image"}, {"mask[file_id]", "file-mask"}}, nil)
					}
					response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
					if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || !strings.Contains(response.Body.String(), "image") || !strings.Contains(response.Body.String(), "required") {
						t.Fatalf("mask cannot supply edit source image: status=%d sends=%+v body=%s", response.Code, h.sent(), response.Body.String())
					}
				})
			}
		}
	}
}

func TestCodexDeviceImageEditSourceBeforeFinalPayload(t *testing.T) {
	shapes := []struct {
		name   string
		images string
		valid  bool
	}{
		{"empty list", `[]`, false},
		{"empty object", `[{}]`, false},
		{"empty references", `[{"file_id":" "},{"image_url":""}]`, false},
		{"nonstring references", `[{"file_id":null},{"image_url":42}]`, false},
		{"empty inline image", `[{"image_url":"data:image/png;base64,"}]`, false},
		{"stored source", `[{"file_id":"file-source"}]`, true},
		{"stored source beside empty inline image", `[{"image_url":"data:image/png;base64,"},{"file_id":"file-source"}]`, true},
		{"uploaded source", `[{"image_url":"data:application/octet-stream;base64,AQ=="}]`, true},
	}
	for _, shape := range shapes {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", shape.name, stream), func(t *testing.T) {
				cfg := indexedImageConfig(config.CodexConvergenceDevice)
				// The final default may not create the required original edit source.
				cfg.Payload.Default[0].Params["images"] = []any{map[string]any{"file_id": "operator-default"}}
				if shape.valid {
					// Once valid input is accepted, a final deletion must remain final.
					cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "images")
				}
				h := newPromptBoundaryHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, stream)
				doc := ojson.NewDocString(`{"prompt":"edit source image","mask":{"file_id":"file-mask"}}`)
				_ = doc.Set("model", promptBoundaryAlias)
				_ = doc.Set("stream", stream)
				_ = doc.SetRaw("images", shape.images)
				response := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(doc.Bytes()), h.handler.ImagesEdits)
				if !shape.valid {
					if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String() != "Invalid request: image is required" {
						t.Fatalf("invalid edit source reached final rule or upstream: status=%d sends=%+v body=%s", response.Code, h.sent(), response.Body.String())
					}
					return
				}
				assertIndexedImageTerminal(t, response, stream)
				sent := h.sent()
				if len(sent) != 1 || sent[0].path != "/images/edits" {
					t.Fatalf("valid source did not use direct edit: %+v", sent)
				}
				got := ojson.NewDoc(sent[0].body)
				if got.Get("images").Exists() || got.Get("audit").Raw != `["once"]` || got.Get("mask.file_id").String() != "file-mask" {
					t.Fatalf("final media deletion or mask changed: %s", sent[0].body)
				}
			})
		}
	}
}

func TestCodexDeviceImageEditEmptyUploadCannotSupplySource(t *testing.T) {
	for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", model, stream), func(t *testing.T) {
				h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, stream)
				wire, contentType := indexedImageMultipart(t, [][2]string{{"model", model}, {"prompt", "edit source image"}, {"stream", fmt.Sprint(stream)}, {"mask[file_id]", "file-mask"}}, []indexedImageUpload{{field: "image[0]"}})
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String() != "Invalid request: image is required" {
					t.Fatalf("empty upload counted as edit source: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
				}
			})
		}
	}
}

func TestCodexDeviceImageGenerationDoesNotRequireEditSource(t *testing.T) {
	for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
		for _, stream := range []bool{false, true} {
			for _, direct := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/direct=%t", model, stream, direct), func(t *testing.T) {
					h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, stream)
					doc := ojson.NewDocString(`{"prompt":"generate a new image"}`)
					_ = doc.Set("model", model)
					_ = doc.Set("stream", stream)
					if direct {
						_ = doc.SetRaw("mask", `{"file_id":"file-mask"}`)
					}
					response := performImagesEndpointRequest(t, imagesGenerationsPath, "application/json", bytes.NewReader(doc.Bytes()), h.handler.ImagesGenerations)
					if stream {
						if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") || strings.Count(response.Body.String(), `"type":"image_generation.completed"`) != 1 || !strings.Contains(response.Body.String(), `"b64_json":"AA=="`) {
							t.Fatalf("generation stream did not complete: status=%d body=%s", response.Code, response.Body.String())
						}
					} else {
						assertIndexedImageTerminal(t, response, false)
					}
					sent := h.sent()
					if len(sent) != 1 {
						t.Fatalf("generation without edit input sends=%d", len(sent))
					}
					got := ojson.NewDoc(sent[0].body)
					if got.Get("audit").Raw != `["once"]` || direct && sent[0].path != "/images/generations" || !direct && sent[0].path != "/responses" {
						t.Fatalf("generation route or final rules changed: %s %s", sent[0].path, sent[0].body)
					}
				})
			}
		}
	}
}

func TestCodexDeviceImagePromptPluginReplacementIsAuthoritative(t *testing.T) {
	for _, format := range []string{"json", "multipart"} {
		for _, stream := range []bool{false, true} {
			for _, missing := range []string{"prompt", "source image"} {
				t.Run(fmt.Sprintf("%s/stream=%t/%s", format, stream, missing), func(t *testing.T) {
					h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, stream)
					var calls atomic.Int32
					h.handler.BaseAPIHandler.SetPluginHost(&indexedImageRewriteHost{rewrite: func(pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
						if calls.Add(1) > 1 {
							return pluginapi.RequestInterceptResponse{}
						}
						doc := ojson.NewDocString(`{"model":"gpt-image-2","mask":{"file_id":"file-mask"}}`)
						if missing == "prompt" {
							_ = doc.SetRaw("images", `[{"file_id":"file-source"}]`)
						} else {
							_ = doc.Set("prompt", "plugin prompt")
						}
						return pluginapi.RequestInterceptResponse{Headers: http.Header{"Content-Type": {"application/json"}}, Body: doc.Bytes()}
					}})
					wire, contentType := promptBoundaryWire(t, format, promptBoundaryAlias, stream, true, []string{"edit source image"})
					original := bytes.Clone(wire)
					response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
					if missing == "prompt" {
						assertPromptBoundaryRejection(t, response, h.sent())
					} else if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String() != "Invalid request: image is required" {
						t.Fatalf("old image source repaired plugin deletion: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
					}
					if calls.Load() != 1 || !bytes.Equal(wire, original) {
						t.Fatalf("plugin rejection repeated preparation or changed shared source: calls=%d", calls.Load())
					}
					recovery := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
					assertIndexedImageTerminal(t, recovery, stream)
					if calls.Load() != 2 || len(h.sent()) != 1 {
						t.Fatalf("next independent request failed to recover: calls=%d sends=%d", calls.Load(), len(h.sent()))
					}
					assertPromptBoundarySend(t, h.sent()[0], true, "edit source image")
				})
			}
		}
	}
}

func TestCodexDeviceImageSourceStopsCredentialCooldown(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			auths := []*coreauth.Auth{
				{Provider: "codex", Metadata: map[string]any{"request_scoped_errors": []config.RequestScopedErrorRule{{Status: 400, Match: []string{"image is required"}, Action: "continue-and-cooldown"}}}},
				{Provider: "codex"},
			}
			h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), auths, stream)
			h.manager.SetRetryConfig(3, 0, 0)
			doc := ojson.NewDocString(`{"prompt":"edit source image","mask":{"file_id":"file-mask"}}`)
			_ = doc.Set("model", promptBoundaryAlias)
			_ = doc.Set("stream", stream)
			response := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(doc.Bytes()), h.handler.ImagesEdits)
			if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String() != "Invalid request: image is required" {
				t.Fatalf("invalid source did not stop locally: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
			}
			picks := h.selector.selected()
			current, ok := h.manager.GetByID(auths[0].ID)
			if !ok || current.Unavailable || !current.NextRetryAfter.IsZero() || len(picks) != 1 || picks[0] != auths[0].ID {
				t.Fatalf("local source error cooled down or changed credential: picks=%v exists=%t", picks, ok)
			}
			wire, contentType := promptBoundaryWire(t, "json", promptBoundaryAlias, stream, true, []string{"edit source image"})
			recovery := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			assertIndexedImageTerminal(t, recovery, stream)
			picks = h.selector.selected()
			if len(h.sent()) != 1 || len(picks) != 2 || picks[1] != auths[0].ID {
				t.Fatalf("same credential did not recover: picks=%v sends=%d", picks, len(h.sent()))
			}
		})
	}
}

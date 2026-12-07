package openai

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Exercise scalar-only multipart through the handler, credential selection and the actual HTTP sender.
func TestCodexDeviceMultipartStoredReferencesWithoutUploads(t *testing.T) {
	for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", model, stream), func(t *testing.T) {
				cfg := indexedImageConfig(config.CodexConvergenceDevice)
				cfg.Payload.Override[0].Params["prompt"] = "operator-final"
				h := newPromptBoundaryHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, stream)
				const storedSource = "images.0.file_id"
				for _, tc := range []struct {
					name, prompt, sourceField, source, mask, wantError string
				}{
					{"source and mask", "edit", storedSource, "file-source", "file-mask", ""},
					{"source only", "edit", storedSource, "file-source", "", ""},
					{"URL and stored mask", "edit", "images.0.image_url", "https://example.test/source.png", "file-mask", ""},
					{"mask only", "edit", "", "", "file-mask", "image"},
					{"empty source with mask", "edit", storedSource, " ", "file-mask", "image"},
					{"invalid source path", "edit", "images.invalid.file_id", "file-invalid", "file-mask", "image"},
					{"no source", "edit", "", "", "", "image"},
					{"no prompt", "", storedSource, "file-source", "file-mask", "prompt"},
				} {
					t.Run(tc.name, func(t *testing.T) {
						fields := [][2]string{{"model", model}, {"stream", fmt.Sprint(stream)}}
						if tc.prompt != "" {
							fields = append(fields, [2]string{"prompt", tc.prompt})
						}
						if tc.sourceField != "" {
							fields = append(fields, [2]string{tc.sourceField, tc.source})
						}
						if tc.mask != "" {
							fields = append(fields, [2]string{"mask[file_id]", tc.mask})
						}
						wire, contentType := indexedImageMultipart(t, fields, nil)
						before := len(h.sent())
						response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
						sent := h.sent()[before:]
						if tc.wantError != "" {
							message := ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String()
							if response.Code != http.StatusBadRequest || len(sent) != 0 || !strings.Contains(message, tc.wantError) || !strings.Contains(message, "required") {
								t.Fatalf("expected local missing %s: status=%d sends=%d body=%s", tc.wantError, response.Code, len(sent), response.Body.String())
							}
							return
						}
						if len(sent) != 1 || sent[0].path != "/images/edits" {
							t.Fatalf("expected one direct edit: status=%d sends=%v body=%s", response.Code, sent, response.Body.String())
						}
						assertIndexedImageTerminal(t, response, stream)
						doc := ojson.NewDoc(sent[0].body)
						if doc.Get("model").String() != "gpt-image-2" || doc.Get("images.#").Int() != 1 || doc.Get(tc.sourceField).String() != tc.source || doc.Get("mask.file_id").String() != tc.mask || doc.Get("mask").Exists() != (tc.mask != "") {
							t.Fatalf("wrong target, source or mask: %s", sent[0].body)
						}
						if doc.Get("prompt").String() != "operator-final" || doc.Get("audit").Raw != `["once"]` {
							t.Fatalf("expected final override and one append: %s", sent[0].body)
						}
					})
				}
			})
		}
	}
}

func TestCodexDeviceMultipartStoredSourceUsesSelectedCredential(t *testing.T) {
	for _, tc := range []struct {
		name     string
		global   config.CodexConvergenceMode
		auth     *coreauth.Auth
		decoy    bool
		wantSend bool
	}{
		{"off", config.CodexConvergenceOff, &coreauth.Auth{Provider: "codex"}, false, false},
		{"credential enables over global off", config.CodexConvergenceOff, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}}, false, true},
		{"selected off", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}, true, false},
		{"selected API key", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Attributes: map[string]string{"api_key": "fixture-key"}}, true, false},
		{"selected compatibility provider", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "openai-compatibility", Attributes: map[string]string{"api_key": "fixture-key", "compat_name": "openai-compatibility", "provider_key": "openai-compatibility"}}, true, false},
		{"selected text target", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Attributes: map[string]string{"model_aliases": `[{"name":"gpt-5.4","alias":"gpt-image-2"}]`}}, true, false},
		{"outer OAuth with SIWC data", config.CodexConvergenceDevice, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "fixture-siwc"}}}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := tc.auth
			if primary.Attributes == nil {
				primary.Attributes = make(map[string]string)
			}
			primary.Attributes["priority"] = "100"
			auths := []*coreauth.Auth{primary}
			if tc.decoy {
				auths = append(auths, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}})
			}
			h := newPromptBoundaryHarness(t, indexedImageConfig(tc.global), auths, false)
			fields := [][2]string{{"model", "gpt-image-2"}, {"prompt", "edit"}, {"images.0.file_id", "file-source"}, {"mask[file_id]", "file-mask"}}
			wire, contentType := indexedImageMultipart(t, fields, nil)
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			sent, picks := h.sent(), h.selector.selected()
			if tc.wantSend {
				assertIndexedImageTerminal(t, response, false)
				if len(sent) != 1 || sent[0].path != "/images/edits" || sent[0].headers.Get("Authorization") != "Bearer fixture-outer" {
					t.Fatalf("expected one direct edit with the outer OAuth credential: %+v", sent)
				}
			} else if response.Code != http.StatusBadRequest || len(sent) != 0 || ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String() != "Invalid request: image is required" {
				t.Fatalf("lost legacy validation: status=%d sends=%v body=%s", response.Code, sent, response.Body.String())
			}
			if tc.wantSend || tc.decoy {
				if len(picks) != 1 || picks[0] != primary.ID {
					t.Fatalf("unexpected selections: %v", picks)
				}
			} else if len(picks) != 0 {
				t.Fatalf("off with no candidate unexpectedly selected %v", picks)
			}
		})
	}
}

func TestCodexDeviceMultipartStoredReferencesKeepUploadedImages(t *testing.T) {
	shapes := []struct {
		name        string
		fields      []string
		storedImage bool
	}{
		{"indexed", []string{"image[9]", "image[1]"}, false},
		{"duplicate index", []string{"image[2]", "image[2]"}, false},
		{"mixed names", []string{"image", "image[]", "image[9]"}, false},
		{"opaque labels", []string{"image[foo", "image[-1]"}, false},
		{"stored and uploaded images", []string{"image[]", "image", "image[4]"}, true},
	}
	policies := []struct {
		name     string
		global   config.CodexConvergenceMode
		override string
		apiKey   bool
		device   bool
	}{
		{"device", config.CodexConvergenceDevice, "", false, true},
		{"credential device", config.CodexConvergenceOff, "device", false, true},
		{"off", config.CodexConvergenceOff, "", false, false},
		{"credential off", config.CodexConvergenceDevice, "off", false, false},
		{"api key", config.CodexConvergenceDevice, "", true, false},
	}
	for _, policy := range policies {
		for _, shape := range shapes {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", policy.name, shape.name, stream), func(t *testing.T) {
					auth := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{}}
					if policy.override != "" {
						auth.Metadata[config.CodexConvergenceMetadataKey] = policy.override
					}
					if policy.apiKey {
						auth.Attributes = map[string]string{"api_key": "fixture-api-key"}
					}
					cfg := indexedImageConfig(policy.global)
					if stream {
						cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "instructions")
					}
					h := newIndexedImageHarness(t, cfg, []*coreauth.Auth{auth}, func(w http.ResponseWriter, _ *http.Request, _ int) {
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}\n\n")
						} else {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
						}
					})
					fields := [][2]string{{"model", "gpt-image-2"}, {"prompt", "preserve stored and uploaded media"}, {"stream", fmt.Sprint(stream)}, {"quality", "high"}, {"note", "first"}, {"note", "second"}}
					if shape.storedImage {
						fields = append(fields, [2]string{"images.0.file_id", "file-source"})
					} else {
						fields = append(fields, [2]string{"mask[file_id]", "file-mask"})
					}
					var uploads []indexedImageUpload
					var wantURLs []string
					for index, field := range shape.fields {
						uploads = append(uploads, indexedImageUpload{field: field, data: []byte{byte(index + 1)}})
						wantURLs = append(wantURLs, []string{"data:application/octet-stream;base64,AQ==", "data:application/octet-stream;base64,Ag==", "data:application/octet-stream;base64,Aw=="}[index])
					}
					if shape.storedImage {
						uploads = append(uploads, indexedImageUpload{field: "mask", data: []byte{9}}, indexedImageUpload{field: "mask", data: []byte{8}})
					}
					wire, contentType := indexedImageMultipart(t, fields, uploads)
					original := bytes.Clone(wire)
					response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
					sent := h.sent()
					if !policy.device {
						var legacyURLs []string
						for index, field := range shape.fields {
							if field == "image[]" {
								legacyURLs = append(legacyURLs, wantURLs[index])
							}
						}
						if len(legacyURLs) == 0 {
							for index, field := range shape.fields {
								if field == "image" {
									legacyURLs = append(legacyURLs, wantURLs[index])
								}
							}
						}
						if len(legacyURLs) == 0 {
							if response.Code != http.StatusBadRequest || len(sent) != 0 || !bytes.Contains(response.Body.Bytes(), []byte("Invalid request: image is required")) {
								t.Fatalf("excluded branch changed: status=%d sends=%d body=%s", response.Code, len(sent), response.Body.String())
							}
							return
						}
						wantURLs = legacyURLs
					}
					assertIndexedImageTerminal(t, response, stream)
					if len(sent) != 1 || sent[0].path != "/images/edits" {
						t.Fatalf("stored references must use one direct Images request: %+v", sent)
					}
					doc := ojson.NewDoc(sent[0].body)
					images := doc.Get("images").Array()
					if shape.storedImage {
						if len(images) == 0 || images[0].Get("file_id").String() != "file-source" || doc.Get("mask.image_url").String() != "data:application/octet-stream;base64,CQ==" {
							t.Fatalf("stored reference or first mask lost: %s", sent[0].body)
						}
						images = images[1:]
					} else if doc.Get("mask.file_id").String() != "file-mask" {
						t.Fatalf("stored mask lost: %s", sent[0].body)
					}
					if len(images) != len(wantURLs) {
						t.Fatalf("uploaded image count=%d, want %d: %s", len(images), len(wantURLs), sent[0].body)
					}
					for index, expected := range wantURLs {
						if images[index].Get("image_url").String() != expected {
							t.Errorf("upload %d changed or moved: %s", index, sent[0].body)
						}
					}
					if doc.Get("audit").Raw != `["once"]` || doc.Get("quality").Exists() || doc.Get("note").Raw != `["first","second"]` {
						t.Errorf("final rules or repeated scalar values changed: %s", sent[0].body)
					}
					if stream && doc.Get("instructions").Exists() || !stream && doc.Get("instructions").String() != "operator-final" {
						t.Errorf("final instructions override/deletion changed: %s", sent[0].body)
					}
					if !bytes.Equal(wire, original) {
						t.Fatal("shared ingress bytes changed")
					}
				})
			}
		}
	}
}

func TestCodexDeviceMultipartStoredReferencesKeepFinalMediaRules(t *testing.T) {
	for _, rule := range []string{"preserve", "delete images and replace mask", "replace images and delete mask"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", rule, stream), func(t *testing.T) {
				cfg := indexedImageConfig(config.CodexConvergenceDevice)
				switch rule {
				case "delete images and replace mask":
					cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "images")
					cfg.Payload.Override[0].Params["mask"] = map[string]any{"file_id": "operator-mask"}
				case "replace images and delete mask":
					cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "mask")
					cfg.Payload.Override[0].Params["images"] = []any{map[string]any{"file_id": "operator-image"}}
				}
				h := newIndexedImageHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, func(w http.ResponseWriter, _ *http.Request, _ int) {
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}\n\n")
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
					}
				})
				wire, contentType := indexedImageMultipart(t, [][2]string{
					{"model", "gpt-image-2"}, {"prompt", "preserve source prompt"}, {"stream", fmt.Sprint(stream)},
					{"images.0.file_id", "file-source"}, {"mask[file_id]", "file-mask"},
				}, []indexedImageUpload{{field: "image[9]", data: []byte{1}}, {field: "image[1]", data: []byte{2}}, {field: "mask", data: []byte{9}}})
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				assertIndexedImageTerminal(t, response, stream)
				sent := h.sent()
				if len(sent) != 1 || sent[0].path != "/images/edits" {
					t.Fatalf("expected one direct request: %+v", sent)
				}
				doc := ojson.NewDoc(sent[0].body)
				if doc.Get("audit").Raw != `["once"]` || doc.Get("prompt").String() != "preserve source prompt" {
					t.Fatalf("source prompt or once-only finalizer changed: %s", sent[0].body)
				}
				switch rule {
				case "preserve":
					if doc.Get("images.#").Int() != 3 || doc.Get("images.0.file_id").String() != "file-source" ||
						doc.Get("images.1.image_url").String() != "data:application/octet-stream;base64,AQ==" ||
						doc.Get("images.2.image_url").String() != "data:application/octet-stream;base64,Ag==" ||
						doc.Get("mask.file_id").String() != "file-mask" || doc.Get("mask.image_url").String() != "data:application/octet-stream;base64,CQ==" {
						t.Fatalf("stored and uploaded media did not coexist: %s", sent[0].body)
					}
				case "delete images and replace mask":
					if doc.Get("images").Exists() || doc.Get("mask").Raw != `{"file_id":"operator-mask"}` {
						t.Fatalf("deleted images or replaced mask restored: %s", sent[0].body)
					}
				case "replace images and delete mask":
					if doc.Get("mask").Exists() || doc.Get("images").Raw != `[{"file_id":"operator-image"}]` {
						t.Fatalf("deleted mask or replaced images restored: %s", sent[0].body)
					}
				}
			})
		}
	}
}

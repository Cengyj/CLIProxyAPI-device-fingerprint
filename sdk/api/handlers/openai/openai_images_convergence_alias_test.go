package openai

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexDeviceOAuthImageAliasUsesSelectedCredential(t *testing.T) {
	const alias = "canvas-profile-A"
	for _, scope := range []struct {
		name       string
		mode       config.CodexConvergenceMode
		primary    *coreauth.Auth
		decoy      bool
		wantSend   bool
		wantSelect bool
	}{
		{name: "device", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex"}, wantSend: true, wantSelect: true},
		{name: "credential device", mode: config.CodexConvergenceOff, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}}, wantSend: true, wantSelect: true},
		{name: "default off", primary: &coreauth.Auth{Provider: "codex"}},
		{name: "explicit off", mode: config.CodexConvergenceOff, primary: &coreauth.Auth{Provider: "codex"}},
		{name: "credential off", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}, wantSelect: true},
		{name: "mixed selected off", mode: config.CodexConvergenceOff, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}, decoy: true, wantSelect: true},
		{name: "mixed selected other provider", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "openai-compatibility", Attributes: map[string]string{"api_key": "fixture-key", "compat_name": "openai-compatibility", "provider_key": "openai-compatibility"}}, decoy: true, wantSelect: true},
	} {
		for _, route := range []string{"multipart edits", "JSON edits", "JSON generations"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", scope.name, route, stream), func(t *testing.T) {
					auth := scope.primary.Clone()
					if auth.Attributes == nil {
						auth.Attributes = map[string]string{}
					}
					// A real provider collision must prefer the selected off/excluded
					// account, rather than accidentally testing the device candidate.
					auth.Attributes["priority"] = "100"
					auths := []*coreauth.Auth{auth}
					if scope.decoy {
						auths = append(auths, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}})
					}
					h := newIndexedImageHarness(t, indexedImageConfig(scope.mode), auths, nil)
					h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: alias}}})
					for _, candidate := range auths {
						models := []*registry.ModelInfo{{ID: alias, Object: "model", OwnedBy: candidate.Provider, Type: candidate.Provider}}
						if candidate.Provider == "codex" {
							// These fields mirror the published OAuth alias route. An
							// OpenAIImageModelType fixture would hide the ingress bug.
							models = []*registry.ModelInfo{
								{ID: alias, SourceModelID: "gpt-image-2", MetadataModelID: "gpt-image-2", OAuthAlias: alias, OAuthAliasSource: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
								{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
								{ID: "gpt-5.4", Object: "model", OwnedBy: "openai", Type: "codex"},
							}
						}
						registry.GetGlobalRegistry().RegisterClient(candidate.ID, candidate.Provider, models)
						h.manager.RefreshSchedulerEntry(candidate.ID)
					}
					endpoint, handler, action, prefix := imagesEditsPath, h.handler.ImagesEdits, "edit", "image_edit"
					if route == "JSON generations" {
						endpoint, handler, action, prefix = imagesGenerationsPath, h.handler.ImagesGenerations, "generate", "image_generation"
					}
					contentType := "application/json"
					var wire []byte
					if route == "multipart edits" {
						wire, contentType = indexedImageMultipart(t, [][2]string{{"model", alias}, {"prompt", "aliased image fixture"}, {"stream", fmt.Sprint(stream)}}, []indexedImageUpload{{field: "image[0]", data: []byte{1}}, {field: "image[1]", data: []byte{2}}, {field: "mask", data: []byte{9}}})
					} else {
						doc := ojson.NewDocString(`{"prompt":"aliased image fixture","n":1}`)
						_ = doc.Set("model", alias)
						_ = doc.Set("stream", stream)
						if action == "edit" {
							_ = doc.SetRaw("images", `[{"image_url":"data:application/octet-stream;base64,AQ=="},{"image_url":"data:application/octet-stream;base64,Ag=="}]`)
							_ = doc.SetRaw("mask", `{"image_url":"data:application/octet-stream;base64,CQ=="}`)
						}
						wire = doc.Bytes()
					}
					response := performImagesEndpointRequest(t, endpoint, contentType, bytes.NewReader(wire), handler)
					sent := h.sent()
					if !scope.wantSend {
						assertUnsupportedImagesModelResponse(t, response, alias)
						if len(sent) != 0 {
							t.Fatalf("excluded alias sent %d model requests", len(sent))
						}
					} else {
						if stream {
							if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") || strings.Count(response.Body.String(), `"type":"`+prefix+`.completed"`) != 1 || !strings.Contains(response.Body.String(), `"b64_json":"AA=="`) {
								t.Fatalf("aliased image stream did not complete: status=%d body=%s", response.Code, response.Body.String())
							}
						} else {
							assertIndexedImageTerminal(t, response, false)
						}
						if len(sent) != 1 {
							t.Fatalf("alias produced %d sends, want one", len(sent))
						}
						doc := ojson.NewDoc(sent[0].body)
						if sent[0].path != "/responses" || doc.Get("model").String() != "gpt-5.4" || doc.Get("tools.0.model").String() != "gpt-image-2" || doc.Get("tools.0.action").String() != action || doc.Get("input.0.content.0.text").String() != "aliased image fixture" || doc.Get("audit").Raw != `["once"]` {
							t.Fatalf("alias, action or final payload changed: %s %s", sent[0].path, sent[0].body)
						}
						if action == "edit" && (doc.Get("input.0.content.1.image_url").String() != "data:application/octet-stream;base64,AQ==" || doc.Get("input.0.content.2.image_url").String() != "data:application/octet-stream;base64,Ag==" || doc.Get("tools.0.input_image_mask.image_url").String() != "data:application/octet-stream;base64,CQ==") {
							t.Fatalf("alias lost upload order or mask: %s", sent[0].body)
						}
					}
					picks := h.selector.selected()
					if scope.wantSelect {
						if len(picks) != 1 || picks[0] != auths[0].ID {
							t.Fatalf("alias selection changed credential policy: %v", picks)
						}
					} else if len(picks) != 0 {
						t.Fatalf("plain off no longer rejects unsupported aliases at ingress: %v", picks)
					}
				})
			}
		}
	}
}

func TestCodexDeviceOAuthImageAliasDoesNotBorrowAnotherCredentialTarget(t *testing.T) {
	const alias = "canvas-target-conflict"
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			auths := []*coreauth.Auth{
				{Provider: "codex", Attributes: map[string]string{"priority": "100", "model_aliases": `[{"name":"gpt-5.4","alias":"canvas-target-conflict"}]`}},
				{Provider: "codex"},
			}
			h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), auths, nil)
			h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: alias}}})
			for index, auth := range auths {
				target := "gpt-5.4"
				if index == 1 {
					target = "gpt-image-2"
				}
				registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{
					{ID: alias, SourceModelID: target, MetadataModelID: target, OAuthAlias: alias, OAuthAliasSource: target, Object: "model", OwnedBy: "openai", Type: "codex"},
					{ID: target, Object: "model", OwnedBy: "openai", Type: "codex"},
				})
				h.manager.RefreshSchedulerEntry(auth.ID)
			}
			if h.manager.ResolveExecutionModel(auths[0], alias) != "gpt-5.4" || h.manager.ResolveExecutionModel(auths[1], alias) != "gpt-image-2" {
				t.Fatal("fixture did not create different per-credential alias targets")
			}
			if info := registry.GetGlobalRegistry().GetModelInfo(alias, "codex"); info == nil || info.OAuthAliasSource != "gpt-image-2" {
				t.Fatal("fixture did not expose the other credential's image alias as an ingress candidate")
			}
			wire, contentType := indexedImageMultipart(t, [][2]string{{"model", alias}, {"prompt", "do not borrow another credential target"}, {"stream", fmt.Sprint(stream)}}, []indexedImageUpload{{field: "image[0]", data: []byte{1}}})
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			assertUnsupportedImagesModelResponse(t, response, alias)
			picks := h.selector.selected()
			if len(h.sent()) != 0 || len(picks) != 1 || picks[0] != auths[0].ID {
				t.Fatalf("text target escaped or retried on the image credential: sends=%d picks=%v", len(h.sent()), picks)
			}
		})
	}
}

func TestCodexDeviceOAuthImageAliasOffPreservesValidationPriority(t *testing.T) {
	const alias = "canvas-invalid-input"
	for _, route := range []string{"multipart edits", "JSON edits", "JSON generations"} {
		for _, missing := range []string{"prompt", "image", "both"} {
			t.Run(route+"/missing="+missing, func(t *testing.T) {
				auths := []*coreauth.Auth{{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}}
				h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), auths, nil)
				h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: alias}}})
				registry.GetGlobalRegistry().RegisterClient(auths[0].ID, "codex", []*registry.ModelInfo{
					{ID: alias, SourceModelID: "gpt-image-2", MetadataModelID: "gpt-image-2", OAuthAlias: alias, OAuthAliasSource: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
					{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
				})
				h.manager.RefreshSchedulerEntry(auths[0].ID)
				var wire []byte
				contentType := "application/json"
				endpoint, handler := imagesEditsPath, h.handler.ImagesEdits
				if route == "multipart edits" {
					fields := [][2]string{{"model", alias}}
					if missing != "prompt" && missing != "both" {
						fields = append(fields, [2]string{"prompt", "priority fixture"})
					}
					var files []indexedImageUpload
					if missing != "image" && missing != "both" {
						files = []indexedImageUpload{{field: "image[0]", data: []byte{1}}}
					}
					wire, contentType = indexedImageMultipart(t, fields, files)
				} else {
					doc := ojson.NewDocString(`{}`)
					_ = doc.Set("model", alias)
					if missing != "prompt" && missing != "both" {
						_ = doc.Set("prompt", "priority fixture")
					}
					if route == "JSON generations" {
						endpoint, handler = imagesGenerationsPath, h.handler.ImagesGenerations
					} else if missing != "image" && missing != "both" {
						_ = doc.SetRaw("images", `[{"image_url":"data:application/octet-stream;base64,AQ=="}]`)
					}
					wire = doc.Bytes()
				}
				response := performImagesEndpointRequest(t, endpoint, contentType, bytes.NewReader(wire), handler)
				assertUnsupportedImagesModelResponse(t, response, alias)
				picks := h.selector.selected()
				if len(h.sent()) != 0 || len(picks) != 1 || picks[0] != auths[0].ID {
					t.Fatalf("off validation priority or selection changed: sends=%d picks=%v", len(h.sent()), picks)
				}
			})
		}
	}
}

func TestCodexDeviceOAuthImageAliasUsesPerCredentialCandidate(t *testing.T) {
	const alias = "canvas-reverse-target-conflict"
	for _, route := range []string{"multipart edits", "JSON edits", "JSON generations"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", route, stream), func(t *testing.T) {
				auths := []*coreauth.Auth{
					{Provider: "codex", Attributes: map[string]string{"priority": "100"}},
					{Provider: "codex", Attributes: map[string]string{"model_aliases": `[{"name":"gpt-5.4","alias":"canvas-reverse-target-conflict"}]`}},
				}
				h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), auths, nil)
				h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: alias}}})
				for index, auth := range auths {
					target := "gpt-image-2"
					if index == 1 {
						target = "gpt-5.4"
					}
					registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{
						{ID: alias, SourceModelID: target, MetadataModelID: target, OAuthAlias: alias, OAuthAliasSource: target, Object: "model", OwnedBy: "openai", Type: "codex"},
						{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
						{ID: "gpt-5.4", Object: "model", OwnedBy: "openai", Type: "codex"},
					})
					h.manager.RefreshSchedulerEntry(auth.ID)
				}
				if h.manager.ResolveExecutionModel(auths[0], alias) != "gpt-image-2" || h.manager.ResolveExecutionModel(auths[1], alias) != "gpt-5.4" {
					t.Fatal("fixture did not create distinct image and text credential routes")
				}
				if info := registry.GetGlobalRegistry().GetModelInfo(alias, "codex"); info == nil || info.OAuthAliasSource != "gpt-5.4" {
					t.Fatal("fixture did not expose the text route as the provider representative")
				}
				endpoint, handler, action, prefix := imagesEditsPath, h.handler.ImagesEdits, "edit", "image_edit"
				contentType := "application/json"
				var wire []byte
				if route == "multipart edits" {
					wire, contentType = indexedImageMultipart(t, [][2]string{{"model", alias}, {"prompt", "per-credential image candidate"}, {"stream", fmt.Sprint(stream)}}, []indexedImageUpload{{field: "image[0]", data: []byte{1}}})
				} else {
					doc := ojson.NewDocString(`{"prompt":"per-credential image candidate"}`)
					_ = doc.Set("model", alias)
					_ = doc.Set("stream", stream)
					if route == "JSON generations" {
						endpoint, handler, action, prefix = imagesGenerationsPath, h.handler.ImagesGenerations, "generate", "image_generation"
					} else {
						_ = doc.SetRaw("images", `[{"image_url":"data:application/octet-stream;base64,AQ=="}]`)
					}
					wire = doc.Bytes()
				}
				response := performImagesEndpointRequest(t, endpoint, contentType, bytes.NewReader(wire), handler)
				if stream {
					if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") || strings.Count(response.Body.String(), `"type":"`+prefix+`.completed"`) != 1 || !strings.Contains(response.Body.String(), `"b64_json":"AA=="`) {
						t.Fatalf("image candidate did not complete: status=%d body=%s", response.Code, response.Body.String())
					}
				} else {
					assertIndexedImageTerminal(t, response, false)
				}
				sent, picks := h.sent(), h.selector.selected()
				if len(sent) != 1 || len(picks) != 1 || picks[0] != auths[0].ID {
					t.Fatalf("provider representative hid the selected image route: sends=%d picks=%v", len(sent), picks)
				}
				doc := ojson.NewDoc(sent[0].body)
				if sent[0].path != "/responses" || doc.Get("tools.0.model").String() != "gpt-image-2" || doc.Get("tools.0.action").String() != action || doc.Get("audit").Raw != `["once"]` {
					t.Fatalf("selected image target or final payload changed: %s", sent[0].body)
				}
				if action == "edit" && doc.Get("input.0.content.1.image_url").String() != "data:application/octet-stream;base64,AQ==" {
					t.Fatalf("selected image route lost the edit image: %s", sent[0].body)
				}
			})
		}
	}
}

func TestCodexDeviceOAuthImageAliasEditsRequiresInputImages(t *testing.T) {
	const alias = "canvas-empty-edit"
	for _, route := range []string{"multipart edits", "JSON edits"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", route, stream), func(t *testing.T) {
				auths := []*coreauth.Auth{{Provider: "codex"}}
				h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), auths, nil)
				h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: alias}}})
				registry.GetGlobalRegistry().RegisterClient(auths[0].ID, "codex", []*registry.ModelInfo{
					{ID: alias, SourceModelID: "gpt-image-2", MetadataModelID: "gpt-image-2", OAuthAlias: alias, OAuthAliasSource: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
					{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "codex"},
				})
				h.manager.RefreshSchedulerEntry(auths[0].ID)
				var wire []byte
				contentType := "application/json"
				if route == "multipart edits" {
					wire, contentType = indexedImageMultipart(t, [][2]string{{"model", alias}, {"prompt", "an edit requires a source image"}, {"stream", fmt.Sprint(stream)}}, nil)
				} else {
					doc := ojson.NewDocString(`{"prompt":"an edit requires a source image"}`)
					_ = doc.Set("model", alias)
					_ = doc.Set("stream", stream)
					wire = doc.Bytes()
				}
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "image") || len(h.sent()) != 0 {
					t.Fatalf("empty image edit became generation: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
				}
				picks := h.selector.selected()
				if len(picks) != 1 || picks[0] != auths[0].ID {
					t.Fatalf("deferred alias validation did not use the actual credential: %v", picks)
				}
			})
		}
	}
}

func TestCodexDeviceOAuthImageAliasStandardEmptyJSONPolicy(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", mode, stream), func(t *testing.T) {
				h := newIndexedImageHarness(t, indexedImageConfig(mode), []*coreauth.Auth{{Provider: "codex"}}, func(w http.ResponseWriter, _ *http.Request, _ int) {
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = w.Write([]byte("data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\"}\n\n"))
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`))
				})
				doc := ojson.NewDocString(`{"model":"gpt-image-2","prompt":"preserve the off endpoint policy"}`)
				_ = doc.Set("stream", stream)
				response := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(doc.Bytes()), h.handler.ImagesEdits)
				sent := h.sent()
				if mode == config.CodexConvergenceDevice {
					if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "image input is required") || len(sent) != 0 {
						t.Fatalf("device empty JSON edit became generation: status=%d sends=%d body=%s", response.Code, len(sent), response.Body.String())
					}
					return
				}
				// Off still delegates validation to the original direct endpoint.
				// The synthetic terminal verifies forwarding, not official acceptance.
				assertIndexedImageTerminal(t, response, stream)
				if len(sent) != 1 || sent[0].path != "/images/edits" || ojson.GetBytes(sent[0].body, "model").String() != "gpt-image-2" || ojson.GetBytes(sent[0].body, "images").Exists() {
					t.Fatalf("off no longer forwards the original empty edit unchanged: %+v", sent)
				}
			})
		}
	}
}

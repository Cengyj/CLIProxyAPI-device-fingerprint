package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type bridgeValidationExecutor struct {
	*runtimeexecutor.CodexExecutor
	refreshes atomic.Int32
}

func (e *bridgeValidationExecutor) Refresh(_ context.Context, auth *coreauth.Auth) (*coreauth.Auth, error) {
	e.refreshes.Add(1)
	return auth, errors.New("unexpected refresh for local image validation")
}

func newBridgeValidationHarness(t *testing.T, cfg *config.Config, auths []*coreauth.Auth, stream bool) (*indexedImageHarness, *bridgeValidationExecutor) {
	t.Helper()
	h := newPromptBoundaryHarness(t, cfg, auths, stream)
	if len(auths) > 1 {
		for index, original := range auths {
			updated, ok := h.manager.GetByID(original.ID)
			if !ok {
				t.Fatal("fixture credential was not registered")
			}
			updated.Metadata["account_id"] = fmt.Sprintf("bridge-validation-account-%d", index)
			if _, errUpdate := h.manager.Update(t.Context(), updated); errUpdate != nil {
				t.Fatal(errUpdate)
			}
		}
		t.Cleanup(func() {
			for _, sent := range h.sent() {
				if got := sent.headers.Get("Chatgpt-Account-Id"); got != "bridge-validation-account-0" {
					t.Errorf("local-error recovery sent using another account: %q", got)
				}
			}
		})
	}
	executor := &bridgeValidationExecutor{CodexExecutor: runtimeexecutor.NewCodexExecutor(cfg)}
	h.manager.RegisterExecutor(executor)
	h.manager.SetRetryConfig(3, 0, 0)
	return h, executor
}

func assertBridgeValidationHealthy(t *testing.T, h *indexedImageHarness, auths []*coreauth.Auth) {
	t.Helper()
	for _, original := range auths {
		auth, ok := h.manager.GetByID(original.ID)
		if !ok || auth.Unavailable || !auth.NextRetryAfter.IsZero() {
			t.Fatalf("local validation changed credential availability: %s %+v", original.ID, auth)
		}
		for model, state := range auth.ModelStates {
			if state != nil && (state.Unavailable || !state.NextRetryAfter.IsZero()) {
				t.Fatalf("local validation cooled model %s on %s: %+v", model, auth.ID, state)
			}
		}
	}
}

func bridgeValidationJSON(t *testing.T, body, model string, stream bool) []byte {
	t.Helper()
	doc := ojson.NewDocString(body)
	if errSet := doc.Set("model", model); errSet != nil {
		t.Fatal(errSet)
	}
	if errSet := doc.Set("stream", stream); errSet != nil {
		t.Fatal(errSet)
	}
	return doc.Bytes()
}

func TestCodexDeviceBridgeValidationErrorPolicy(t *testing.T) {
	cases := []struct {
		name, body, message string
		direct              bool
	}{
		{"bridge missing source", `{"prompt":"edit source image","images":[],"mask":{"image_url":"data:image/png;base64,CQ=="}}`, "image", false},
		{"bridge invalid count", `{"prompt":"edit source image","images":[{"image_url":"data:application/octet-stream;base64,AQ=="}],"n":0}`, "n must be between", false},
		{"bridge invalid quality", `{"prompt":"edit source image","images":[{"image_url":"data:application/octet-stream;base64,AQ=="}],"quality":"unsupported-value"}`, "quality must be one of", false},
		{"bridge invalid format", `{"prompt":"edit source image","images":[{"image_url":"data:application/octet-stream;base64,AQ=="}],"response_format":"unsupported-value"}`, "response_format must be", false},
		{"direct missing source", `{"prompt":"edit source image","images":[],"mask":{"file_id":"file-mask"}}`, "image is required", true},
	}
	policies := []struct {
		source, action string
		accounts       int
	}{{"none", "", 2}}
	for _, action := range []string{"continue", "continue-and-cooldown", "stop", "stop-and-cooldown"} {
		for _, source := range []string{"credential", "provider"} {
			policies = append(policies, struct {
				source, action string
				accounts       int
			}{source, action, 2})
		}
	}
	policies = append(policies, struct {
		source, action string
		accounts       int
	}{"credential", "continue-and-cooldown", 1}, struct {
		source, action string
		accounts       int
	}{"provider", "stop-and-cooldown", 1})
	for _, tc := range cases {
		for _, policy := range policies {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/%s/accounts=%d/stream=%t", tc.name, policy.source, policy.action, policy.accounts, stream), func(t *testing.T) {
					cfg := indexedImageConfig(config.CodexConvergenceDevice)
					auths := make([]*coreauth.Auth, policy.accounts)
					for i := range auths {
						auths[i] = &coreauth.Auth{Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}}
					}
					rules := []config.RequestScopedErrorRule{{Status: http.StatusBadRequest, Match: []string{tc.message}, Action: policy.action}}
					if policy.source == "credential" {
						auths[0].Metadata = map[string]any{"request_scoped_errors": rules}
					}
					if policy.source == "provider" {
						cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{"codex": rules}
					}
					h, executor := newBridgeValidationHarness(t, cfg, auths, stream)
					wire := bridgeValidationJSON(t, tc.body, promptBoundaryAlias, stream)
					before := bytes.Clone(wire)
					response := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(wire), h.handler.ImagesEdits)
					message := ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String()
					if response.Code != http.StatusBadRequest || !strings.Contains(message, tc.message) || ojson.GetBytesNoCopy(response.Body.Bytes(), "error.type").String() != "invalid_request_error" || len(h.sent()) != 0 {
						t.Fatalf("local rejection must preserve its input cause and zero sends: status=%d sends=%v body=%s", response.Code, h.sent(), response.Body.String())
					}
					picks := h.selector.selected()
					if len(picks) != 1 || picks[0] != auths[0].ID || executor.refreshes.Load() != 0 {
						t.Errorf("local input reselected or refreshed: picks=%v refresh=%d", picks, executor.refreshes.Load())
					}
					assertBridgeValidationHealthy(t, h, auths)
					valid, contentType := promptBoundaryWire(t, "json", promptBoundaryAlias, stream, tc.direct, []string{"edit source image"})
					recovery := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(valid), h.handler.ImagesEdits)
					assertIndexedImageTerminal(t, recovery, stream)
					picks = h.selector.selected()
					if len(picks) != 2 || picks[1] != auths[0].ID || len(h.sent()) != 1 || executor.refreshes.Load() != 0 {
						t.Fatalf("valid next request lost healthy first credential: picks=%v refresh=%d sends=%d", picks, executor.refreshes.Load(), len(h.sent()))
					}
					assertPromptBoundarySend(t, h.sent()[0], tc.direct, "edit source image")
					if !bytes.Equal(before, wire) {
						t.Fatal("validation modified shared raw request")
					}
				})
			}
		}
	}
}

func TestCodexDeviceBridgeSourceShapes(t *testing.T) {
	cases := []struct {
		name, images string
		valid        []string
	}{
		{"empty list", `[]`, nil}, {"empty item", `[{}]`, nil},
		{"null URL", `[{"image_url":null}]`, nil}, {"numeric URL", `[{"image_url":123}]`, nil},
		{"boolean URL", `[{"image_url":true}]`, nil}, {"object URL", `[{"image_url":{"url":"https://example.invalid/source"}}]`, nil},
		{"empty URL", `[{"image_url":""}]`, nil}, {"blank URL", `[{"image_url":" \t "}]`, nil},
		{"empty data header", `[{"image_url":"data:image/png;base64,"}]`, nil},
		{"blank data payload", `[{"image_url":" DATA:image/png;base64, \t "}]`, nil},
		{"data without comma", `[{"image_url":"data:image/png;base64"}]`, nil},
		{"valid inline", `[{"image_url":"data:image/png;base64,AQ=="}]`, []string{"data:image/png;base64,AQ=="}},
		{"valid URL", `[{"image_url":" https://example.invalid/source "}]`, []string{"https://example.invalid/source"}},
		{"valid beside empty and numeric", `[{"image_url":123},{"image_url":"data:image/png;base64,AQ=="},{"image_url":"data:image/png;base64,"},{"image_url":"https://example.invalid/second"},{"image_url":null}]`, []string{"data:image/png;base64,AQ==", "https://example.invalid/second"}},
	}
	for _, tc := range cases {
		for _, model := range []string{"gpt-image-2", promptBoundaryAlias} {
			for _, direct := range []bool{false, true} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/direct=%t/stream=%t", tc.name, model, direct, stream), func(t *testing.T) {
						cfg := indexedImageConfig(config.CodexConvergenceDevice)
						cfg.Payload.Default = nil
						if tc.valid == nil {
							cfg.Payload.Default = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"images": []any{map[string]any{"image_url": "data:image/png;base64,AQ=="}}}}}
						}
						h := newPromptBoundaryHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, stream)
						doc := ojson.NewDocString(`{"prompt":"edit source image"}`)
						_ = doc.Set("model", model)
						_ = doc.Set("stream", stream)
						_ = doc.SetRaw("images", tc.images)
						if direct {
							_ = doc.SetRaw("mask", `{"file_id":"file-mask"}`)
						}
						response := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(doc.Bytes()), h.handler.ImagesEdits)
						if tc.valid == nil {
							if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || !strings.Contains(ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String(), "image") {
								t.Fatalf("invalid-only source must not reach upstream or final default: status=%d sends=%v body=%s", response.Code, h.sent(), response.Body.String())
							}
							return
						}
						assertIndexedImageTerminal(t, response, stream)
						sent := h.sent()
						if len(sent) != 1 {
							t.Fatalf("valid source sends=%d", len(sent))
						}
						got := ojson.NewDoc(sent[0].body)
						if direct {
							if sent[0].path != "/images/edits" || got.Get("images").Raw != tc.images || got.Get("mask.file_id").String() != "file-mask" {
								t.Fatalf("direct source array or mask was unnecessarily rewritten: %s %s", sent[0].path, sent[0].body)
							}
						} else {
							parts := got.Get("input.0.content").Array()
							if sent[0].path != "/responses" || got.Get("tools.0.action").String() != "edit" || len(parts) != len(tc.valid)+1 {
								t.Fatalf("bridge source count/action mismatch: %s %s", sent[0].path, sent[0].body)
							}
							for i, want := range tc.valid {
								if parts[i+1].Get("type").String() != "input_image" || parts[i+1].Get("image_url").Type != ojson.String || parts[i+1].Get("image_url").String() != want {
									t.Fatalf("bridge valid source %d changed or reordered: %s", i, sent[0].body)
								}
							}
						}
						if got.Get("audit").Raw != `["once"]` {
							t.Fatalf("user rules did not remain exactly once: %s", sent[0].body)
						}
					})
				}
			}
		}
	}
}

func TestCodexDeviceBridgeMultipartValidation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, direct := range []bool{false, true} {
			for _, valid := range []bool{false, true} {
				t.Run(fmt.Sprintf("stream=%t/direct=%t/valid=%t", stream, direct, valid), func(t *testing.T) {
					cfg := indexedImageConfig(config.CodexConvergenceDevice)
					auths := []*coreauth.Auth{{Provider: "codex", Metadata: map[string]any{"request_scoped_errors": []config.RequestScopedErrorRule{{Status: 400, Match: []string{"image"}, Action: "continue-and-cooldown"}}}}, {Provider: "codex"}}
					h, executor := newBridgeValidationHarness(t, cfg, auths, stream)
					fields := [][2]string{{"model", promptBoundaryAlias}, {"prompt", "edit source image"}, {"stream", fmt.Sprint(stream)}}
					if direct {
						fields = append(fields, [2]string{"mask[file_id]", "file-mask"})
					}
					files := []indexedImageUpload{{field: "image[2]", data: nil}}
					if valid {
						files = []indexedImageUpload{{field: "image[2]", data: []byte{1}}, {field: "image", data: []byte{2}}, {field: "image[2]", data: []byte{3}}}
					}
					wire, ct := indexedImageMultipart(t, fields, files)
					response := performImagesEndpointRequest(t, imagesEditsPath, ct, bytes.NewReader(wire), h.handler.ImagesEdits)
					if !valid {
						if response.Code != 400 || len(h.sent()) != 0 {
							t.Fatalf("empty upload supplied a usable source: %d %s", response.Code, response.Body.String())
						}
						picks := h.selector.selected()
						if len(picks) != 1 || picks[0] != auths[0].ID || executor.refreshes.Load() != 0 {
							t.Fatalf("empty upload validation retried: picks=%v refresh=%d", picks, executor.refreshes.Load())
						}
						assertBridgeValidationHealthy(t, h, auths)
						return
					}
					assertIndexedImageTerminal(t, response, stream)
					sent := h.sent()
					if len(sent) != 1 {
						t.Fatalf("upload sends=%d", len(sent))
					}
					got := ojson.NewDoc(sent[0].body)
					want := []string{"data:application/octet-stream;base64,AQ==", "data:application/octet-stream;base64,Ag==", "data:application/octet-stream;base64,Aw=="}
					for i, url := range want {
						path := fmt.Sprintf("input.0.content.%d.image_url", i+1)
						if direct {
							path = fmt.Sprintf("images.%d.image_url", i)
						}
						if got.Get(path).String() != url {
							t.Fatalf("duplicate/mixed upload order changed: %s", sent[0].body)
						}
					}
					if got.Get("audit").Raw != `["once"]` {
						t.Fatalf("upload finalizer duplicated: %s", sent[0].body)
					}
				})
			}
		}
	}
}

func TestCodexDeviceBridgeSourceFinalRules(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, direct := range []bool{false, true} {
			for _, action := range []string{"delete", "override"} {
				t.Run(fmt.Sprintf("stream=%t/direct=%t/%s", stream, direct, action), func(t *testing.T) {
					cfg := indexedImageConfig(config.CodexConvergenceDevice)
					path := "input.0.content.1.image_url"
					if direct {
						path = "images"
					}
					if action == "delete" {
						cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, path)
					} else if direct {
						cfg.Payload.Override[0].Params[path] = []any{map[string]any{"file_id": "operator-final-source"}}
					} else {
						cfg.Payload.Override[0].Params[path] = "operator-final-source"
					}
					h := newPromptBoundaryHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, stream)
					wire, ct := promptBoundaryWire(t, "json", promptBoundaryAlias, stream, direct, []string{"edit source image"})
					response := performImagesEndpointRequest(t, imagesEditsPath, ct, bytes.NewReader(wire), h.handler.ImagesEdits)
					assertIndexedImageTerminal(t, response, stream)
					sent := h.sent()
					if len(sent) != 1 {
						t.Fatalf("final rule sends=%d", len(sent))
					}
					got := ojson.NewDoc(sent[0].body)
					if action == "delete" && got.Get(path).Exists() || action == "override" && !strings.Contains(got.Get(path).Raw, "operator-final-source") || got.Get("audit").Raw != `["once"]` {
						t.Fatalf("post-final validation restored or rejected operator source: %s", sent[0].body)
					}
				})
			}
		}
	}
}

func TestCodexDeviceBridgeLocalErrorWrappers(t *testing.T) {
	_, _, _, _, imageErr := helps.PrepareCodexReferenceImageDoc([]byte(`{"model":"gpt-image-2","prompt":"edit image","n":0}`), "application/json", "gpt-image-2", false)
	if imageErr == nil {
		t.Fatal("invalid count did not return local validation error")
	}
	cfg := indexedImageConfig(config.CodexConvergenceDevice)
	auth := &coreauth.Auth{ID: "local-validation", Provider: "codex", Metadata: map[string]any{"account_id": "account-a", "access_token": "fixture-token"}, Attributes: map[string]string{"auth_kind": "oauth"}}
	snapshot, errSnapshot := helps.PrepareCodexIdentity(t.Context(), cfg, auth, false, http.Header{}, []byte(`{}`), ojson.NewDocString(`{}`))
	if errSnapshot != nil {
		t.Fatal(errSnapshot)
	}
	identityErr := helps.CheckCodexIdentityFinalHeaders(helps.WithCodexIdentity(t.Context(), snapshot), http.Header{"X-Codex-Turn-Metadata": []string{`{"session_id":"a","session_id":"b"}`}})
	if identityErr == nil {
		t.Fatal("duplicate final identity header did not return validation error")
	}
	for name, local := range map[string]error{"image": imageErr, "identity": identityErr} {
		for _, action := range []string{"continue", "continue-and-cooldown", "stop", "stop-and-cooldown"} {
			t.Run(name+"/"+action, func(t *testing.T) {
				rules := []config.RequestScopedErrorRule{{Status: 400, Match: []string{local.Error()}, Action: action}}
				for _, errLocal := range []error{local, fmt.Errorf("first: %w", local), fmt.Errorf("second: %w", fmt.Errorf("first: %w", local))} {
					if got, ok := coreauth.MatchRequestScopedErrorRules(rules, errLocal); ok || got != "" {
						t.Errorf("local error matched upstream rule: %T %q/%t", errLocal, got, ok)
					}
					var stop interface{ IsRequestStop() bool }
					if !errors.As(errLocal, &stop) || !stop.IsRequestStop() {
						t.Errorf("local input error is not request terminal: %T", errLocal)
					}
				}
				upstream := coreauth.NewRequestScopedError(local.Error(), http.StatusBadRequest)
				for _, errUpstream := range []error{upstream, fmt.Errorf("upstream wrapper: %w", upstream)} {
					if got, ok := coreauth.MatchRequestScopedErrorRules(rules, errUpstream); !ok || got != action {
						t.Errorf("ordinary upstream same-text policy changed: %q/%t want %q", got, ok, action)
					}
				}
			})
		}
	}
}

func TestCodexDeviceBridgeLateIdentityErrorRecovery(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("direct=%t/stream=%t", direct, stream), func(t *testing.T) {
				cfg := indexedImageConfig(config.CodexConvergenceDevice)
				auths := []*coreauth.Auth{{Provider: "codex", Attributes: map[string]string{"header:X-Codex-Turn-Metadata": `{"session_id":"a","session_id":"b"}`}, Metadata: map[string]any{"request_scoped_errors": []config.RequestScopedErrorRule{{Status: 400, Match: []string{"duplicate JSON key"}, Action: "continue-and-cooldown"}}}}, {Provider: "codex"}}
				h, executor := newBridgeValidationHarness(t, cfg, auths, stream)
				wire, contentType := promptBoundaryWire(t, "json", promptBoundaryAlias, stream, direct, []string{"edit source image"})
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				if response.Code != 400 || len(h.sent()) != 0 || !strings.Contains(response.Body.String(), "duplicate JSON key") {
					t.Fatalf("late identity validation did not stop before sending: %d %s %+v", response.Code, response.Body.String(), h.sent())
				}
				picks := h.selector.selected()
				if len(picks) != 1 || picks[0] != auths[0].ID || executor.refreshes.Load() != 0 {
					t.Fatalf("identity input failure retried: %v refresh=%d", picks, executor.refreshes.Load())
				}
				assertBridgeValidationHealthy(t, h, auths)
				// The operator corrects the invalid header; availability must already
				// be healthy before this update, rather than repaired by the update.
				updated, _ := h.manager.GetByID(auths[0].ID)
				delete(updated.Attributes, "header:X-Codex-Turn-Metadata")
				if _, errUpdate := h.manager.Update(t.Context(), updated); errUpdate != nil {
					t.Fatal(errUpdate)
				}
				recovery := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				assertIndexedImageTerminal(t, recovery, stream)
				picks = h.selector.selected()
				if len(picks) != 2 || picks[1] != auths[0].ID || len(h.sent()) != 1 {
					t.Fatalf("corrected next request did not retain selected credential: %v sends=%d", picks, len(h.sent()))
				}
				assertPromptBoundarySend(t, h.sent()[0], direct, "edit source image")
			})
		}
	}
}

func TestCodexDeviceBridgeInvalidSourceSelectedPolicy(t *testing.T) {
	policies := []struct {
		name                  string
		global                config.CodexConvergenceMode
		metadata              map[string]any
		apiKey, device, decoy bool
	}{
		{"default off", "", nil, false, false, false},
		{"explicit off", config.CodexConvergenceOff, nil, false, false, false},
		{"global device", config.CodexConvergenceDevice, nil, false, true, false},
		{"credential device over global off", config.CodexConvergenceOff, map[string]any{config.CodexConvergenceMetadataKey: "device"}, false, true, false},
		{"selected off beside device", config.CodexConvergenceDevice, map[string]any{config.CodexConvergenceMetadataKey: "off"}, false, false, true},
		{"null inherits device", config.CodexConvergenceDevice, map[string]any{config.CodexConvergenceMetadataKey: nil}, false, true, false},
		{"empty inherits device", config.CodexConvergenceDevice, map[string]any{config.CodexConvergenceMetadataKey: " "}, false, true, false},
		{"API key beside device", config.CodexConvergenceDevice, nil, true, false, true},
		{"SIWC material but actual outer OAuth image", config.CodexConvergenceDevice, map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "fixture-siwc"}}, false, true, false},
	}
	for _, policy := range policies {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", policy.name, stream), func(t *testing.T) {
				primary := &coreauth.Auth{Provider: "codex", Metadata: policy.metadata, Attributes: map[string]string{"priority": "100"}}
				if policy.apiKey {
					primary.Attributes["api_key"] = "fixture-key"
				}
				auths := []*coreauth.Auth{primary}
				if policy.decoy {
					auths = append(auths, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}})
				}
				h := newPromptBoundaryHarness(t, indexedImageConfig(policy.global), auths, stream)
				wire := bridgeValidationJSON(t, `{"prompt":"edit source image","images":[{"image_url":123}]}`, "gpt-image-2", stream)
				response := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(wire), h.handler.ImagesEdits)
				if policy.device {
					if response.Code != 400 || len(h.sent()) != 0 {
						t.Fatalf("actual device did not validate source: %d %s", response.Code, response.Body.String())
					}
				} else {
					assertIndexedImageTerminal(t, response, stream)
					sent := h.sent()
					if len(sent) != 1 || sent[0].path != "/images/edits" || ojson.GetBytesNoCopy(sent[0].body, "images.0.image_url").Raw != "123" {
						t.Fatalf("off/excluded source behavior changed: %+v", sent)
					}
				}
				picks := h.selector.selected()
				if len(picks) != 1 || picks[0] != primary.ID {
					t.Fatalf("candidate pool changed actual policy: %v", picks)
				}
			})
		}
	}
}

func TestCodexDeviceBridgeModeDeletionInherits(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			primary := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}
			h := newPromptBoundaryHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{primary}, stream)
			wire := bridgeValidationJSON(t, `{"prompt":"edit source image","images":[{"image_url":123}]}`, "gpt-image-2", stream)
			before := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(wire), h.handler.ImagesEdits)
			assertIndexedImageTerminal(t, before, stream)
			updated, _ := h.manager.GetByID(primary.ID)
			delete(updated.Metadata, config.CodexConvergenceMetadataKey)
			if _, errUpdate := h.manager.Update(t.Context(), updated); errUpdate != nil {
				t.Fatal(errUpdate)
			}
			after := performImagesEndpointRequest(t, imagesEditsPath, "application/json", bytes.NewReader(wire), h.handler.ImagesEdits)
			if after.Code != 400 || len(h.sent()) != 1 || len(h.selector.selected()) != 2 {
				t.Fatalf("deleted override reused old permissive policy: status=%d sends=%d picks=%v", after.Code, len(h.sent()), h.selector.selected())
			}
			assertBridgeValidationHealthy(t, h, []*coreauth.Auth{primary})
		})
	}
}

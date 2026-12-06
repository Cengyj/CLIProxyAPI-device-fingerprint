package openai

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type indexedImageUpload struct {
	field string
	data  []byte
}

type indexedImageCapture struct {
	path    string
	headers http.Header
	body    []byte
}

// The selector records actual selections instead of inferring them from pool membership.
type indexedImageSelector struct {
	mu    sync.Mutex
	order []string
	picks []string
}

func (s *indexedImageSelector) Pick(_ context.Context, _, _ string, _ coreexecutor.Options, candidates []*coreauth.Auth) (*coreauth.Auth, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.order {
		for _, auth := range candidates {
			if auth.ID == id {
				s.picks = append(s.picks, id)
				return auth, nil
			}
		}
	}
	return nil, fmt.Errorf("indexed image fixture has no eligible credential")
}

func (s *indexedImageSelector) selected() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.picks...)
}

type indexedImageHarness struct {
	handler  *OpenAIAPIHandler
	manager  *coreauth.Manager
	selector *indexedImageSelector
	mu       sync.Mutex
	captures []indexedImageCapture
}

func newIndexedImageHarness(t *testing.T, cfg *config.Config, auths []*coreauth.Auth, respond func(http.ResponseWriter, *http.Request, int)) *indexedImageHarness {
	t.Helper()
	h := &indexedImageHarness{selector: &indexedImageSelector{}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Errorf("read actual upstream request: %v", errRead)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		h.mu.Lock()
		h.captures = append(h.captures, indexedImageCapture{path: r.URL.Path, headers: r.Header.Clone(), body: body})
		sequence := len(h.captures)
		h.mu.Unlock()
		if respond != nil {
			respond(w, r, sequence)
			return
		}
		writeIndexedImageCompletion(w)
	}))
	t.Cleanup(upstream.Close)
	h.manager = coreauth.NewManager(nil, h.selector, nil)
	h.manager.SetConfig(cfg)
	h.manager.SetRetryConfig(0, 0, 0)
	h.manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: "fixture-indexed-image"}}})
	h.manager.RegisterExecutor(runtimeexecutor.NewCodexExecutor(cfg))
	h.manager.RegisterExecutor(runtimeexecutor.NewOpenAICompatExecutor("openai-compatibility", cfg))
	for index, auth := range auths {
		auth.ID = fmt.Sprintf("%s/%02d", t.Name(), index)
		auth.Status = coreauth.StatusActive
		if auth.Attributes == nil {
			auth.Attributes = map[string]string{}
		}
		auth.Attributes["base_url"] = upstream.URL
		if auth.Metadata == nil {
			auth.Metadata = map[string]any{}
		}
		auth.Metadata["access_token"] = "fixture-outer"
		auth.Metadata["account_id"] = "account-indexed"
		auth.Metadata["plan_type"] = "plus"
		h.selector.order = append(h.selector.order, auth.ID)
		if _, errRegister := h.manager.Register(t.Context(), auth); errRegister != nil {
			t.Fatal(errRegister)
		}
		models := []*registry.ModelInfo{
			{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: registry.OpenAIImageModelType},
			{ID: "fixture-indexed-image", Object: "model", OwnedBy: "openai", Type: registry.OpenAIImageModelType},
			{ID: "gpt-5.4", Object: "model", OwnedBy: "openai", Type: "codex"},
		}
		if auth.Provider != "codex" {
			models = []*registry.ModelInfo{{ID: "fixture-other-indexed-image", Object: "model", OwnedBy: "compat", Type: registry.OpenAIImageModelType}}
		}
		registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, models)
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
		h.manager.RefreshSchedulerEntry(auth.ID)
	}
	h.handler = NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, h.manager))
	return h
}

func (h *indexedImageHarness) sent() []indexedImageCapture {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]indexedImageCapture(nil), h.captures...)
}

func writeIndexedImageCompletion(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"indexed-image\",\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\",\"output_format\":\"png\"}],\"tool_usage\":{\"image_gen\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}}\n\n")
}

func indexedImageConfig(mode config.CodexConvergenceMode) *config.Config {
	cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: mode}}}
	cfg.GPTImage2BaseModel = "gpt-5.4"
	models := []config.PayloadModelRule{{Name: "*"}}
	cfg.Payload = config.PayloadConfig{
		Default:  []config.PayloadRule{{Models: models, Params: map[string]any{"prompt": "must-not-replace-source-prompt"}}},
		Override: []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "instructions": "operator-final"}}},
		Filter:   []config.PayloadFilterRule{{Models: models, Params: []string{"quality", "tools.0.quality"}}},
	}
	return cfg
}

func indexedImageMultipart(t *testing.T, fields [][2]string, files []indexedImageUpload) ([]byte, string) {
	t.Helper()
	var wire bytes.Buffer
	writer := multipart.NewWriter(&wire)
	for _, field := range fields {
		if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	for index, upload := range files {
		part, errPart := writer.CreateFormFile(upload.field, fmt.Sprintf("upload-%d.png", index))
		if errPart != nil {
			t.Fatal(errPart)
		}
		if _, errWrite := part.Write(upload.data); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	if errClose := writer.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	return wire.Bytes(), writer.FormDataContentType()
}

func assertIndexedImageTerminal(t *testing.T, response *httptest.ResponseRecorder, stream bool) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if stream {
		if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") ||
			strings.Count(response.Body.String(), `"type":"image_edit.completed"`) != 1 ||
			!strings.Contains(response.Body.String(), `"b64_json":"AA=="`) ||
			strings.Contains(response.Body.String(), "event: error") {
			t.Fatalf("missing image SSE terminal: %s", response.Body.String())
		}
		return
	}
	doc := ojson.NewDoc(response.Body.Bytes())
	if len(doc.Get("data").Array()) != 1 || doc.Get("data.0.b64_json").String() != "AA==" || doc.Get("usage.total_tokens").Int() != 3 {
		t.Fatalf("image output or usage was lost: %s", response.Body.String())
	}
}

func TestCodexDeviceIndexedMultipartUsesIngressOrder(t *testing.T) {
	cases := []struct {
		name   string
		fields []string
	}{
		{"indexed only", []string{"image[0]", "image[1]"}},
		{"reverse numbering", []string{"image[1]", "image[0]"}},
		{"sparse numbering", []string{"image[20]", "image[3]"}},
		{"repeated numbering", []string{"image[2]", "image[2]"}},
		{"mixed five files", []string{"image[3]", "image[]", "image", "image[3]", "image[0]"}},
		{"existing prefix compatibility", []string{"image[opaque", "image[named]"}},
		{"standard control", []string{"image", "image[]"}},
	}
	for caseIndex, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				cfg := indexedImageConfig(config.CodexConvergenceDevice)
				deleteInstructions := caseIndex%2 == 1
				if deleteInstructions {
					cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "instructions")
				}
				h := newIndexedImageHarness(t, cfg, []*coreauth.Auth{{Provider: "codex"}}, nil)
				streamText := "false"
				if stream {
					streamText = []string{"true", "1", " yes ", " ON "}[caseIndex%4]
				}
				fields := [][2]string{{"prompt", "edit original upload order"}, {"prompt", "ignored duplicate"}, {"stream", streamText}, {"stream", "ignored duplicate"}, {"n", "1"}, {"n", "ignored duplicate"}, {"quality", "high"}}
				if caseIndex%2 == 1 {
					fields = append(fields, [2]string{"model", "fixture-indexed-image"}, [2]string{"model", "ignored duplicate"})
				}
				files := []indexedImageUpload{{field: "mask", data: []byte{9}}}
				for index, field := range tc.fields {
					files = append(files, indexedImageUpload{field: field, data: []byte{byte(index + 1)}})
				}
				files = append(files, indexedImageUpload{field: "mask", data: []byte{10}})
				wire, contentType := indexedImageMultipart(t, fields, files)
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
				assertIndexedImageTerminal(t, response, stream)
				sent := h.sent()
				if len(sent) != 1 {
					t.Fatalf("model sends=%d, want one", len(sent))
				}
				doc := ojson.NewDoc(sent[0].body)
				if sent[0].path != "/responses" || doc.Get("model").String() != "gpt-5.4" || doc.Get("tools.0.model").String() != "gpt-image-2" || doc.Get("tools.0.action").String() != "edit" {
					t.Fatalf("wrong selected route or model: %s %s", sent[0].path, sent[0].body)
				}
				if sent[0].headers.Get("Authorization") != "Bearer fixture-outer" || sent[0].headers.Get("Chatgpt-Account-Id") != "account-indexed" {
					t.Fatalf("wrong selected OAuth account: %v", sent[0].headers)
				}
				content := doc.Get("input.0.content").Array()
				if len(content) != len(tc.fields)+1 || content[0].Get("text").String() != "edit original upload order" {
					t.Fatalf("image count or first scalar precedence changed: %s", sent[0].body)
				}
				// These vectors come from the upload bytes, never from a production image helper.
				encoded := []string{"AQ==", "Ag==", "Aw==", "BA==", "BQ=="}
				for index := range tc.fields {
					want := "data:application/octet-stream;base64," + encoded[index]
					if content[index+1].Get("type").String() != "input_image" || content[index+1].Get("image_url").String() != want {
						t.Fatalf("upload %d lost or reordered: %s", index, sent[0].body)
					}
				}
				if doc.Get("tools.0.input_image_mask.image_url").String() != "data:application/octet-stream;base64,CQ==" {
					t.Fatalf("first mask was not preserved: %s", sent[0].body)
				}
				if doc.Get("prompt").Exists() || doc.Get("audit").Raw != `["once"]` || doc.Get("quality").Exists() || doc.Get("tools.0.quality").Exists() {
					t.Fatalf("source presence or final payload barrier changed: %s", sent[0].body)
				}
				if deleteInstructions && doc.Get("instructions").Exists() || !deleteInstructions && doc.Get("instructions").String() != "operator-final" {
					t.Fatalf("final instruction override or removal was undone: %s", sent[0].body)
				}
			})
		}
	}
}

func TestCodexDeviceIndexedMultipartUsesSelectedCredential(t *testing.T) {
	cases := []struct {
		name      string
		mode      config.CodexConvergenceMode
		primary   *coreauth.Auth
		decoy     bool
		wantSend  bool
		userAgent string
	}{
		{name: "default off", primary: &coreauth.Auth{Provider: "codex"}},
		{name: "explicit off", mode: config.CodexConvergenceOff, primary: &coreauth.Auth{Provider: "codex"}},
		{name: "credential enables", mode: config.CodexConvergenceOff, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}}, wantSend: true},
		{name: "credential disables", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}},
		{name: "null inherits", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: nil}}, wantSend: true},
		{name: "empty inherits", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: " "}}, wantSend: true},
		{name: "selected off beside device", mode: config.CodexConvergenceOff, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}}, decoy: true},
		{name: "selected API key beside device", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Attributes: map[string]string{"api_key": "fixture-key"}}, decoy: true},
		{name: "selected other provider beside device", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "openai-compatibility", Attributes: map[string]string{"api_key": "fixture-key", "compat_name": "openai-compatibility", "provider_key": "openai-compatibility"}}, decoy: true},
		{name: "SIWC data ordinary OAuth", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"use_siwc": false, "siwc": map[string]any{"access_token": "fixture-siwc"}}}, wantSend: true},
		{name: "image route chooses outer OAuth", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "fixture-siwc"}}}, wantSend: true},
		{name: "CLI chooses outer OAuth", mode: config.CodexConvergenceDevice, primary: &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "fixture-siwc"}}}, wantSend: true, userAgent: "codex_cli_rs/0.129.0"},
	}
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				auths := []*coreauth.Auth{tc.primary.Clone()}
				if tc.decoy {
					auths = append(auths, &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}})
				}
				h := newIndexedImageHarness(t, indexedImageConfig(tc.mode), auths, nil)
				fields := [][2]string{{"prompt", "scope fixture"}, {"stream", fmt.Sprint(stream)}}
				if tc.primary.Provider != "codex" {
					fields = append(fields, [2]string{"model", "fixture-other-indexed-image"})
				}
				wire, contentType := indexedImageMultipart(t, fields, []indexedImageUpload{{field: "image[0]", data: []byte{1}}, {field: "image[1]", data: []byte{2}}})
				response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), func(c *gin.Context) {
					if tc.userAgent != "" {
						c.Request.Header.Set("User-Agent", tc.userAgent)
					}
					h.handler.ImagesEdits(c)
				})
				sent := h.sent()
				if tc.wantSend {
					assertIndexedImageTerminal(t, response, stream)
					if len(sent) != 1 || sent[0].headers.Get("Authorization") != "Bearer fixture-outer" {
						t.Fatalf("ordinary OAuth selection did not reach upstream exactly once: %+v", sent)
					}
				} else {
					if response.Code != http.StatusBadRequest || len(sent) != 0 || !strings.Contains(response.Body.String(), "Invalid request: image is required") {
						t.Fatalf("legacy rejection changed or leaked upstream: status=%d sends=%d body=%s", response.Code, len(sent), response.Body.String())
					}
				}
				picks := h.selector.selected()
				if tc.wantSend || tc.decoy || tc.mode == config.CodexConvergenceDevice {
					if len(picks) != 1 || picks[0] != auths[0].ID {
						t.Fatalf("selected another credential to bypass validation: %v", picks)
					}
				} else if len(picks) != 0 {
					t.Fatalf("plain off changed early ingress validation: %v", picks)
				}
			})
		}
	}
}

func TestCodexDeviceIndexedMultipartValidationBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		files   []indexedImageUpload
		message string
	}{
		{"no uploads", nil, "image is required"},
		{"mask only", []indexedImageUpload{{field: "mask", data: []byte{1}}}, "image is required"},
		{"unrelated field", []indexedImageUpload{{field: "image_other", data: []byte{1}}}, "image is required"},
		{"empty indexed image", []indexedImageUpload{{field: "image[0]"}}, "image file must be nonempty"},
		{"empty mask", []indexedImageUpload{{field: "image[0]", data: []byte{1}}, {field: "mask"}}, "image file must be nonempty"},
		{"six indexed images", []indexedImageUpload{{field: "image[5]", data: []byte{1}}, {field: "image[4]", data: []byte{2}}, {field: "image[3]", data: []byte{3}}, {field: "image[2]", data: []byte{4}}, {field: "image[1]", data: []byte{5}}, {field: "image[0]", data: []byte{6}}}, "at most 5 images"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, nil)
			wire, contentType := indexedImageMultipart(t, [][2]string{{"prompt", "boundary fixture"}}, tc.files)
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || !strings.Contains(response.Body.String(), tc.message) {
				t.Fatalf("unexpected local validation: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
			}
		})
	}
	t.Run("numbered scalar without filename", func(t *testing.T) {
		h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, nil)
		wire, contentType := indexedImageMultipart(t, [][2]string{{"prompt", "boundary fixture"}, {"image[0]", "plain text is not an upload"}}, nil)
		response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
		if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || !strings.Contains(response.Body.String(), "Invalid request: image is required") || len(h.selector.selected()) != 0 {
			t.Fatalf("scalar masqueraded as an upload: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
		}
	})
}

func TestCodexDeviceIndexedMultipartFileSizeBoundary(t *testing.T) {
	const limit = 20 << 20
	for _, size := range []int{limit, limit + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, nil)
			data := bytes.Repeat([]byte{0xab}, size)
			wire, contentType := indexedImageMultipart(t, [][2]string{{"prompt", "file size boundary"}}, []indexedImageUpload{{field: "image[0]", data: data}})
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			sent := h.sent()
			if size > limit {
				if response.Code != http.StatusBadRequest || len(sent) != 0 || !strings.Contains(response.Body.String(), "image file must be nonempty and no larger than 20 MiB") {
					t.Fatalf("oversized upload escaped validation: status=%d sends=%d body=%s", response.Code, len(sent), response.Body.String())
				}
				return
			}
			assertIndexedImageTerminal(t, response, false)
			if len(sent) != 1 {
				t.Fatalf("valid boundary upload sends=%d, want one", len(sent))
			}
			encoded := ojson.GetBytes(sent[0].body, "input.0.content.1.image_url").String()
			const prefix = "data:application/octet-stream;base64,"
			if !strings.HasPrefix(encoded, prefix) {
				t.Fatal("valid boundary upload has no image data URL")
			}
			decoded, errDecode := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, prefix))
			if errDecode != nil || !bytes.Equal(decoded, data) || ojson.GetBytes(sent[0].body, "audit").Raw != `["once"]` {
				t.Fatalf("valid boundary upload was truncated or rules repeated: decoded=%d err=%v", len(decoded), errDecode)
			}
		})
	}
}

type indexedImageRewriteHost struct {
	rewrite func(pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse
}

func (*indexedImageRewriteHost) HasStreamInterceptors() bool  { return false }
func (*indexedImageRewriteHost) HasRequestInterceptors() bool { return true }

func (*indexedImageRewriteHost) InterceptRequestBeforeAuth(context.Context, pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return pluginapi.RequestInterceptResponse{}
}

func (h *indexedImageRewriteHost) InterceptRequestAfterAuth(_ context.Context, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return h.rewrite(req)
}

func (*indexedImageRewriteHost) InterceptResponse(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	return pluginapi.ResponseInterceptResponse{}
}

func (*indexedImageRewriteHost) InterceptStreamChunk(context.Context, pluginapi.StreamChunkInterceptRequest) pluginapi.StreamChunkInterceptResponse {
	return pluginapi.StreamChunkInterceptResponse{}
}

func TestCodexDeviceIndexedMultipartKeepsPluginReplacement(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, nil)
			var mu sync.Mutex
			var intercepted [][]byte
			h.handler.BaseAPIHandler.SetPluginHost(&indexedImageRewriteHost{rewrite: func(req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
				mu.Lock()
				intercepted = append(intercepted, bytes.Clone(req.Body))
				mu.Unlock()
				return pluginapi.RequestInterceptResponse{
					Headers: http.Header{"Content-Type": {"application/json"}},
					Body:    []byte(`{"model":"gpt-image-2","prompt":"plugin replacement","images":[{"image_url":"data:image/png;base64,CA=="}],"n":1}`),
				}
			}})
			wire, contentType := indexedImageMultipart(t, [][2]string{{"prompt", "must not return"}, {"stream", fmt.Sprint(stream)}}, []indexedImageUpload{{field: "image[0]", data: []byte{1}}, {field: "mask", data: []byte{9}}})
			before := bytes.Clone(wire)
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			assertIndexedImageTerminal(t, response, stream)
			sent := h.sent()
			if len(sent) != 1 {
				t.Fatalf("model sends=%d, want one", len(sent))
			}
			doc := ojson.NewDoc(sent[0].body)
			if doc.Get("input.0.content.0.text").String() != "plugin replacement" || doc.Get("input.0.content.1.image_url").String() != "data:image/png;base64,CA==" || doc.Get("tools.0.input_image_mask").Exists() || doc.Get("audit").Raw != `["once"]` {
				t.Fatalf("old source replaced plugin semantics: %s", sent[0].body)
			}
			mu.Lock()
			calls := len(intercepted)
			mu.Unlock()
			if calls != 1 || !bytes.Equal(before, wire) {
				t.Fatalf("interceptor ran %d times or shared ingress bytes were mutated", calls)
			}
		})
	}
}

func TestCodexDeviceIndexedMultipartDoesNotRestorePluginContentType(t *testing.T) {
	h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceDevice), []*coreauth.Auth{{Provider: "codex"}}, nil)
	h.handler.BaseAPIHandler.SetPluginHost(&indexedImageRewriteHost{rewrite: func(pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
		return pluginapi.RequestInterceptResponse{Headers: http.Header{"Content-Type": {"application/json"}}}
	}})
	wire, contentType := indexedImageMultipart(t, [][2]string{{"prompt", "must not restore old source"}}, []indexedImageUpload{{field: "image[0]", data: []byte{1}}})
	response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
	if response.Code != http.StatusBadRequest || len(h.sent()) != 0 || !strings.Contains(response.Body.String(), "invalid OpenAI image request JSON") {
		t.Fatalf("old Content-Type/source was restored over plugin changes: status=%d sends=%d body=%s", response.Code, len(h.sent()), response.Body.String())
	}
}

func TestCodexDeviceIndexedMultipartRechecksCredentialAfterFailure(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			auths := []*coreauth.Auth{
				{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}},
				{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "off"}},
			}
			h := newIndexedImageHarness(t, indexedImageConfig(config.CodexConvergenceOff), auths, func(w http.ResponseWriter, r *http.Request, sequence int) {
				if sequence == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":{"message":"fixture temporary failure","type":"server_error"}}`)
					return
				}
				if r.URL.Path == "/images/edits" {
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\"}\n\n")
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
					}
					return
				}
				writeIndexedImageCompletion(w)
			})
			fields := [][2]string{{"prompt", "reselection fixture"}, {"stream", fmt.Sprint(stream)}}
			wire, contentType := indexedImageMultipart(t, fields, []indexedImageUpload{{field: "image[0]", data: []byte{1}}})
			before := bytes.Clone(wire)
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			sent := h.sent()
			picks := h.selector.selected()
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "Invalid request: image is required") || len(sent) != 1 {
				t.Fatalf("device policy leaked after credential reselection: status=%d sends=%d body=%s", response.Code, len(sent), response.Body.String())
			}
			if len(picks) != 2 || picks[0] != auths[0].ID || picks[1] != auths[1].ID || sent[0].path != "/responses" {
				t.Fatalf("did not exercise device-to-off reselection: picks=%v sends=%+v", picks, sent)
			}
			if !bytes.Equal(wire, before) {
				t.Fatal("retry mutated shared multipart source")
			}
			standard, standardType := indexedImageMultipart(t, fields, []indexedImageUpload{{field: "image", data: []byte{1}}})
			recovery := performImagesEndpointRequest(t, imagesEditsPath, standardType, bytes.NewReader(standard), h.handler.ImagesEdits)
			assertIndexedImageTerminal(t, recovery, stream)
			sent = h.sent()
			if len(sent) != 2 || sent[1].path != "/images/edits" {
				t.Fatalf("next standard off request did not recover through its original route: %+v", sent)
			}
		})
	}
}

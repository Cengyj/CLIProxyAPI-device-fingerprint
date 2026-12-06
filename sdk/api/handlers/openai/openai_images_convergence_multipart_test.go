package openai

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexDeviceMultipartPreservesIngressImageOrder(t *testing.T) {
	for _, override := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, reverse := range []bool{false, true} {
				t.Run(fmt.Sprintf("credential=%t/stream=%t/reverse=%t", override, stream, reverse), func(t *testing.T) {
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
					cfg.GPTImage2BaseModel = "gpt-5.4"
					cfg.Payload = config.PayloadConfig{
						Default:  []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"prompt": "unexpected-default"}}},
						Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}},
					}
					captured := make(chan []byte, 1)
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- body
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"image-order\",\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}]}}\n\n")
					}))
					defer upstream.Close()
					auth := &coreauth.Auth{ID: t.Name(), Provider: "codex", Status: coreauth.StatusActive, Attributes: map[string]string{"base_url": upstream.URL}, Metadata: map[string]any{"access_token": "fixture", "account_id": "account-A", "plan_type": "plus"}}
					if override {
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
						auth.Metadata[config.CodexConvergenceMetadataKey] = "device"
					}
					manager := coreauth.NewManager(nil, &coreauth.RoundRobinSelector{}, nil)
					manager.SetConfig(cfg)
					manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{"codex": {{Name: "gpt-image-2", Alias: "fixture-image"}}})
					manager.RegisterExecutor(runtimeexecutor.NewCodexExecutor(cfg))
					if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
						t.Fatal(errRegister)
					}
					registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: registry.OpenAIImageModelType}, {ID: "fixture-image", Object: "model", OwnedBy: "openai", Type: registry.OpenAIImageModelType}, {ID: "gpt-5.4", Object: "model", OwnedBy: "openai", Type: "codex"}})
					defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
					manager.RefreshSchedulerEntry(auth.ID)
					handler := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
					for attempt := 0; attempt < 8; attempt++ {
						var wire bytes.Buffer
						writer := multipart.NewWriter(&wire)
						// Exercise the default route and the generic image alias route.
						fieldsToWrite := [][2]string{{"prompt", "edit in given order"}, {"prompt", "ignored duplicate"}, {"stream", fmt.Sprint(stream)}, {"stream", "invalid duplicate"}, {"n", "1"}, {"n", "invalid duplicate"}}
						if stream {
							fieldsToWrite[2][1] = []string{"true", "1", " yes ", " ON ", "TRUE", " 1 ", "YES", "on"}[attempt]
						} else {
							fieldsToWrite[2][1] = []string{"false", "0", " no ", " OFF ", "", "invalid", "FALSE", " off "}[attempt]
						}
						if attempt >= 4 {
							fieldsToWrite = append(fieldsToWrite, [2]string{"model", "fixture-image"}, [2]string{"model", "ignored duplicate"})
						}
						for _, field := range fieldsToWrite {
							if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
								t.Fatal(errWrite)
							}
						}
						fields := []string{"image", "image[]"}
						if reverse {
							fields[0], fields[1] = fields[1], fields[0]
						}
						for i, field := range append(fields, "mask") {
							part, errPart := writer.CreateFormFile(field, fmt.Sprintf("image-%d.png", i))
							if errPart != nil {
								t.Fatal(errPart)
							}
							if _, errWrite := part.Write([]byte{byte(i + 1)}); errWrite != nil {
								t.Fatal(errWrite)
							}
						}
						if errClose := writer.Close(); errClose != nil {
							t.Fatal(errClose)
						}
						response := performImagesEndpointRequest(t, imagesEditsPath, writer.FormDataContentType(), bytes.NewReader(wire.Bytes()), handler.ImagesEdits)
						if response.Code != http.StatusOK {
							t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
						}
						var body []byte
						select {
						case body = <-captured:
						default:
							t.Fatal("no actual upstream request")
						}
						doc := ojson.NewDoc(body)
						if doc.Get("input.0.content.1.image_url").String() != "data:application/octet-stream;base64,AQ==" || doc.Get("input.0.content.2.image_url").String() != "data:application/octet-stream;base64,Ag==" || doc.Get("tools.0.input_image_mask.image_url").String() != "data:application/octet-stream;base64,Aw==" {
							t.Fatalf("ingress order or mask lost: %s", body)
						}
						if doc.Get("prompt").Exists() || doc.Get("audit").Raw != `["once"]` || doc.Get("tools.0.model").String() != "gpt-image-2" {
							t.Fatalf("source presence, final rules or default model changed: %s", body)
						}
						if doc.Get("input.0.content.0.text").String() != "edit in given order" {
							t.Fatalf("scalar source precedence changed: %s", body)
						}
					}
				})
			}
		}
	}
}

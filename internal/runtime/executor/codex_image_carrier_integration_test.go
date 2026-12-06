package executor

import (
	"context"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The reference repairs the carrier before local image tools / internal threads
// return early. The final user rules still outrank all built-in model selection.
func TestCodexConvergenceImageCarrierActualSends(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, stream := range []bool{false, true} {
			for _, sample := range []string{"ordinary", "local_tool", "internal_subagent"} {
				for _, rule := range []string{"none", "override", "delete"} {
					t.Run(fmt.Sprintf("%s/stream=%t/%s/%s", transport, stream, sample, rule), func(t *testing.T) {
						server, captured, _ := newCodexHostedImageTestServer(t, transport)
						cfg := codexIdentityIntegrationConfig()
						cfg.DisableImageGeneration = config.DisableImageGenerationOff
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						wantModel := "gpt-5.5"
						switch rule {
						case "override":
							cfg.Payload.Override[0].Params["model"] = "operator-final"
							wantModel = "operator-final"
						case "delete":
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"model"}}}
							wantModel = ""
						}
						doc := ojson.NewDocString(`{"model":"gpt-image-2","input":[{"role":"user","content":"draw a circle"}],"instructions":"base"}`)
						switch sample {
						case "local_tool":
							_ = doc.SetRaw("tools", `[{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen","parameters":{"type":"object"}}]},{"type":"image_generation"}]`)
						case "internal_subagent":
							_ = doc.Set("client_metadata.x-openai-subagent", "review")
						}
						var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
						if transport == "websocket" {
							exec = NewCodexWebsocketsExecutor(cfg)
						}
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream}
						codexIdentityIntegrationRun(t, exec, context.Background(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-image-2", Payload: doc.Bytes()}, opts, stream)
						wire := <-captured
						got := ojson.ParseBytes(wire.body)
						if got.Get("model").String() != wantModel {
							t.Errorf("carrier=%q want=%q body=%s", got.Get("model").String(), wantModel, wire.body)
						}
						if rule == "delete" && got.Get("model").Exists() {
							t.Error("filtered model restored")
						}
						if got.Get("audit").Raw != `["once"]` {
							t.Errorf("rules not once: %s", wire.body)
						}
						if sample == "local_tool" {
							for _, tool := range got.Get("tools").Array() {
								if tool.Get("type").String() == "image_generation" {
									t.Errorf("hosted tool survived local-tool branch: %s", wire.body)
								}
							}
						}
					})
				}
			}
		}
	}
}

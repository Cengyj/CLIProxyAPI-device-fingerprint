package executor

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexImageBridgeFinalPayloadBarrier(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, stream := range []bool{false, true} {
			for _, rule := range []string{"normal", "override", "filter"} {
				t.Run(fmt.Sprintf("%s/stream=%v/%s", transport, stream, rule), func(t *testing.T) {
					server, captured, _ := newCodexHostedImageTestServer(t, transport)
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					switch rule {
					case "override":
						cfg.Payload.Override[0].Params["instructions"] = "operator-final"
						cfg.Payload.Override[0].Params["tools"] = []any{map[string]any{"type": "function", "name": "operator_tool"}}
						cfg.Payload.Override[0].Params["tool_choice"] = "auto"
						cfg.Payload.Override[0].Params["reasoning.effort"] = "low"
					case "filter":
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"instructions", "tools", "tool_choice"}}}
					}
					var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if transport == "websocket" {
						exec = NewCodexWebsocketsExecutor(cfg)
					}
					payload := []byte(`{"model":"gpt-5.5","input":[{"role":"user","content":"$imagegen draw a cat"}],"reasoning":{"effort":"medium","summary":"auto"},"instructions":"base"}`)
					finalized := 0
					opts := core.Options{Stream: stream, SourceFormat: sdktranslator.FormatOpenAIResponse, Metadata: map[string]any{core.FinalizedResponseFormatCallbackMetadataKey: func(string) { finalized++ }}}
					output := codexIdentityIntegrationRun(t, exec, context.Background(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-5.5", Payload: payload}, opts, stream)
					wire := <-captured
					doc := ojson.NewDoc(wire.body)
					if finalized != 1 || doc.Get("audit").Raw != `["once"]` {
						t.Fatalf("rules not evaluated exactly once: count=%d body=%s", finalized, wire.body)
					}
					if !strings.Contains(string(output), "resp_hosted_image") {
						t.Fatalf("terminal response lost: %s", output)
					}
					switch rule {
					case "normal":
						if doc.Get("tools.0.action").String() != "generate" || doc.Get("tools.0.model").String() != "gpt-image-2" || doc.Get("tools.0.output_format").Exists() || doc.Get("tool_choice.type").String() != "image_generation" {
							t.Fatalf("reference bridge tool was not sent: %s", wire.body)
						}
						if !strings.HasPrefix(doc.Get("instructions").String(), "base\n\n<cliproxy-codex-image-generation>") || doc.Get("reasoning.effort").Exists() || doc.Get("reasoning.summary").String() != "auto" {
							t.Fatalf("bridge instructions/reasoning differ: %s", wire.body)
						}
					case "override":
						if doc.Get("instructions").String() != "operator-final" || doc.Get("tools.0.name").String() != "operator_tool" || doc.Get("tools.#").Int() != 1 || doc.Get("tool_choice").String() != "auto" || doc.Get("reasoning.effort").String() != "low" {
							t.Fatalf("bridge overwrote user rules: %s", wire.body)
						}
					case "filter":
						for _, key := range []string{"instructions", "tools", "tool_choice"} {
							if doc.Get(key).Exists() {
								t.Fatalf("bridge restored %s: %s", key, wire.body)
							}
						}
					}
				})
			}
		}
	}
}

func TestCodexImageBridgePolicyExclusions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		apiKey  bool
		summary bool
	}{
		{name: "default_disabled"}, {name: "api_key", enabled: true, apiKey: true}, {name: "summary", enabled: true, summary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			if tc.enabled {
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			}
			auth := codexIdentityIntegrationAuth("http://unused.invalid")
			if tc.apiKey {
				auth.Attributes["api_key"] = "synthetic-key"
			}
			ctx := context.Background()
			if tc.summary {
				ctx = withCodexCompactionSummary(ctx, "gpt-5.5")
			}
			doc := ojson.NewDocString(`{"model":"gpt-5.5","input":"hello","instructions":"base"}`)
			if _, err := prepareCodexImageGenerationToolsDoc(ctx, doc, cfg, "gpt-5.5", auth, nil); err != nil {
				t.Fatal(err)
			}
			if doc.Get("instructions").String() != "base" || doc.Get("tools.0.action").Exists() || doc.Get("tools.0.model").Exists() {
				t.Fatalf("bridge entered excluded branch: %s", doc.String())
			}
		})
	}
}

func TestCodexImageBridgeUsesActualAuthenticationBranch(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, branch := range []string{"oauth", "api_key", "siwc", "siwc_credential_codex_client"} {
			t.Run(transport+"/"+branch, func(t *testing.T) {
				server, captured, _ := newCodexHostedImageTestServer(t, transport)
				cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
				auth := codexIdentityIntegrationAuth(server.URL)
				headers := make(http.Header)
				if branch == "api_key" {
					auth.Attributes["api_key"] = "synthetic-key"
				}
				if strings.HasPrefix(branch, "siwc") {
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc", "client_id": "oaiapp_fixture"}
					if branch == "siwc_credential_codex_client" {
						headers.Set("User-Agent", "codex_cli_rs/0.154.0")
					}
				}
				var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if transport == "websocket" {
					exec = NewCodexWebsocketsExecutor(cfg)
				}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
				payload := []byte(`{"model":"gpt-5.5","input":[{"role":"user","content":"hello"}],"instructions":"base"}`)
				codexIdentityIntegrationRun(t, exec, context.Background(), auth, core.Request{Model: "gpt-5.5", Payload: payload}, opts, false)
				wire := <-captured
				want := branch == "oauth" || branch == "siwc_credential_codex_client"
				if got := strings.Contains(ojson.GetBytes(wire.body, "instructions").String(), "<cliproxy-codex-image-generation>"); got != want {
					t.Fatalf("bridge=%v want=%v body=%s", got, want, wire.body)
				}
			})
		}
	}
}

// The reference accepts forced hosted tools on Lite. Off keeps the original
// local rejection; final user filters remain the last semantic operation.
func TestCodexImageBridgeLiteModeBoundary(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, filtered := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/filter=%v", transport, mode, filtered), func(t *testing.T) {
					server, captured, calls := newCodexHostedImageTestServer(t, transport)
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: mode}}}
					if filtered {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"tools", "tool_choice"}}}
					}
					var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if transport == "websocket" {
						exec = NewCodexWebsocketsExecutor(cfg)
					}
					payload := []byte(`{"model":"gpt-6-sol","input":[{"role":"user","content":"$imagegen draw a cat"}],"tools":[{"type":"image_generation","complexity":"high"}],"tool_choice":{"type":"image_generation"}}`)
					_, err := exec.Execute(t.Context(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-6-sol", Payload: payload}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse})
					if mode == config.CodexConvergenceOff && !filtered {
						assertCodexHostedImageRequestError(t, err)
						if calls.Load() != 0 {
							t.Fatal("off Lite rejection sent a request")
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					wire := <-captured
					doc := ojson.NewDoc(wire.body)
					if filtered {
						if doc.Get("tools").Exists() || doc.Get("tool_choice").Exists() {
							t.Fatal("final filter was undone")
						}
					} else if doc.Get("tools.0.complexity").String() != "high" || doc.Get("tools.0.model").Exists() || doc.Get("tools.0.action").Exists() {
						t.Fatalf("reference existing tool rule differs: %s", wire.body)
					}
				})
			}
		}
	}
}

func TestCodexImageBridgeManagedInstructions(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, stream := range []bool{false, true} {
			for _, rule := range []string{"normal", "override", "filter"} {
				t.Run(fmt.Sprintf("%s/stream=%v/%s", transport, stream, rule), func(t *testing.T) {
					server, captured, _ := newCodexHostedImageTestServer(t, transport)
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					if rule == "override" {
						cfg.Payload.Override[0].Params["instructions"] = "final-operator"
					} else if rule == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"instructions"}}}
					}
					var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if transport == "websocket" {
						exec = NewCodexWebsocketsExecutor(cfg)
					}
					opts := managedInstructionsOptions(t)
					for index, input := range []string{
						`{"input":"hello","instructions":"original baseline","client_metadata":{"cpa_session_instructions":"start"}}`,
						`{"input":"hello again","client_metadata":{"cpa_session_instructions":"reuse"}}`,
						`{"input":"hello last","instructions":"extra turn","client_metadata":{"cpa_session_instructions":"reuse"}}`,
					} {
						codexIdentityIntegrationRun(t, exec, t.Context(), codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-5.5", Payload: []byte(input)}, opts, stream)
						doc := ojson.NewDoc((<-captured).body)
						if doc.Get("input.0.content.0.text").String() != "original baseline" || doc.Get("audit").Raw != `["once"]` {
							t.Fatalf("turn %d baseline or finalizer changed: %s", index, doc.String())
						}
						value := doc.Get("instructions")
						switch rule {
						case "normal":
							if strings.Count(value.String(), "<cliproxy-codex-image-generation>") != 1 || (index == 2 && !strings.HasPrefix(value.String(), "extra turn\n\n")) {
								t.Fatalf("turn %d bridge guidance lost after session preparation: %s", index, doc.String())
							}
						case "override":
							if value.String() != "final-operator" {
								t.Fatal("user instructions were overwritten")
							}
						case "filter":
							if value.Exists() {
								t.Fatal("deleted instructions restored")
							}
						}
					}
				})
			}
		}
	}
}

func TestCodexImageBridgeNativeLiteModelOptionalTool(t *testing.T) {
	for _, model := range []string{"gpt-5.6-sol", "gpt-6-sol"} {
		for _, tc := range []struct {
			name, body string
			wantForce  bool
			headers    http.Header
			wantTool   bool
		}{
			{name: "ordinary", body: `{"input":"ordinary request","instructions":""}`, wantTool: true},
			{name: "intent", body: `{"input":"$imagegen draw a cat"}`, wantTool: true, wantForce: true},
			{name: "effort", body: `{"input":"$imagegen draw a cat","reasoning":{"effort":"medium"}}`, wantTool: true, wantForce: true},
			{name: "explicit_lite_header", body: `{"input":"$imagegen draw a cat"}`, headers: http.Header{"X-Openai-Internal-Codex-Responses-Lite": {"true"}}, wantTool: true, wantForce: true},
			{name: "explicit_lite_body", body: `{"input":"$imagegen draw a cat","client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":true}}`, wantTool: true, wantForce: true},
		} {
			t.Run(model+"/"+tc.name, func(t *testing.T) {
				cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
				doc := ojson.NewDocString(tc.body)
				guidance, err := prepareCodexImageGenerationToolsDoc(t.Context(), doc, cfg, model, codexIdentityIntegrationAuth("http://unused.invalid"), tc.headers)
				if err != nil {
					t.Fatal(err)
				}
				if guidance != tc.wantTool || doc.Get("tools.0.type").Exists() != tc.wantTool {
					t.Fatalf("optional tool eligibility differs: guidance=%v body=%s", guidance, doc.String())
				}
				if tc.wantTool && (doc.Get("tools.0.action").String() != "generate" || doc.Get("tools.0.model").String() != "gpt-image-2") {
					t.Fatalf("optional tool fields missing: %s", doc.String())
				}
				if doc.Get("tool_choice").Exists() != tc.wantForce {
					t.Fatalf("reference forced choice differs: %s", doc.String())
				}
			})
		}
	}
}

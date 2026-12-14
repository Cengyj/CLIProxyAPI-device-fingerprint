package executor

import (
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexRound3ChatJSONObjectPreserved(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintOff, config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, transport := range []string{"http", "websocket"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", mode, transport, stream), func(t *testing.T) {
					server, captured, _ := newCodexHostedImageTestServer(t, transport)
					cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: mode}}, SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
					request := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","messages":[{"role":"system","content":"Return JSON with the exact requested keys."},{"role":"user","content":"{\"ok\":true}"}],"response_format":{"type":"json_object"}}`)}
					executeCodexRound3Request(t, transport, stream, cfg, server.URL, request, sdktranslator.FormatOpenAI)
					upstream := <-captured
					if got := ojson.GetBytes(upstream.body, "text.format.type").String(); got != "json_object" {
						t.Fatalf("JSON mode was lost: text.format.type=%q body=%s", got, upstream.body)
					}
					if got := ojson.GetBytes(upstream.body, "input.0.content.0.text").String(); got != "Return JSON with the exact requested keys." {
						t.Fatalf("system instruction changed: %s", upstream.body)
					}
				})
			}
		}
	}
}

func executeCodexRound3Request(t *testing.T, transport string, stream bool, cfg *config.Config, baseURL string, request cliproxyexecutor.Request, format sdktranslator.Format) {
	t.Helper()
	executor := NewCodexExecutor(cfg)
	execute := executor.Execute
	executeStream := executor.ExecuteStream
	if transport == "websocket" {
		ws := NewCodexWebsocketsExecutor(cfg)
		execute, executeStream = ws.Execute, ws.ExecuteStream
	}
	options := cliproxyexecutor.Options{SourceFormat: format, Stream: stream}
	auth := fingerprintExecutorAuth(baseURL)
	if stream {
		result, errExecute := executeStream(t.Context(), auth, request, options)
		if errExecute != nil {
			t.Fatal(errExecute)
		}
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
		}
	} else if _, errExecute := execute(t.Context(), auth, request, options); errExecute != nil {
		t.Fatal(errExecute)
	}
}

func TestCodexRound3OutputBudgetExactNumbers(t *testing.T) {
	for _, number := range []string{"1.0000000000000000001", "1.5", "9007199254740993", "9223372036854775808", "-0", "1e0"} {
		for _, source := range []struct {
			name   string
			format sdktranslator.Format
			body   string
		}{
			{"responses", sdktranslator.FormatOpenAIResponse, `{"input":"Return JSON","max_output_tokens":%s}`},
			{"responses-legacy", sdktranslator.FormatOpenAIResponse, `{"input":"Return JSON","max_tokens":%s}`},
			{"chat", sdktranslator.FormatOpenAI, `{"messages":[{"role":"user","content":"Return JSON"}],"max_tokens":%s}`},
			{"claude", sdktranslator.FormatClaude, `{"messages":[{"role":"user","content":"Return JSON"}],"max_tokens":%s}`},
			{"gemini", sdktranslator.FormatGemini, `{"contents":[{"role":"user","parts":[{"text":"Return JSON"}]}],"generationConfig":{"maxOutputTokens":%s}}`},
			{"interactions", sdktranslator.FormatInteractions, `{"input":"Return JSON","generation_config":{"max_output_tokens":%s}}`},
		} {
			for _, transport := range []string{"http", "websocket"} {
				t.Run(source.name+"/"+number+"/"+transport, func(t *testing.T) {
					server, captured, _ := newCodexHostedImageTestServer(t, transport)
					cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
					request := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(fmt.Sprintf(source.body, number))}
					// Round4 corrects invalid legacy-source conversion without
					// changing the Round3 native/Interactions raw-token contract.
					legacy := source.name != "responses" && source.name != "interactions"
					invalid := number == "1.0000000000000000001" || number == "1.5" || number == "9223372036854775808" || number == "-0"
					errExecute := executeCodexRound4BudgetRequest(t, transport, true, cfg, server.URL, request, source.format)
					if legacy && invalid {
						assertCodexRound4BudgetRejection(t, errExecute)
						if len(captured) != 0 {
							t.Fatal("invalid legacy budget was sent upstream")
						}
						return
					}
					if errExecute != nil {
						t.Fatal(errExecute)
					}
					upstream := <-captured
					want := number
					if number == "1e0" {
						want = "16"
					}
					if got := ojson.GetBytes(upstream.body, "max_output_tokens").Raw; got != want {
						t.Fatalf("budget number changed: got=%s want=%s body=%s", got, want, upstream.body)
					}
				})
			}
		}
	}
}

func TestCodexRound3StructuredOutputAndBudgetUserRulesFinal(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, filter := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/filter=%t", transport, filter), func(t *testing.T) {
				server, captured, _ := newCodexHostedImageTestServer(t, transport)
				models := []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}
				cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
				if filter {
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"text", "max_output_tokens"}}}
				} else {
					cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"text.format.type": "text", "max_output_tokens": 8}}}
				}
				request := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(`{"messages":[{"role":"user","content":"Return JSON"}],"response_format":{"type":"json_object"},"max_tokens":1}`)}
				executeCodexRound3Request(t, transport, true, cfg, server.URL, request, sdktranslator.FormatOpenAI)
				upstream := <-captured
				if filter {
					if ojson.GetBytes(upstream.body, "text").Exists() || ojson.GetBytes(upstream.body, "max_output_tokens").Exists() {
						t.Fatalf("user-filtered fields restored: %s", upstream.body)
					}
				} else if ojson.GetBytes(upstream.body, "text.format.type").String() != "text" || ojson.GetBytes(upstream.body, "max_output_tokens").Int() != 8 {
					t.Fatalf("user override lost: %s", upstream.body)
				}
			})
		}
	}
}

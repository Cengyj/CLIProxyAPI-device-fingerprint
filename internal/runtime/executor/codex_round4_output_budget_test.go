package executor

import (
	"errors"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func executeCodexRound4BudgetRequest(t *testing.T, transport string, stream bool, cfg *config.Config, baseURL string, request cliproxyexecutor.Request, format sdktranslator.Format) error {
	t.Helper()
	executor := NewCodexExecutor(cfg)
	execute, executeStream := executor.Execute, executor.ExecuteStream
	if transport == "websocket" {
		websocketExecutor := NewCodexWebsocketsExecutor(cfg)
		execute, executeStream = websocketExecutor.Execute, websocketExecutor.ExecuteStream
	}
	options := cliproxyexecutor.Options{SourceFormat: format, Stream: stream}
	auth := fingerprintExecutorAuth(baseURL)
	if !stream {
		_, errExecute := execute(t.Context(), auth, request, options)
		return errExecute
	}
	result, errExecute := executeStream(t.Context(), auth, request, options)
	if errExecute != nil {
		return errExecute
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			return chunk.Err
		}
	}
	return nil
}

func assertCodexRound4BudgetRejection(t *testing.T, err error) {
	t.Helper()
	var status interface{ StatusCode() int }
	if err == nil || !errors.As(err, &status) || status.StatusCode() != 400 {
		t.Fatalf("expected local invalid-budget 400, got %v", err)
	}
}

func TestCodexRound4BudgetFinalValidationAndRepair(t *testing.T) {
	formats := []struct {
		name   string
		format sdktranslator.Format
		body   string
	}{
		{"chat", sdktranslator.FormatOpenAI, `{"messages":[{"role":"user","content":"hello"}],"max_tokens":%s}`},
		{"responses-alias", sdktranslator.FormatOpenAIResponse, `{"input":"hello","max_completion_tokens":%s}`},
		{"claude", sdktranslator.FormatClaude, `{"messages":[{"role":"user","content":"hello"}],"max_tokens":%s}`},
		{"gemini", sdktranslator.FormatGemini, `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":%s}}`},
	}
	for _, source := range formats {
		for _, transport := range []string{"http", "websocket"} {
			for _, stream := range []bool{false, true} {
				for _, repair := range []string{"none", "override", "filter"} {
					t.Run(fmt.Sprintf("%s/%s/stream=%t/%s", source.name, transport, stream, repair), func(t *testing.T) {
						server, captured, _ := newCodexHostedImageTestServer(t, transport)
						cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
						models := []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}
						if repair == "override" {
							cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"max_output_tokens": 8, "budget_audit.-1": "once"}}}
						} else if repair == "filter" {
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"max_output_tokens"}}}
						}
						request := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(fmt.Sprintf(source.body, "9223372036854775808"))}
						errExecute := executeCodexRound4BudgetRequest(t, transport, stream, cfg, server.URL, request, source.format)
						if repair == "none" {
							assertCodexRound4BudgetRejection(t, errExecute)
							if len(captured) != 0 {
								t.Fatal("rejected budget reached upstream")
							}
							return
						}
						if errExecute != nil {
							t.Fatal(errExecute)
						}
						body := (<-captured).body
						if repair == "filter" {
							if ojson.GetBytes(body, "max_output_tokens").Exists() {
								t.Fatalf("filtered budget restored: %s", body)
							}
							return
						}
						if ojson.GetBytes(body, "max_output_tokens").Raw != "8" || ojson.GetBytes(body, "budget_audit.#").Int() != 1 {
							t.Fatalf("final override lost or executed more than once: %s", body)
						}
					})
				}
			}
		}
	}
}

func TestCodexRound4BudgetExactIntegralBoundaries(t *testing.T) {
	for _, number := range []string{"16.0", "1.6e1", "9007199254740993", "9223372036854775807", "9.223372036854775807e18", "1.0000", "1e0"} {
		for _, transport := range []string{"http", "websocket"} {
			t.Run(number+"/"+transport, func(t *testing.T) {
				server, captured, _ := newCodexHostedImageTestServer(t, transport)
				cfg := &config.Config{SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
				request := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(`{"messages":[{"role":"user","content":"hello"}],"max_tokens":` + number + `}`)}
				if errExecute := executeCodexRound4BudgetRequest(t, transport, true, cfg, server.URL, request, sdktranslator.FormatOpenAI); errExecute != nil {
					t.Fatal(errExecute)
				}
				want := number
				if number == "1.0000" || number == "1e0" {
					want = "16"
				}
				if body := (<-captured).body; ojson.GetBytes(body, "max_output_tokens").Raw != want {
					t.Fatalf("exact integral budget changed: want %s, body=%s", want, body)
				}
			})
		}
	}
}

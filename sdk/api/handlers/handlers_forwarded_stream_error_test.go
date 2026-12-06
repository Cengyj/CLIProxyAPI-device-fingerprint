package handlers

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestForwardedImageStreamErrorDelivery(t *testing.T) {
	const partial = "data: {\"type\":\"image_edit.partial_image\",\"b64_json\":\"AA==\"}\n\n"
	const rawError = "event: error\ndata: {\"code\":\"invalid_request_error\",\"message\":\"original failure\"}\n\n"
	const replacementError = "data: {\"type\":\"error\",\"error\":{\"message\":\"plugin failure\"}}\n\n"
	const replacementProgress = "data: {\"type\":\"image_edit.partial_image\",\"b64_json\":\"AQ==\"}\n\n"
	for _, tc := range []struct {
		name, action                    string
		partial, fragment, wantFallback bool
	}{
		{"unchanged", "unchanged", false, false, false},
		{"fragmented unchanged", "unchanged", true, true, false},
		{"partial changed error intact", "partial", true, false, false},
		{"bootstrap error dropped", "drop", false, false, true},
		{"error dropped after partial", "drop", true, false, true},
		{"error replaced by progress", "progress", true, false, true},
		{"error replaced by error", "error", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executor := &bootstrapStreamExecutor{stream: func(_ context.Context, _ int) (*coreexecutor.StreamResult, error) {
				chunks := make(chan coreexecutor.StreamChunk, 4)
				if tc.partial {
					chunks <- coreexecutor.StreamChunk{Payload: []byte(partial)}
				}
				if tc.fragment {
					chunks <- coreexecutor.StreamChunk{Payload: []byte(rawError[:30])}
					chunks <- coreexecutor.StreamChunk{Payload: []byte(rawError[30:])}
				} else {
					chunks <- coreexecutor.StreamChunk{Payload: []byte(rawError)}
				}
				chunks <- coreexecutor.StreamChunk{Err: helps.NewCodexForwardedStreamError(&coreauth.Error{HTTPStatus: http.StatusBadRequest, Message: "original failure"})}
				close(chunks)
				return &coreexecutor.StreamResult{Chunks: chunks}, nil
			}}
			handler, _ := registerBootstrapExecutor(t, executor)
			completions := make(chan pluginapi.RequestCompletion, 1)
			handler.SetPluginHost(&handlerInterceptorTestHost{
				interceptStreamChunk: func(_ context.Context, req pluginapi.StreamChunkInterceptRequest) pluginapi.StreamChunkInterceptResponse {
					response := pluginapi.StreamChunkInterceptResponse{Body: cloneBytes(req.Body)}
					if string(req.Body) == partial && tc.action == "partial" {
						response.Body = []byte(replacementProgress)
					}
					if string(req.Body) == rawError {
						switch tc.action {
						case "drop":
							response.DropChunk = true
						case "progress":
							response.Body = []byte(replacementProgress)
						case "error":
							response.Body = []byte(replacementError)
						}
					}
					return response
				},
				completeRequest: func(_ context.Context, completion pluginapi.RequestCompletion) { completions <- completion },
			})
			data, _, errs := handler.ExecuteStreamWithAuthManager(context.Background(), "openai-image", "bootstrap-model", []byte("{\"stream\":true}"), "")
			var output strings.Builder
			for chunk := range data {
				output.Write(chunk)
			}
			errorCount := 0
			for errMessage := range errs {
				if errMessage != nil {
					errorCount++
					if errMessage.StatusCode != http.StatusBadRequest || !strings.Contains(errMessage.Error.Error(), "original failure") {
						t.Fatalf("fallback lost upstream cause: %+v", errMessage)
					}
				}
			}
			wantErrors := 0
			if tc.wantFallback {
				wantErrors = 1
			}
			if errorCount != wantErrors || executor.Calls() != 1 {
				t.Fatalf("fallback/replay mismatch: errors=%d want=%d sends=%d output=%q", errorCount, wantErrors, executor.Calls(), output.String())
			}
			switch tc.action {
			case "unchanged", "partial":
				if strings.Count(output.String(), rawError) != 1 {
					t.Fatalf("original error not delivered exactly once: %q", output.String())
				}
			case "error":
				if strings.Count(output.String(), replacementError) != 1 || strings.Contains(output.String(), rawError) {
					t.Fatalf("plugin terminal changed: %q", output.String())
				}
			case "drop", "progress":
				if strings.Contains(output.String(), rawError) {
					t.Fatalf("removed upstream bytes were restored: %q", output.String())
				}
			}
			select {
			case completion := <-completions:
				if completion.Outcome != pluginapi.RequestCompletionFailed || completion.StatusCode != http.StatusBadRequest || !strings.Contains(completion.Error, "original failure") {
					t.Fatalf("lifecycle lost upstream failure: %+v", completion)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("missing failure lifecycle completion")
			}
		})
	}
}

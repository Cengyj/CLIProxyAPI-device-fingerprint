package handlers

import (
	"context"
	"errors"
	"net/http"
	"testing"

	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestWebsocketPrewarmPluginBoundary(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "no_pending"
		if pending {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			streamCalls := 0
			wantPayload := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-plugin\",\"status\":\"completed\",\"output\":[]}}\n\n"
			host := &handlerDirectExecutorRouteHost{}
			host.hasRouters = true
			host.route = func(_ context.Context, _ pluginapi.ModelRouteRequest) (pluginapi.ModelRouteResponse, bool) {
				return pluginapi.ModelRouteResponse{Handled: true, TargetKind: pluginapi.ModelRouteTargetExecutor, Target: "prewarm-test-plugin"}, true
			}
			host.stream = func(_ context.Context, _ string, _ coreexecutor.Request, _ coreexecutor.Options) (*coreexecutor.StreamResult, error) {
				streamCalls++
				chunks := make(chan coreexecutor.StreamChunk, 1)
				chunks <- coreexecutor.StreamChunk{Payload: []byte(wantPayload)}
				close(chunks)
				return &coreexecutor.StreamResult{Chunks: chunks}, nil
			}
			handler := NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, nil)
			handler.SetModelRouterHost(host)
			wantErr := &coreexecutor.UpstreamWebsocketTurnError{FullContextRequired: true, NotSent: true}
			checks := 0
			ctx := context.Background()
			if pending {
				ctx = coreexecutor.WithWebsocketPrewarmContinuation(ctx, func(binding string) error {
					checks++
					if binding != "" {
						t.Errorf("plugin binding = %q, want empty", binding)
					}
					return wantErr
				})
			}
			dataChan, headers, errChan := handler.ExecuteStreamWithAuthManager(ctx, "openai-response", "prewarm-plugin-model", []byte(`{"model":"prewarm-plugin-model","input":[]}`), "")
			if pending {
				if dataChan != nil || headers != nil {
					t.Fatalf("local rejection returned data or headers: %v, %v", dataChan, headers)
				}
				errMsg, ok := <-errChan
				if !ok || errMsg == nil || !errors.Is(errMsg.Error, wantErr) || errMsg.StatusCode != http.StatusConflict {
					t.Fatalf("error = %#v, channel open = %t, want local replay-required conflict", errMsg, ok)
				}
				if _, ok := <-errChan; ok {
					t.Fatal("error channel was not closed after the local rejection")
				}
				if checks != 1 || streamCalls != 0 || host.lastPluginID != "" {
					t.Fatalf("checks/streams/plugin = %d/%d/%q, want 1/0/empty", checks, streamCalls, host.lastPluginID)
				}
				return
			}
			if dataChan == nil {
				errMsg := <-errChan
				t.Fatalf("normal plugin stream returned no data channel: %#v", errMsg)
			}
			var received []byte
			for chunk := range dataChan {
				received = append(received, chunk...)
			}
			for errMsg := range errChan {
				if errMsg != nil {
					t.Fatalf("normal plugin stream error = %#v", errMsg)
				}
			}
			if checks != 0 || streamCalls != 1 || host.lastPluginID != "prewarm-test-plugin" || string(received) != wantPayload {
				t.Fatalf("checks/streams/plugin/payload = %d/%d/%q/%q, want unchanged plugin execution", checks, streamCalls, host.lastPluginID, received)
			}
		})
	}
}

func TestCodexReferenceLegacyValidationPluginBoundary(t *testing.T) {
	handler := NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, nil)
	want := &coreexecutor.WebsocketRequestValidationError{Status: 400, Message: "websocket request requires array field: input"}
	ctx := coreexecutor.WithWebsocketLegacyValidation(t.Context(), want)
	data, headers, errs := handler.streamWithPluginExecutor(ctx, "openai-response", "openai-response", "model", "model", []byte(`{"input":"text"}`), "", "must-not-run", modelExecutionOptions{})
	if data != nil || headers != nil {
		t.Fatal("legacy rejection started a plugin stream")
	}
	msg, ok := <-errs
	if !ok || msg == nil || !errors.Is(msg.Error, want) || msg.StatusCode != 400 {
		t.Fatalf("plugin bypassed deferred validation: %#v", msg)
	}
	if _, ok := <-errs; ok {
		t.Fatal("local validation channel did not close")
	}
}

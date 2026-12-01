package executor

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// The public handler consumes StreamChunk.Err through the Manager. A second
// disconnect signal can cancel that request before the buffered chunk is read,
// losing a credential-health result. Stream close is the synchronization barrier;
// this test does not rely on timing a race against the disconnect subscriber.
func TestCodexWebsocketHealthErrorUsesPublicStreamOnly(t *testing.T) {
	for _, buffering := range []bool{false, true} {
		for _, kind := range []string{"error", "response.failed"} {
			for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
				t.Run(fmt.Sprintf("buffering=%t/%s/%d", buffering, kind, status), func(t *testing.T) {
					errorBody := fmt.Sprintf(`{"type":"upstream_error","message":"upstream rejected","status_code":%d}`, status)
					frame := fmt.Sprintf(`{"type":"error","status":%d,"error":%s}`, status, errorBody)
					if kind == "response.failed" {
						frame = fmt.Sprintf(`{"type":"response.failed","response":{"id":"resp_1","error":%s}}`, errorBody)
					}
					server := codexWebsocketServerHoldingConnection(t, codexCreatedEvent, codexOutputDeltaEvent, frame)
					defer server.Close()
					exec := NewCodexWebsocketsExecutor(codexBufferingConfig(buffering))
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					disconnect := exec.UpstreamDisconnectChan(t.Name())
					ctx := cliproxyexecutor.WithDownstreamWebsocket(context.Background())
					req, opts := codexWebsocketRequest()
					opts.Metadata = map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: t.Name()}
					result, err := exec.ExecuteStream(ctx, codexTestAuth(server.URL), req, opts)
					if err != nil {
						t.Fatal(err)
					}
					var streamErr error
					payloads := 0
					for chunk := range result.Chunks {
						if len(chunk.Payload) != 0 {
							payloads++
						}
						if chunk.Err != nil {
							if streamErr != nil {
								t.Fatal("duplicated terminal error")
							}
							streamErr = chunk.Err
						}
					}
					if payloads != 2 || streamErr == nil || statusCodeFromTestError(t, streamErr) != status {
						t.Fatalf("payloads=%d terminal=%v, want two payloads and status %d", payloads, streamErr, status)
					}
					select {
					case err := <-disconnect:
						t.Fatalf("stream error raced a redundant disconnect signal: %v", err)
					default:
					}
				})
			}
		}
	}
}

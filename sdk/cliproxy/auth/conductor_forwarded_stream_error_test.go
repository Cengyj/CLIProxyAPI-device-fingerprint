package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type forwardedAliasTailError struct{ cause error }

func (e forwardedAliasTailError) Error() string              { return e.cause.Error() }
func (forwardedAliasTailError) IsRequestStop() bool          { return true }
func (forwardedAliasTailError) StreamErrorPayloadSent() bool { return true }
func (e forwardedAliasTailError) Unwrap() error              { return e.cause }

func TestForwardedImageErrorFlushesForceMappedTail(t *testing.T) {
	const partial = "data: {\"type\":\"image_edit.partial_image\",\"b64_json\":\"AA==\"}\n\n"
	const terminal = "data: {\"type\":\"error\",\"model\":\"gpt-image-2\",\"error\":{\"message\":\"fixture rejected\"}}"
	for _, buffered := range []bool{false, true} {
		for _, partialFirst := range []bool{false, true} {
			for _, marked := range []bool{false, true} {
				t.Run(fmt.Sprintf("buffered=%t/partial=%t/marked=%t", buffered, partialFirst, marked), func(t *testing.T) {
					hook := newIssue7738ResultHook()
					manager := NewManager(nil, nil, hook)
					auth := &Auth{ID: "forwarded-image-tail", Provider: "codex", Status: StatusActive}
					wire := terminal
					if partialFirst {
						wire = partial + wire
					}
					var failure error = &Error{HTTPStatus: http.StatusBadRequest, Message: "fixture rejected"}
					if marked {
						failure = forwardedAliasTailError{failure}
					}
					sequence := []core.StreamChunk{{Payload: []byte(wire)}, {Err: failure}}
					remaining := make(chan core.StreamChunk, len(sequence))
					var initial []core.StreamChunk
					if buffered {
						initial = sequence
					} else {
						for _, chunk := range sequence {
							remaining <- chunk
						}
					}
					close(remaining)
					result := manager.wrapStreamResult(context.Background(), auth, "codex", "gpt-image-2", "audit-image", nil, initial, remaining,
						OAuthModelAliasResult{ForceMapping: true, OriginalAlias: "audit-image"}, true, core.Options{}, 1)
					var output strings.Builder
					errorsSeen := 0
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							errorsSeen++
							if !errors.Is(chunk.Err, failure) {
								t.Fatalf("upstream cause replaced: %v", chunk.Err)
							}
							if got := strings.Count(output.String(), "fixture rejected"); got != boolInt(marked || !partialFirst) {
								t.Fatalf("terminal delivery order/count=%d marked=%t output=%q", got, marked, output.String())
							}
						} else if errorsSeen != 0 {
							t.Fatal("payload arrived after terminating error")
						}
						output.Write(chunk.Payload)
					}
					if errorsSeen != 1 {
						t.Fatalf("error count=%d", errorsSeen)
					}
					if marked && (!strings.Contains(output.String(), "\"model\":\"audit-image\"") || strings.Contains(output.String(), "gpt-image-2")) {
						t.Fatalf("flushed error lost alias rewrite: %q", output.String())
					}
					if strings.Count(output.String(), partial) != boolInt(partialFirst) {
						t.Fatalf("partial output changed: %q", output.String())
					}
					select {
					case <-hook.done:
					case <-time.After(2 * time.Second):
						t.Fatal("missing failed attempt result")
					}
					results := hook.snapshot()
					if len(results) != 1 || results[0].Success || results[0].Error == nil || results[0].Error.HTTPStatus != http.StatusBadRequest {
						t.Fatalf("wrong attempt disposition: %+v", results)
					}
				})
			}
		}
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

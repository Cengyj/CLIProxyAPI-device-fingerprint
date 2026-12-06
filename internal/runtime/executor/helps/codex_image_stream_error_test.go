package helps

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexImageStreamFailureEvent(t *testing.T) {
	for _, tc := range []struct {
		name, event, payload, wantType string
	}{
		{"typed error", "", `{"type":"error","error":{"message":"rejected"}}`, "error"},
		{"failed response", "", `{"type":"response.failed","response":{"error":{"message":"rejected"}}}`, "response.failed"},
		{"error object", "", `{"error":{"message":"rejected"}}`, "error"},
		{"named error", "error", `{"message":"rejected","code":"invalid_request_error"}`, "error"},
		{"completion", "image_edit.completed", `{"type":"image_edit.completed","b64_json":"AA=="}`, ""},
		{"null error", "", `{"error":null}`, ""},
		{"ordinary message", "message", `{"message":"progress"}`, ""},
		{"malformed", "error", `{"error":`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(tc.payload)
			original := bytes.Clone(payload)
			got := CodexImageStreamFailureEvent(tc.event, payload)
			if !bytes.Equal(payload, original) {
				t.Fatal("failure accounting changed upstream data")
			}
			if tc.wantType == "" {
				if got != nil {
					t.Fatalf("non-failure classified as failure: %s", got)
				}
				return
			}
			if actual := ojson.GetBytes(got, "type").String(); actual != tc.wantType {
				t.Fatalf("accounting type=%q want=%q", actual, tc.wantType)
			}
		})
	}
}

func TestCodexForwardedStreamErrorPreservesCause(t *testing.T) {
	if got := NewCodexForwardedStreamError(nil); got != nil {
		t.Fatal("nil error was wrapped")
	}
	cause := errors.New("upstream rejected")
	wrapped := fmt.Errorf("outer: %w", NewCodexForwardedStreamError(cause))
	var forwarded core.ForwardedStreamError
	var stop interface{ IsRequestStop() bool }
	var local interface{ IsRequestScoped() bool }
	if !errors.Is(wrapped, cause) || !errors.As(wrapped, &forwarded) || !forwarded.StreamErrorPayloadSent() || !errors.As(wrapped, &stop) || !stop.IsRequestStop() {
		t.Fatalf("lost cause or forwarded-stop contract: %v", wrapped)
	}
	if errors.As(wrapped, &local) {
		t.Fatal("upstream failure acquired a local-input exemption")
	}
}

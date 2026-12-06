package openai

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

const directImageErrorEvent = "data: {\"type\":\"error\",\"error\":{\"code\":\"server_error\",\"message\":\"fixture image rejected\"}}\n\n"
const directImagePartialEvent = "data: {\"type\":\"image_edit.partial_image\",\"b64_json\":\"AQ==\",\"partial_image_index\":0}\n\n"
const directImageCompletedEvent = "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}\n\n"

func receiveDirectImageUsage(t *testing.T, capture *issue6332Capture) usage.Record {
	t.Helper()
	select {
	case record := <-capture.records:
		return record
	case <-time.After(5 * time.Second):
		t.Fatal("missing direct image usage record")
		return usage.Record{}
	}
}

// Exercise the public handler and actual selected executor with upstream bytes.
// An error already forwarded to the client must not become successful usage or
// trigger another generation attempt, even when the manager can select a peer.
func TestCodexDeviceStoredImageStreamErrorOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, format       string
		mode               config.CodexConvergenceMode
		partial, split     bool
		credentialOverride string
	}{
		{name: "device_json_error", format: "json", mode: config.CodexConvergenceDevice},
		{name: "device_multipart_partial_split_error", format: "multipart", mode: config.CodexConvergenceDevice, partial: true, split: true},
		{name: "credential_device_with_global_off", format: "json", mode: config.CodexConvergenceOff, credentialOverride: "device"},
		{name: "off_json_error_keeps_legacy", format: "json", mode: config.CodexConvergenceOff},
		{name: "credential_off_with_global_device", format: "json", mode: config.CodexConvergenceDevice, partial: true, credentialOverride: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := indexedImageConfig(tc.mode)
			cfg.Payload.Default = nil
			if tc.partial && tc.mode == config.CodexConvergenceDevice && tc.credentialOverride == "" {
				cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{
					"codex": {{Status: http.StatusBadGateway, Match: []string{"fixture image rejected"}, Action: "continue-and-cooldown"}},
				}
			}
			auths := []*coreauth.Auth{
				{Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}},
				{Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}},
			}
			if tc.credentialOverride != "" {
				auths[0].Metadata = map[string]any{"codex_convergence_mode": tc.credentialOverride}
			}
			h := newIndexedImageHarness(t, cfg, auths, func(w http.ResponseWriter, r *http.Request, sequence int) {
				if r.URL.Path != "/images/edits" {
					t.Errorf("request did not use stored-reference direct Images: %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if sequence > 1 {
					_, _ = io.WriteString(w, directImageCompletedEvent)
					return
				}
				if tc.partial {
					_, _ = io.WriteString(w, directImagePartialEvent)
					w.(http.Flusher).Flush()
				}
				if tc.split {
					for _, part := range []string{directImageErrorEvent[:19], directImageErrorEvent[19:57], directImageErrorEvent[57:]} {
						_, _ = io.WriteString(w, part)
						w.(http.Flusher).Flush()
					}
					return
				}
				_, _ = io.WriteString(w, directImageErrorEvent)
			})
			h.manager.SetRetryConfig(2, 0, 2)
			records := make(chan usage.Record, 8)
			capture := &issue6332Capture{records: records, authID: auths[0].ID}
			for index, auth := range auths {
				name := fmt.Sprintf("%s/usage-%d", t.Name(), index)
				usage.RegisterNamedPlugin(name, &issue6332Capture{records: records, authID: auth.ID})
				t.Cleanup(func() { usage.RegisterNamedPlugin(name, responsesUsageNop{}) })
			}
			wire, contentType := promptBoundaryWire(t, tc.format, "gpt-image-2", true, true, []string{"edit source image"})
			original := bytes.Clone(wire)
			response := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			wantBody := directImageErrorEvent
			if tc.partial {
				wantBody = directImagePartialEvent + wantBody
			}
			if response.Code != http.StatusOK || response.Body.String() != wantBody {
				t.Errorf("upstream SSE must be forwarded once without synthetic duplicate error: status=%d body=%q want=%q", response.Code, response.Body.String(), wantBody)
			}
			if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") {
				t.Errorf("wrong client content type: %s", response.Header().Get("Content-Type"))
			}
			if len(h.sent()) != 1 || len(h.selector.selected()) != 1 {
				t.Fatalf("upstream error replayed or reselected: sends=%d picks=%v", len(h.sent()), h.selector.selected())
			}
			failed := receiveDirectImageUsage(t, capture)
			wantFailed := tc.mode == config.CodexConvergenceDevice
			if tc.credentialOverride != "" {
				wantFailed = tc.credentialOverride == "device"
			}
			if failed.Failed != wantFailed {
				t.Errorf("actual selected mode usage failed=%t want=%t; failure=%+v", failed.Failed, wantFailed, failed.Fail)
			}
			if wantFailed && failed.Fail.Body == "" {
				t.Error("real upstream error lost its failure details")
			}
			selected, found := h.manager.GetByID(auths[0].ID)
			if !found {
				t.Fatal("selected credential disappeared")
			}
			state := selected.ModelStates["gpt-image-2"]
			if wantFailed {
				if failed.Fail.StatusCode != http.StatusBadGateway || state == nil || state.LastError == nil || !strings.Contains(state.LastError.Message, "fixture image rejected") {
					t.Errorf("upstream error must reach failure usage and model state: usage=%+v state=%+v", failed.Fail, state)
				}
				if len(cfg.OAuthRequestScopedErrors) > 0 && (state == nil || !state.Unavailable || state.NextRetryAfter.IsZero()) {
					t.Errorf("true upstream failure skipped configured cooldown: %+v", state)
				}
			} else if state != nil && state.LastError != nil {
				t.Errorf("off SSE passthrough state changed: %+v", state)
			}
			if !bytes.Equal(wire, original) {
				t.Error("request preparation modified shared original input")
			}
			if wantFailed {
				assertPromptBoundarySend(t, h.sent()[0], true, "edit source image")
			}
			t.Logf("first request: sends=%d selections=%d failed=%t partial=%t body=%q", len(h.sent()), len(h.selector.selected()), failed.Failed, tc.partial, response.Body.String())

			// The next request is independent. Its complete image and usage must
			// arrive without replaying the failed or partially delivered request.
			recovered := performImagesEndpointRequest(t, imagesEditsPath, contentType, bytes.NewReader(wire), h.handler.ImagesEdits)
			if recovered.Code != http.StatusOK || recovered.Body.String() != directImageCompletedEvent {
				t.Fatalf("next request did not recover: status=%d body=%q", recovered.Code, recovered.Body.String())
			}
			if len(h.sent()) != 2 || len(h.selector.selected()) != 2 {
				t.Fatalf("unexpected recovery attempts: sends=%d picks=%v", len(h.sent()), h.selector.selected())
			}
			complete := receiveDirectImageUsage(t, capture)
			if complete.Failed || complete.Detail.InputTokens != 2 || complete.Detail.OutputTokens != 1 || complete.Detail.TotalTokens != 3 {
				t.Errorf("successful recovery usage is incorrect: %+v", complete)
			}
			if wantFailed {
				assertPromptBoundarySend(t, h.sent()[1], true, "edit source image")
			}
			t.Logf("recovery: sends=%d selections=%d failed=%t tokens=%s", len(h.sent()), len(h.selector.selected()), complete.Failed, fmt.Sprint(complete.Detail.TotalTokens))
		})
	}
}

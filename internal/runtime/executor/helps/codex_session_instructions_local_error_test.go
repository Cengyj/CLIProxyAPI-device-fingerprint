package helps

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexSessionInstructionErrorOrigins(t *testing.T) {
	previousCurrent := codexSessionInstructions.current
	t.Cleanup(func() { codexSessionInstructions.current = previousCurrent })
	for _, path := range []translatorcommon.CodexRequestPath{translatorcommon.CodexOriginalRequest, translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceWebsocketExecute, translatorcommon.CodexReferenceWebsocketStream} {
		for _, tc := range []struct {
			name, payload string
			status        int
			storage       bool
			local         bool
		}{
			{"invalid_marker", `{"input":[],"client_metadata":{"cpa_session_instructions":false}}`, 400, false, true},
			{"ambiguous_marker", `{"input":[],"client_metadata":{"cpa_session_instructions":"start","cpa_session_instructions":"reuse"}}`, 400, false, true},
			{"invalid_instruction_type", `{"input":[],"instructions":123,"client_metadata":{"cpa_session_instructions":"start"}}`, 400, false, true},
			{"invalid_input_type", `{"input":123,"client_metadata":{"cpa_session_instructions":"start"}}`, 400, false, true},
			{"empty_start", `{"input":[],"client_metadata":{"cpa_session_instructions":"start"}}`, 400, false, true},
			{"missing_baseline", `{"input":[],"client_metadata":{"cpa_session_instructions":"reuse"}}`, 409, false, true},
			{"storage_failure", `{"input":[],"instructions":"baseline","client_metadata":{"cpa_session_instructions":"start"}}`, 503, true, false},
		} {
			t.Run(fmt.Sprintf("path=%d/%s", path, tc.name), func(t *testing.T) {
				codexSessionInstructions.current = func() (kvstore.KVClient, bool, error) {
					if tc.storage {
						return nil, true, errors.New("synthetic storage failure")
					}
					return nil, false, nil
				}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {t.Name()}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "synthetic-caller"}}
				ctx := translatorcommon.WithCodexRequestPath(t.Context(), path)
				_, err := PrepareCodexSessionInstructions(ctx, ojson.NewDocString(tc.payload), core.Request{Payload: []byte(tc.payload)}, opts, nil, nil, false)
				wrapped := fmt.Errorf("prepare: %w", err)
				if err == nil || CodexSessionInstructionErrorStatus(wrapped) != tc.status {
					t.Fatalf("error=%v, expected status %d", err, tc.status)
				}
				wantLocal := tc.local && path != translatorcommon.CodexOriginalRequest
				if codexrequest.IsLocalValidationError(wrapped) != wantLocal || coreauth.IsRequestStopError(wrapped) != wantLocal {
					t.Fatalf("wrong local/stop classification: %v", wrapped)
				}
				rules := []config.RequestScopedErrorRule{{Status: tc.status, Match: []string{err.Error()}, Action: "continue-and-cooldown"}}
				_, matched := coreauth.MatchRequestScopedErrorRules(rules, wrapped)
				if matched == wantLocal {
					t.Fatalf("upstream policy match=%t, local=%t", matched, wantLocal)
				}
				if tc.storage && !errors.Is(wrapped, errCodexSessionInstructionStore) {
					t.Fatal("storage failure lost its cause")
				}
				if tc.name == "missing_baseline" && !errors.Is(wrapped, errCodexSessionInstructionMissing) {
					t.Fatal("missing baseline lost its cause")
				}
			})
		}
	}
	// A document mutation failure shares the historical text/type, but is not
	// deliberately classified as bad client input merely because it is a 400.
	if codexrequest.IsLocalValidationError(codexSessionInstructionPayload()) {
		t.Fatal("internal preparation failure was classified as client input")
	}
}

func TestCodexSessionInstructionFinalMarkerOrigin(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			raw := []byte(`{"client_metadata":{"cpa_session_instructions":"operator-final"}}`)
			var identity *CodexIdentitySnapshot
			if mode == config.CodexConvergenceDevice {
				identity = &CodexIdentitySnapshot{mode: mode}
			}
			err := ValidateCodexSessionInstructionMarkerWithIdentity(raw, sdktranslator.FormatOpenAIResponse, identity)
			if err == nil || codexrequest.IsLocalValidationError(err) != (mode == config.CodexConvergenceDevice) || CodexSessionInstructionErrorStatus(err) != 400 {
				t.Fatalf("final marker classification: %v", err)
			}
			if string(raw) != `{"client_metadata":{"cpa_session_instructions":"operator-final"}}` {
				t.Fatal("final validation rewrote the operator payload")
			}
			if err := ValidateCodexSessionInstructionMarkerWithIdentity([]byte(`{"input":[]}`), sdktranslator.FormatOpenAIResponse, identity); err != nil {
				t.Fatalf("deleted marker was restored or rejected: %v", err)
			}
		})
	}
}

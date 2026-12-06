package helps_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type identityUpstreamValidationTextError struct{ message string }

func (e identityUpstreamValidationTextError) Error() string { return e.message }
func (identityUpstreamValidationTextError) StatusCode() int { return http.StatusBadRequest }

func TestCodexIdentityLocalValidationSkipsUpstreamErrorRules(t *testing.T) {
	for _, ws := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("ws=%t/stream=%t", ws, stream), func(t *testing.T) {
				server, sends, handshakes := identityValidationReceiver(t, ws)
				cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
				auth := &coreauth.Auth{ID: "local-validation.json", Provider: "codex", Attributes: map[string]string{"base_url": server.URL}, Metadata: map[string]any{"access_token": "synthetic", "account_id": "account", "chatgpt_user_id": "user"}}
				finalized := 0
				err := identityValidationExecute(t, cfg, auth, ws, stream, `{"model":"gpt-5.5","input":"hello","unknown":1,"unknown":2}`, http.Header{}, &finalized)
				if err == nil || sends.Load() != 0 || handshakes.Load() != 0 || finalized != 0 {
					t.Fatalf("expected original-input validation before sending: err=%v sends=%d handshakes=%d finalized=%d", err, sends.Load(), handshakes.Load(), finalized)
				}
				wrapped := fmt.Errorf("outer: %w", fmt.Errorf("execute: %w", err))
				var local interface{ IsLocalRequestValidation() bool }
				if !errors.As(wrapped, &local) || !local.IsLocalRequestValidation() || !coreauth.IsRequestStopError(wrapped) {
					t.Fatalf("local validation must retain origin and stop through wrapping: %v", wrapped)
				}
				for _, action := range []string{coreauth.RequestScopedActionStop, coreauth.RequestScopedActionStopAndCooldown, coreauth.RequestScopedActionContinue, coreauth.RequestScopedActionContinueAndCooldown} {
					rules := []config.RequestScopedErrorRule{{Status: 400, Match: []string{"duplicate JSON key"}, Action: action}}
					if got, matched := coreauth.MatchRequestScopedErrorRules(rules, wrapped); matched || got != "" {
						t.Errorf("local validation matched upstream %s rule: action=%q matched=%t", action, got, matched)
					}
					upstream := fmt.Errorf("upstream: %w", identityUpstreamValidationTextError{message: err.Error()})
					if got, matched := coreauth.MatchRequestScopedErrorRules(rules, upstream); !matched || got != action {
						t.Errorf("same-text upstream error lost %s rule: action=%q matched=%t", action, got, matched)
					}
				}
			})
		}
	}
}

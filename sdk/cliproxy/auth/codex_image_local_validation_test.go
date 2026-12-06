package auth

import (
	"fmt"
	"net/http"
	"testing"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexImageLocalValidationIgnoresUpstreamErrorRules(t *testing.T) {
	const message = "Invalid request: prompt is required"
	for _, action := range []string{"continue", "continue-and-cooldown", "stop", "stop-and-cooldown"} {
		for _, source := range []string{"credential", "provider"} {
			t.Run(source+"/"+action, func(t *testing.T) {
				rules := []config.RequestScopedErrorRule{{Status: http.StatusBadRequest, Match: []string{"prompt is required"}, Action: action}}
				auth := &Auth{Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}}
				cfg := &config.Config{}
				if source == "credential" {
					auth.Metadata = map[string]any{"request_scoped_errors": rules}
				} else {
					cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{"codex": rules}
				}
				local := codexrequest.NewImageValidationError(message)
				for _, errLocal := range []error{local, fmt.Errorf("preparing image: %w", local), wrapRequestStopError(local), markUpstreamExecutionAttempt(local)} {
					if got, matched := MatchRequestScopedErrorAction(auth, errLocal, cfg); matched || got != "" {
						t.Fatalf("local validation matched upstream policy: %T -> %q/%t", errLocal, got, matched)
					}
					if got, matched := MatchRequestScopedErrorRules(rules, errLocal); matched || got != "" {
						t.Fatalf("local validation matched pre-parsed upstream rules: %T -> %q/%t", errLocal, got, matched)
					}
				}
				ordinary := customStatusError{code: http.StatusBadRequest, msg: message}
				for _, errUpstream := range []error{ordinary, fmt.Errorf("upstream rejected image: %w", ordinary), wrapRequestStopError(ordinary), NewRequestScopedError(message, http.StatusBadRequest)} {
					if got, matched := MatchRequestScopedErrorAction(auth, errUpstream, cfg); !matched || got != action {
						t.Fatalf("ordinary upstream policy changed: %T -> %q/%t, want %q/true", errUpstream, got, matched, action)
					}
					if got, matched := MatchRequestScopedErrorRules(rules, errUpstream); !matched || got != action {
						t.Fatalf("ordinary pre-parsed upstream rules changed: %T -> %q/%t, want %q/true", errUpstream, got, matched, action)
					}
				}
			})
		}
	}
}

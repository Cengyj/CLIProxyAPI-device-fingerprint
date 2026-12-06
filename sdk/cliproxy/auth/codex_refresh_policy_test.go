package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

type codexReasonExecutor struct {
	schedulerProviderTestExecutor
	reasons []string
}

func (e *codexReasonExecutor) Refresh(ctx context.Context, auth *Auth) (*Auth, error) {
	e.reasons = append(e.reasons, codex.RefreshReasonFromContext(ctx))
	updated := auth.Clone()
	updated.Metadata["access_token"] = makeIssue6742JWT(time.Date(2099, 2, 1, 0, 0, 0, 0, time.UTC))
	updated.Metadata["refresh_token"] = "synthetic-next"
	updated.Metadata["expired"] = "2099-02-01T00:00:00Z"
	updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(auth.Metadata, updated.Metadata, true, false, true)
	return updated, nil
}

func TestCodexConvergenceRefreshManagerCause(t *testing.T) {
	for _, name := range []string{"unauthorized", "forced", "background-expiry", "scheduled"} {
		t.Run(name, func(t *testing.T) {
			executor := &codexReasonExecutor{schedulerProviderTestExecutor: schedulerProviderTestExecutor{provider: "codex"}}
			manager := NewManager(nil, nil, nil)
			manager.RegisterExecutor(executor)
			expiry := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
			ctx := t.Context()
			if name == "background-expiry" {
				expiry = time.Now().Add(time.Hour)
				ctx = withBackgroundRefresh(ctx)
			}
			if name == "forced" {
				ctx = WithForceRefresh(ctx)
			}
			token := makeIssue6742JWT(expiry)
			auth, errRegister := manager.Register(ctx, &Auth{ID: "reason-" + name, Provider: "codex", Status: StatusActive, Metadata: map[string]any{
				"type": "codex", "access_token": token, "refresh_token": "synthetic-" + name, "codex_convergence_mode": "device", "expired": expiry.Format(time.RFC3339),
			}})
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			failedToken := ""
			if name == "unauthorized" {
				failedToken = token
			}
			if _, errRefresh := manager.refreshAuthForRequest(ctx, auth.ID, failedToken); errRefresh != nil {
				t.Fatal(errRefresh)
			}
			want := map[string]string{"unauthorized": "unauthorized_recovery", "forced": "forced", "background-expiry": "proactive_expiry", "scheduled": "scheduled"}[name]
			if len(executor.reasons) != 1 || executor.reasons[0] != want {
				t.Fatalf("actual dispatch reason = %v, want %s", executor.reasons, want)
			}
		})
	}
}

func TestCodexConvergenceRefreshTypedRejectionScope(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "openai"} {
		t.Run(provider, func(t *testing.T) {
			auth := &Auth{Provider: provider}
			plain := errors.New("token refresh failed with status 400: app_session_terminated")
			typed := &codex.RefreshGrantRejection{Code: "app_session_terminated", HTTPStatus: 400, Cause: plain}
			if isTerminalRefreshError(auth, plain) {
				t.Fatal("opt-in classification leaked into a legacy untyped error")
			}
			if isTerminalRefreshError(auth, typed) != (provider == "codex") {
				t.Fatal("typed error scope differs")
			}
			if provider == "codex" {
				sanitized := sanitizeRenewalError(auth, typed)
				if sanitized.Code != typed.Code || sanitized.Retryable || sanitized.HTTPStatus != 400 {
					t.Fatalf("classification lost: %+v", sanitized)
				}
			}
		})
	}
}

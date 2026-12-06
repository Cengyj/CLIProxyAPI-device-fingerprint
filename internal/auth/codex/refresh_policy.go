package codex

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

// These values follow the official Codex refresh-reason vocabulary.
const (
	RefreshReasonProactiveExpiry      = "proactive_expiry"
	RefreshReasonScheduled            = "scheduled"
	RefreshReasonUnauthorizedRecovery = "unauthorized_recovery"
	RefreshReasonForced               = "forced"
)

type refreshReasonKey struct{}

// WithRefreshReason carries the cause selected by the credential manager. It
// does not enable a protocol or affect the independent SIWC partition.
func WithRefreshReason(ctx context.Context, reason string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, refreshReasonKey{}, normalizeRefreshReason(reason))
}

// RefreshReasonFromContext returns an explicit, validated dispatch cause.
func RefreshReasonFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	reason, _ := ctx.Value(refreshReasonKey{}).(string)
	return reason
}

func normalizeRefreshReason(reason string) string {
	switch reason = strings.TrimSpace(reason); reason {
	case RefreshReasonProactiveExpiry, RefreshReasonScheduled, RefreshReasonUnauthorizedRecovery, RefreshReasonForced:
		return reason
	default:
		return ""
	}
}

type refreshRequestPolicy struct {
	userAgent  string
	originator string
	reason     string
}

// WithRefreshRequestPolicy returns a private outer-OAuth service. The caller
// keeps the original service for SIWC, so neither the client nor the protocol
// leaks into that partition. Acquisition and login remain on their old path.
func (o *CodexAuth) WithRefreshRequestPolicy(userAgent, originator, reason string, client *http.Client) *CodexAuth {
	if o == nil {
		return nil
	}
	cloned := *o
	cloned.refreshPolicy = &refreshRequestPolicy{
		userAgent: strings.TrimSpace(userAgent), originator: strings.TrimSpace(originator),
		reason: normalizeRefreshReason(reason),
	}
	if cloned.refreshPolicy.reason == "" {
		cloned.refreshPolicy.reason = RefreshReasonScheduled
	}
	if client != nil {
		cloned.httpClient = client
	}
	return &cloned
}

func (p *refreshRequestPolicy) body(refreshToken string) ([]byte, error) {
	doc := ojson.NewDoc(nil)
	for _, field := range [][2]string{
		{"client_id", ClientID}, {"grant_type", "refresh_token"},
		{"refresh_token", refreshToken}, {"refresh_reason", p.reason},
	} {
		if errSet := doc.Set(field[0], field[1]); errSet != nil {
			return nil, fmt.Errorf("prepare Codex refresh field %s: %w", field[0], errSet)
		}
	}
	return doc.Bytes(), nil
}

// RefreshGrantRejection is a definitive auth-endpoint rejection. Only the
// opt-in outer-OAuth protocol constructs this expanded classification.
type RefreshGrantRejection struct {
	Code       string
	HTTPStatus int
	Cause      error
}

func (e *RefreshGrantRejection) Error() string   { return e.Cause.Error() }
func (e *RefreshGrantRejection) Unwrap() error   { return e.Cause }
func (e *RefreshGrantRejection) StatusCode() int { return e.HTTPStatus }

func convergenceRefreshRejection(status int, err error) error {
	raw := strings.ToLower(err.Error())
	for _, code := range []string{
		"refresh_token_reused", "invalid_refresh_token", "refresh_token_invalidated", "refresh_token_expired",
		"invalid_grant", "token_revoked", "account_deactivated", "app_session_terminated", "invalid_client",
		"unauthorized_client", "access_denied", "invalid_scope",
	} {
		if strings.Contains(raw, code) {
			return &RefreshGrantRejection{Code: code, HTTPStatus: status, Cause: err}
		}
	}
	if strings.Contains(raw, "token has been revoked") || strings.Contains(raw, "token has been expired") || status == http.StatusUnauthorized {
		return &RefreshGrantRejection{Code: "unauthorized", HTTPStatus: status, Cause: err}
	}
	return nil
}

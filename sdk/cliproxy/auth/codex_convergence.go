package auth

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexRefreshSourceKey struct{}

// A 401 retry may keep the credential ID while replacing its owner. Defer
// comparison until the executor has selected the actual Responses channel.
func withCodexRefreshSource(ctx context.Context, previous *Auth, opts coreexecutor.Options) context.Context {
	if previous == nil || !strings.EqualFold(previous.Provider, "codex") || isOpenAIImageExecutionOptions(opts) {
		return ctx
	}
	var source atomic.Pointer[Auth]
	source.Store(previous)
	return context.WithValue(ctx, codexRefreshSourceKey{}, &source)
}

func CodexRefreshSource(ctx context.Context) *Auth {
	if source, ok := ctx.Value(codexRefreshSourceKey{}).(*atomic.Pointer[Auth]); ok {
		return source.Load()
	}
	return nil
}

// A retry can create a long-lived duplex stream. Only its initial attempt
// (including synchronous fallback) needs the previous credential.
func releaseCodexRefreshSource(ctx context.Context) {
	if source, ok := ctx.Value(codexRefreshSourceKey{}).(*atomic.Pointer[Auth]); ok {
		source.Store(nil)
	}
}

type codexWebsocketLookupKey struct{}

// WithCodexWebsocketLookup exposes the handler's session-aware credential
// lookup and the latest accepted config to an already running duplex stream.
func (m *Manager) WithCodexWebsocketLookup(ctx context.Context, lookup func(string) (*Auth, bool)) context.Context {
	if m == nil || lookup == nil {
		return ctx
	}
	return context.WithValue(ctx, codexWebsocketLookupKey{}, func(id string) (*Auth, *config.Config) {
		cfg, _ := m.runtimeConfig.Load().(*config.Config)
		current, ok := lookup(id)
		if !ok {
			return nil, cfg
		}
		return current, cfg
	})
}

func CodexWebsocketLookup(ctx context.Context, id string) (*Auth, *config.Config, bool) {
	lookup, _ := ctx.Value(codexWebsocketLookupKey{}).(func(string) (*Auth, *config.Config))
	if lookup == nil {
		return nil, nil, false
	}
	a, cfg := lookup(id)
	return a, cfg, true
}

// CodexAuthUsesAPIKey is shared by the executor and the OAuth identity gate.
func CodexAuthUsesAPIKey(a *Auth) bool {
	return a != nil && (a.AuthKind() == AuthKindAPIKey || authAttribute(a, AttributeAPIKey) != "")
}

// CodexConvergenceEnabled is called only for Responses attempts. Mixed grants
// are classified using the actual partition selected for this request.
func CodexConvergenceEnabled(cfg *config.Config, a *Auth, useSIWC bool) bool {
	if a == nil || !strings.EqualFold(a.Provider, "codex") || useSIWC || a.AuthKind() != AuthKindOAuth || CodexAuthUsesAPIKey(a) {
		return false
	}
	// Explicit OAuth and mixed grants can mask conflicting API key evidence.
	if normalizeAuthKind(authAttribute(a, AttributeAuthKind)) == AuthKindAPIKey || normalizeAuthKind(authMetadataString(a, AttributeAuthKind)) == AuthKindAPIKey || authMetadataString(a, AttributeAPIKey) != "" {
		return false
	}
	mode, err := config.ParseCodexConvergenceMode(a.Metadata[config.CodexConvergenceMetadataKey])
	if err != nil {
		return false
	}
	if mode == "" && cfg != nil {
		mode, err = config.ParseCodexConvergenceMode(cfg.Codex.IdentityConvergence.Mode)
	}
	return err == nil && mode == config.CodexConvergenceDevice
}

// CodexMetadataSubject reads the trusted credential metadata used by device
// identity and history ownership. Empty or non-string values fall through to
// the next alias. Token claims remain a separate authorization concern.
func CodexMetadataSubject(auth *Auth) (accountID, userID string) {
	if auth == nil {
		return "", ""
	}
	value := func(keys ...string) string {
		for _, key := range keys {
			if raw, ok := auth.Metadata[key].(string); ok {
				if trimmed := strings.TrimSpace(raw); trimmed != "" {
					return trimmed
				}
			}
		}
		return ""
	}
	return value("account_id", "accountId", "chatgpt_account_id"), value("chatgpt_user_id", "chatgptUserId")
}

// CodexWebsocketHistory carries the original frame and a deferred tool-cache
// lookup. Only the executor knows the owner of the selected attempt.
type CodexWebsocketHistory struct {
	Original []byte
	Prepare  func(owner string, enabled bool, payload []byte) ([]byte, bool)
}

type codexHistoryKey struct{}

func WithCodexWebsocketHistory(ctx context.Context, history CodexWebsocketHistory) context.Context {
	return context.WithValue(ctx, codexHistoryKey{}, history)
}

func CodexHistoryFromContext(ctx context.Context) CodexWebsocketHistory {
	history, _ := ctx.Value(codexHistoryKey{}).(CodexWebsocketHistory)
	return history
}

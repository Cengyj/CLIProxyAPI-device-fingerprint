package auth

import (
	"context"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// CodexConvergencePolicySnapshot is a value-only view used at websocket turn
// boundaries. It contains no tokens, subjects, or mutable configuration maps.
type CodexConvergencePolicySnapshot struct {
	Mode           config.CodexConvergenceMode
	Source         string
	Identity       config.CodexIdentityConvergenceConfig
	HeaderDefaults config.CodexHeaderDefaults
}

// CodexConvergencePolicySnapshot resolves the latest policy against the same
// immutable credential used by the caller's live credential check.
func (m *Manager) CodexConvergencePolicySnapshot(auth *Auth, useSIWC bool) CodexConvergencePolicySnapshot {
	cfg := m.runtimeConfigSnapshot()
	mode, source := CodexConvergencePolicy(cfg, auth, useSIWC)
	snapshot := CodexConvergencePolicySnapshot{Mode: mode, Source: source}
	if mode != config.CodexConvergenceOff && cfg != nil {
		snapshot.Identity = cfg.Codex.IdentityConvergence
		snapshot.HeaderDefaults = cfg.CodexHeaderDefaults
	}
	return snapshot
}

type websocketConvergencePolicyKey struct{}

// WithWebsocketConvergencePolicy registers a passive policy lookup. Registration
// does not resolve credentials, derive an identity, or initialize history state.
func WithWebsocketConvergencePolicy(ctx context.Context, lookup func(*Auth, bool) CodexConvergencePolicySnapshot) context.Context {
	if lookup == nil {
		return ctx
	}
	return context.WithValue(ctx, websocketConvergencePolicyKey{}, lookup)
}

// WebsocketConvergencePolicy reports whether a live policy lookup was registered.
// Absence leaves standalone executor callers on their captured configuration.
func WebsocketConvergencePolicy(ctx context.Context, auth *Auth, useSIWC bool) (CodexConvergencePolicySnapshot, bool) {
	if ctx == nil {
		return CodexConvergencePolicySnapshot{}, false
	}
	lookup, ok := ctx.Value(websocketConvergencePolicyKey{}).(func(*Auth, bool) CodexConvergencePolicySnapshot)
	if !ok || lookup == nil {
		return CodexConvergencePolicySnapshot{}, false
	}
	return lookup(auth, useSIWC), true
}

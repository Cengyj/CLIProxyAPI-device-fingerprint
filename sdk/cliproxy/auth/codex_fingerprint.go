package auth

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

type CodexFingerprintSettings = codex.FingerprintSettings

// CodexFingerprintStore identifies the authoritative backend for the optional
// fingerprint readiness check. A file mirror does not grant remote stores
// cross-process identity initialization; unknown stores require preprovisioning.
type CodexFingerprintStore interface {
	CodexFingerprintSourceKind() string
}

// ValidateCodexFingerprintMetadata validates explicit credential configuration
// writes. Unlike resolution, it also validates identity fields while disabled.
func ValidateCodexFingerprintMetadata(a *Auth) error {
	if !IsCodexFingerprintOAuth(a) {
		return nil
	}
	return codex.ValidateFingerprintMetadata(a.Metadata)
}

// IsCodexFingerprintOAuth deliberately classifies the selected credential,
// independent of model aliases, client user agents, and inbound API keys.
func IsCodexFingerprintOAuth(a *Auth) bool {
	return a != nil && strings.EqualFold(strings.TrimSpace(a.Provider), "codex") && a.AuthKind() == AuthKindOAuth
}

func codexFingerprintDefaultMode(cfg *config.Config) config.CodexFingerprintMode {
	if cfg == nil {
		return config.CodexFingerprintOff
	}
	return cfg.Codex.Fingerprint.Mode
}

// ResolveCodexFingerprintMode does not inspect permanent identity material.
func ResolveCodexFingerprintMode(cfg *config.Config, a *Auth) (config.CodexFingerprintMode, error) {
	if !IsCodexFingerprintOAuth(a) {
		return config.CodexFingerprintOff, nil
	}
	return codex.ResolveFingerprintMode(codexFingerprintDefaultMode(cfg), a.Metadata)
}

// ResolveCodexFingerprint is the read-only request construction API. The
// credential lifecycle must commit missing seeds before invoking an executor.
func ResolveCodexFingerprint(cfg *config.Config, a *Auth) (CodexFingerprintSettings, error) {
	if !IsCodexFingerprintOAuth(a) {
		return CodexFingerprintSettings{Mode: config.CodexFingerprintOff}, nil
	}
	settings, errResolve := codex.ResolveFingerprintSettings(codexFingerprintDefaultMode(cfg), a.Metadata)
	if errResolve == nil && settings.Mode.Capabilities().Enabled {
		if settings.IdentityProfile == "" && cfg != nil {
			settings.IdentityProfile = cfg.Codex.Fingerprint.IdentityProfile
		}
		if err := config.ValidateCodexIdentityProfile(settings.IdentityProfile); err != nil {
			return settings, err
		}
		if settings.IdentityProfile == "" {
			settings.IdentityProfile = "isolated-v2"
		}
	}
	if errors.Is(errResolve, codex.ErrFingerprintSeedRequired) {
		return settings, fmt.Errorf("Codex OAuth fingerprint identity is not ready: %w; initialize it through the credential lifecycle or provision codex_fingerprint.seed and algorithm_version=1", errResolve)
	}
	return settings, errResolve
}

// EnsureCodexFingerprintAuth is a credential lifecycle operation. It never
// mutates the provided Auth or publishes an uncommitted random identity.
func EnsureCodexFingerprintAuth(ctx context.Context, cfg *config.Config, a *Auth) (*Auth, error) {
	return ensureCodexFingerprintAuth(ctx, cfg, a, nil)
}

func ensureCodexFingerprintAuth(ctx context.Context, cfg *config.Config, a *Auth, sourceKind func(*Auth) string) (*Auth, error) {
	mode, errMode := ResolveCodexFingerprintMode(cfg, a)
	if errMode != nil || !mode.Capabilities().Enabled {
		return a, errMode
	}
	_, errResolve := codex.ResolveFingerprintSettings(codexFingerprintDefaultMode(cfg), a.Metadata)
	if errResolve == nil {
		return a, nil
	}
	if !errors.Is(errResolve, codex.ErrFingerprintSeedRequired) {
		return nil, errResolve
	}
	source := a.AuthSourceKind()
	if sourceKind != nil {
		source = sourceKind(a)
	}
	if source != AuthSourceFile {
		return nil, fmt.Errorf("Codex fingerprint seed must be preprovisioned for %q credentials; local file locking is not distributed CAS (set codex_fingerprint.seed to a canonical nonzero UUID and algorithm_version=1)", source)
	}
	path := strings.TrimSpace(a.Attributes[AttributePath])
	if path == "" && strings.TrimSpace(a.FileName) != "" {
		path = strings.TrimSpace(a.FileName)
		if !filepath.IsAbs(path) && cfg != nil && strings.TrimSpace(cfg.AuthDir) != "" {
			path = filepath.Join(cfg.AuthDir, path)
		}
	}
	if path == "" {
		return nil, fmt.Errorf("Codex fingerprint initialization requires a persisted OAuth credential path; provision the seed before publishing this credential")
	}
	committed, errInitialize := codex.InitializeFingerprintFile(ctx, path, codexFingerprintDefaultMode(cfg))
	if errInitialize != nil {
		return nil, errInitialize
	}
	updated := a.Clone()
	if updated.Metadata == nil {
		updated.Metadata = make(map[string]any)
	}
	if value, present := committed[codex.FingerprintMetadataKey]; present {
		updated.Metadata[codex.FingerprintMetadataKey] = value
	} else {
		delete(updated.Metadata, codex.FingerprintMetadataKey)
	}
	if _, errReady := ResolveCodexFingerprint(cfg, updated); errReady != nil {
		return nil, errReady
	}
	return updated, nil
}

func (m *Manager) codexFingerprintSourceKind(a *Auth) string {
	source := a.AuthSourceKind()
	if source != AuthSourceFile {
		return source
	}
	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	if store == nil {
		return source
	}
	if backend, ok := store.(CodexFingerprintStore); ok {
		if authoritative := normalizeAuthSourceKind(backend.CodexFingerprintSourceKind()); authoritative != "" {
			return authoritative
		}
	}
	return "unrecognized store"
}

// prepareCodexFingerprintAuth runs after selection, before request construction.
// CountTokens remains a local operation and must not create permanent identity.
func (m *Manager) prepareCodexFingerprintAuth(ctx context.Context, selected *Auth) (*Auth, error) {
	if m == nil || selected == nil || (ctx != nil && ctx.Value(countRequestContextKey{}) == true) {
		return selected, nil
	}
	cfg, _ := m.runtimeConfig.Load().(*config.Config)
	mode, errMode := ResolveCodexFingerprintMode(cfg, selected)
	if errMode != nil || !mode.Capabilities().Enabled {
		return selected, errMode
	}
	if _, errReady := codex.ResolveFingerprintSettings(codexFingerprintDefaultMode(cfg), selected.Metadata); !errors.Is(errReady, codex.ErrFingerprintSeedRequired) {
		return selected, errReady
	}
	if strings.TrimSpace(selected.ID) == "" {
		return ensureCodexFingerprintAuth(ctx, cfg, selected, m.codexFingerprintSourceKind)
	}
	releaseMutation, errMutation := m.lockAuthMutationContext(ctx, selected.ID)
	if errMutation != nil {
		return nil, errMutation
	}
	defer releaseMutation()
	m.mu.RLock()
	current := m.auths[selected.ID].Clone()
	m.mu.RUnlock()
	if current == nil {
		// Home dispatch credentials have no local owner. They must carry a
		// preprovisioned seed and never initialize a dispatch-side file mirror.
		return nil, fmt.Errorf("Codex fingerprint identity requires a preprovisioned seed on a dispatched credential")
	}
	if current.RegistrationEpoch != selected.RegistrationEpoch || current.CredentialVersion != selected.CredentialVersion {
		return nil, errVerifyCredentialSuperseded
	}
	prepared, errPrepare := ensureCodexFingerprintAuth(ctx, cfg, current, m.codexFingerprintSourceKind)
	if errPrepare != nil || prepared == current {
		return prepared, errPrepare
	}
	m.mu.Lock()
	latest := m.auths[selected.ID]
	if latest == nil || latest.RegistrationEpoch != current.RegistrationEpoch || latest.CredentialVersion != current.CredentialVersion {
		m.mu.Unlock()
		return nil, errVerifyCredentialSuperseded
	}
	published := latest.Clone()
	if published.Metadata == nil {
		published.Metadata = make(map[string]any)
	}
	published.Metadata[codex.FingerprintMetadataKey] = prepared.Metadata[codex.FingerprintMetadataKey]
	published.Generation++
	m.auths[selected.ID] = published
	m.notifyAuthChangeLocked(selected.ID)
	m.mu.Unlock()
	releaseMutation()
	if m.scheduler != nil {
		m.scheduler.upsertAuth(published.Clone())
	}
	m.structuralEpoch.Add(1)
	return published.Clone(), nil
}

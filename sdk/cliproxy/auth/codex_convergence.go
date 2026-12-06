package auth

import (
	"context"
	"net/http"
	"strings"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// CodexConvergencePolicy is the sole mode resolver for model requests and their
// credential lifecycle. The actual authentication branch precedes all overrides.
func CodexConvergencePolicy(cfg *config.Config, auth *Auth, useSIWC bool) (config.CodexConvergenceMode, string) {
	if auth == nil || !strings.EqualFold(auth.Provider, "codex") || auth.AuthKind() == AuthKindAPIKey || strings.TrimSpace(auth.Attributes["api_key"]) != "" || useSIWC {
		return config.CodexConvergenceOff, "outside_scope"
	}
	if raw, ok := auth.Metadata[config.CodexConvergenceMetadataKey]; ok {
		mode, err := config.ParseCodexConvergenceMode(raw)
		if err != nil {
			return config.CodexConvergenceOff, "invalid_credential_policy"
		}
		if mode != "" {
			return mode, "credential"
		}
	}
	if cfg != nil {
		mode, err := config.ParseCodexConvergenceMode(cfg.Codex.IdentityConvergence.Mode)
		if err != nil {
			return config.CodexConvergenceOff, "invalid_global_policy"
		}
		if mode != "" {
			return mode, "global"
		}
	}
	return config.CodexConvergenceOff, "default"
}

func (m *Manager) codexConvergenceEnabled(ctx context.Context, auth *Auth, headers ...http.Header) bool {
	cfg, _ := m.runtimeConfig.Load().(*config.Config)
	mode, _ := CodexConvergencePolicy(cfg, auth, IsCodexUseSIWCForRequest(ctx, auth, headers...))
	return mode != config.CodexConvergenceOff
}

// MayUseCodexConvergence only decides whether ingress validation must wait for
// selection. It never selects an auth or enables a request's actual policy.
func (m *Manager) MayUseCodexConvergence() bool {
	if m == nil {
		return false
	}
	cfg, _ := m.runtimeConfig.Load().(*config.Config)
	if mode, _ := CodexConvergencePolicy(cfg, &Auth{Provider: "codex"}, false); mode != config.CodexConvergenceOff {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, auth := range m.auths {
		if mode, _ := CodexConvergencePolicy(cfg, auth, false); mode != config.CodexConvergenceOff {
			return true
		}
	}
	return false
}

func (m *Manager) executorUsesCodexConvergence(ctx context.Context, auth *Auth, headers http.Header, executor ProviderExecutor) bool {
	enabled := false
	if policy, ok := executor.(interface {
		UsesCodexConvergence(context.Context, *Auth, http.Header) bool
	}); ok {
		enabled = policy.UsesCodexConvergence(ctx, auth, headers)
	} else {
		enabled = m.codexConvergenceEnabled(ctx, auth, headers)
	}
	return enabled
}

func validateWebsocketLegacyInput(ctx context.Context, auth *Auth, headers http.Header, executor ProviderExecutor) error {
	err := coreexecutor.CheckWebsocketLegacyValidation(ctx, false)
	if err == nil {
		return nil
	}
	if policy, ok := executor.(interface {
		UsesCodexConvergence(context.Context, *Auth, http.Header) bool
	}); ok && policy.UsesCodexConvergence(ctx, auth, headers) {
		return nil
	}
	return err
}

func validateDeferredImageInput(ctx context.Context, auth *Auth, headers http.Header, executor ProviderExecutor) error {
	err := codexrequest.CheckDeferredImageValidation(ctx, false)
	if err == nil {
		return nil
	}
	// Only an executor implementing the actual device pipeline may consume
	// the extended ingress shape. Pool eligibility is not an execution policy.
	if policy, ok := executor.(interface {
		UsesCodexConvergence(context.Context, *Auth, http.Header) bool
	}); ok && policy.UsesCodexConvergence(ctx, auth, headers) {
		return nil
	}
	return err
}

func (m *Manager) withCodexConvergenceSubject(ctx context.Context, auth *Auth, headers http.Header, executor ProviderExecutor) context.Context {
	if !m.executorUsesCodexConvergence(ctx, auth, headers, executor) {
		return ctx
	}
	return withCodexRequestSubject(ctx, auth)
}

package management

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// codexConvergenceSummary exposes only policy metadata, never credential tokens.
// Its effective mode describes the outer OAuth branch, not every request that
// might use this credential. Actual SIWC requests remain outside that scope.
type codexConvergenceSummary struct {
	CredentialMode    *config.CodexConvergenceMode `json:"credential_mode"`
	GlobalMode        config.CodexConvergenceMode  `json:"global_mode"`
	EffectiveMode     config.CodexConvergenceMode  `json:"effective_mode"`
	Source            string                       `json:"source"`
	Scope             string                       `json:"scope"`
	Editable          bool                         `json:"editable"`
	UnavailableReason string                       `json:"unavailable_reason,omitempty"`
}

func (h *Handler) codexConvergenceSummary(auth *coreauth.Auth) codexConvergenceSummary {
	// Only the scalar default is needed. Do not clone the complete runtime
	// configuration for every credential row in the management list.
	var cfg config.Config
	h.mu.Lock()
	if h.cfg != nil {
		cfg.Codex.IdentityConvergence.Mode = h.cfg.Codex.IdentityConvergence.Mode
	}
	h.mu.Unlock()
	global, _ := config.ParseCodexConvergenceMode(cfg.Codex.IdentityConvergence.Mode)
	if global == "" {
		global = config.CodexConvergenceOff
	}
	mode, source := coreauth.CodexConvergencePolicy(&cfg, auth, false)
	summary := codexConvergenceSummary{
		GlobalMode: global, EffectiveMode: mode, Source: source,
		Scope: "ordinary_codex_oauth", Editable: true,
	}
	if mode, err := config.ParseCodexConvergenceMode(auth.Metadata[config.CodexConvergenceMetadataKey]); err == nil && mode != "" {
		summary.CredentialMode = &mode
	}
	switch {
	case auth.AuthKind() == coreauth.AuthKindAPIKey || strings.TrimSpace(auth.Attributes[coreauth.AttributeAPIKey]) != "":
		summary.UnavailableReason = "api_key"
	case coreauth.IsPluginVirtualAuth(auth):
		summary.UnavailableReason = "virtual_credential"
	case isRuntimeOnlyAuth(auth):
		summary.UnavailableReason = "runtime_only"
	default:
		access, _ := auth.Metadata["access_token"].(string)
		refresh, _ := auth.Metadata["refresh_token"].(string)
		if strings.TrimSpace(access) == "" && strings.TrimSpace(refresh) == "" {
			summary.UnavailableReason = "missing_outer_oauth"
			summary.EffectiveMode, summary.Source = config.CodexConvergenceOff, "outside_scope"
		}
	}
	summary.Editable = summary.UnavailableReason == ""
	return summary
}

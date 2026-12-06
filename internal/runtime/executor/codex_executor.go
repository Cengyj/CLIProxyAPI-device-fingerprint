package executor

import (
	"context"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// CodexExecutor is a stateless executor for Codex (OpenAI Responses API entrypoint).
// If api_key is unavailable on auth, it falls back to legacy via ClientAdapter.
type CodexExecutor struct {
	cfg           *config.Config
	versionSource *helps.CodexClientVersionSource
}

func NewCodexExecutor(cfg *config.Config) *CodexExecutor { return &CodexExecutor{cfg: cfg} }

// WithClientVersionSource injects the service-owned discovery snapshot before
// registration. Executors never start discovery or retain credential workers.
func (e *CodexExecutor) WithClientVersionSource(source *helps.CodexClientVersionSource) *CodexExecutor {
	e.versionSource = source
	return e
}

func (e *CodexExecutor) withConvergenceClientProfile(ctx context.Context, auth *cliproxyauth.Auth, headers http.Header) (context.Context, error) {
	if !e.UsesCodexConvergence(ctx, auth, headers) {
		return ctx, nil
	}
	var defaults config.CodexHeaderDefaults
	if e.cfg != nil {
		defaults = e.cfg.CodexHeaderDefaults
	}
	return helps.WithCodexClientProfile(ctx, defaults, e.versionSource.Snapshot())
}

func (e *CodexExecutor) Identifier() string { return "codex" }

// UsesCodexConvergence lets the manager capture history ownership with the same
// configuration snapshot as the selected executor, including embedded use.
func (e *CodexExecutor) UsesCodexConvergence(ctx context.Context, auth *cliproxyauth.Auth, headers http.Header) bool {
	if e == nil {
		return false
	}
	mode, _ := cliproxyauth.CodexConvergencePolicy(e.cfg, auth, cliproxyauth.IsCodexUseSIWCForRequest(ctx, auth, headers))
	return mode != config.CodexConvergenceOff
}

func (e *CodexExecutor) modelLevelCooling() bool {
	return e != nil && e.cfg != nil && e.cfg.Codex.ModelLevelCooling
}

// SupportsApplyPatch reports the actual executor contract, independent of its provider name.
func (e *CodexExecutor) SupportsApplyPatch() bool { return e != nil }

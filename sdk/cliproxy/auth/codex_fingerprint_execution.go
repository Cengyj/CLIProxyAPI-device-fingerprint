package auth

import (
	"context"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexFingerprintContinuityOwnerKey struct{}

// bindCodexFingerprintContinuityOwner carries only a reference to an existing
// lifecycle object; it does not enable continuity policy or allocate a registry.
func bindCodexFingerprintContinuityOwner(ctx context.Context, owner *continuitySession) context.Context {
	if ctx == nil || owner == nil || continuitySessionFromContext(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, codexFingerprintContinuityOwnerKey{}, owner)
}

// withCodexFingerprintExecution lazily attaches request-owned snapshot storage
// only after the selected OAuth credential has opted in. Existing execution
// scopes retain it across retry rounds; the off path allocates nothing.
func (m *Manager) withCodexFingerprintExecution(ctx context.Context, auth *Auth) context.Context {
	if ctx != nil && ctx.Value(countRequestContextKey{}) == true {
		return ctx
	}
	if cliproxyexecutor.CodexFingerprintOperationFromContext(ctx) != nil {
		return ctx
	}
	cfg, _ := m.runtimeConfig.Load().(*config.Config)
	mode, err := ResolveCodexFingerprintMode(cfg, auth)
	if err != nil || !mode.Capabilities().Enabled {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var operation *cliproxyexecutor.CodexFingerprintOperation
	if scope, _ := ctx.Value(inFlightScopeContextKey{}).(*inFlightScope); scope != nil {
		scope.fingerprintMu.Lock()
		if scope.fingerprintOperation == nil {
			scope.fingerprintOperation = &cliproxyexecutor.CodexFingerprintOperation{}
		}
		operation = scope.fingerprintOperation
		scope.fingerprintMu.Unlock()
	} else {
		continuity := continuitySessionFromContext(ctx)
		if continuity == nil {
			continuity, _ = ctx.Value(codexFingerprintContinuityOwnerKey{}).(*continuitySession)
		}
		if continuity != nil {
			continuity.fingerprintMu.Lock()
			if continuity.fingerprintOperation == nil {
				continuity.fingerprintOperation = &cliproxyexecutor.CodexFingerprintOperation{}
			}
			operation = continuity.fingerprintOperation
			continuity.fingerprintMu.Unlock()
		} else {
			operation = &cliproxyexecutor.CodexFingerprintOperation{}
		}
	}
	return cliproxyexecutor.WithCodexFingerprintOperation(ctx, operation)
}

// withIsolatedCodexFingerprintExecution gives an operator probe its own scope,
// distinct from a caller's inference or another verification invocation.
func (m *Manager) withIsolatedCodexFingerprintExecution(ctx context.Context, auth *Auth) context.Context {
	cfg, _ := m.runtimeConfig.Load().(*config.Config)
	mode, errMode := ResolveCodexFingerprintMode(cfg, auth)
	if errMode == nil && mode.Capabilities().Enabled {
		return cliproxyexecutor.WithCodexFingerprintOperation(ctx, &cliproxyexecutor.CodexFingerprintOperation{})
	}
	if cliproxyexecutor.CodexFingerprintOperationFromContext(ctx) != nil {
		return cliproxyexecutor.WithCodexFingerprintOperation(ctx, nil)
	}
	return ctx
}

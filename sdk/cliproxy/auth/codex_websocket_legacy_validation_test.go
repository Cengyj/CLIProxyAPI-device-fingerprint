package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type legacyValidationBoundaryExecutor struct {
	prewarmBoundaryExecutor
	cfg *config.Config
}

func (e *legacyValidationBoundaryExecutor) UsesCodexConvergence(ctx context.Context, auth *Auth, headers http.Header) bool {
	mode, _ := CodexConvergencePolicy(e.cfg, auth, IsCodexUseSIWCForRequest(ctx, auth, headers))
	return mode != config.CodexConvergenceOff
}

func TestCodexReferenceLegacyValidationUsesActualExecutor(t *testing.T) {
	for _, branch := range []string{"oauth", "off", "credential_off", "api_key", "siwc", "other_provider", "unsupported_codex_executor"} {
		t.Run(branch, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			auth := &Auth{ID: t.Name(), Provider: "codex", Status: StatusActive, Metadata: map[string]any{"access_token": "fixture", "account_id": "owner"}}
			switch branch {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "credential_off":
				auth.Metadata["codex_convergence_mode"] = "off"
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "fixture"}
			case "siwc":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc"}
			case "other_provider":
				auth.Provider = "claude"
			}
			bound := &legacyValidationBoundaryExecutor{prewarmBoundaryExecutor: prewarmBoundaryExecutor{provider: auth.Provider}, cfg: cfg}
			var executor ProviderExecutor = bound
			if branch == "unsupported_codex_executor" {
				executor = &bound.prewarmBoundaryExecutor
			}
			manager := NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			want := &core.WebsocketRequestValidationError{Status: 400, Message: "websocket request requires array field: input"}
			ctx := core.WithWebsocketLegacyValidation(t.Context(), want)
			intercepts, attempts := 0, 0
			opts := core.Options{RequestAfterAuthInterceptor: func(context.Context, core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
				intercepts++
				return core.RequestAfterAuthInterceptResponse{}
			}}
			result, err := manager.executeStreamWithModelPoolAndAttemptHook(ctx, executor, auth, auth.Provider,
				core.Request{Model: "legacy-validation-model", Payload: []byte(`{"input":"caller"}`)}, opts,
				"legacy-validation-model", "", []string{"legacy-validation-model"}, false, OAuthModelAliasResult{}, nil, false, true,
				func(*Auth) { attempts++ })
			if branch != "oauth" {
				if !errors.Is(err, want) || result != nil || bound.streamCalls != 0 || intercepts != 0 || attempts != 0 || hasUpstreamExecutionAttempt(err) {
					t.Fatalf("legacy validation escaped: result=%v err=%v sends=%d intercepts=%d attempts=%d", result, err, bound.streamCalls, intercepts, attempts)
				}
				return
			}
			if err != nil || result == nil {
				t.Fatalf("reference scope rejected root: %v", err)
			}
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
			}
			if bound.streamCalls != 1 {
				t.Fatalf("model sends=%d", bound.streamCalls)
			}
		})
	}
}

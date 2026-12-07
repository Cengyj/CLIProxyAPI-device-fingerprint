package helps

import (
	"context"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Every iteration owns a credential clone, context and business Docs. Followup
// cases include both preparations, so parsing is never moved outside the timer.
func BenchmarkCodexIdentitySubjectReuseLifecycle(b *testing.B) {
	codexSubjectCostLogging(b)
	for _, scenario := range []string{"fresh_owner", "standalone_wire", "same_attempt", "token_rotation", "subject_change", "unresolved_grant", "off", "api_key", "actual_siwc"} {
		b.Run(scenario, func(b *testing.B) {
			kind := "jwt"
			if scenario == "unresolved_grant" {
				kind = "conflict"
			}
			template := codexSubjectCostAuth(kind)
			cfg := identityTestConfig()
			if scenario == "off" {
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			}
			if scenario == "api_key" {
				template.Attributes["api_key"] = "synthetic-key"
			}
			useSIWC := scenario == "actual_siwc"
			enabled := scenario != "off" && scenario != "api_key" && !useSIWC
			rotated := codexSubjectCostJWT("synthetic-account-A", "synthetic-user-A", "rotated-access")
			changed := codexSubjectCostJWT("synthetic-account-A", "synthetic-user-B", "changed-access")
			raw := []byte(`{"input":"hello","client_metadata":{"session_id":"session","thread_id":"thread"}}`)
			b.ReportAllocs()
			for b.Loop() {
				auth := template.Clone()
				ctx := context.Background()
				if scenario != "standalone_wire" {
					ctx = WithCodexIdentityOwner(ctx, cfg, auth, useSIWC)
				}
				first, err := PrepareCodexIdentity(ctx, cfg, auth, useSIWC, nil, raw, ojson.NewDoc(raw))
				if err != nil || (first != nil) != enabled {
					b.Fatalf("first preparation: %v", err)
				}
				switch scenario {
				case "same_attempt":
				case "token_rotation":
					auth.Metadata["access_token"] = rotated
				case "subject_change":
					auth.Metadata["access_token"] = changed
				case "unresolved_grant":
					auth.Metadata["refresh_token"] = "rotated-refresh"
				default:
					continue
				}
				ctx = WithCodexIdentityOwner(ctx, cfg, auth, useSIWC)
				second, err := PrepareCodexWebsocketIdentity(ctx, cfg, auth, useSIWC, nil, raw, ojson.NewDoc(raw))
				if err != nil || second == nil {
					b.Fatalf("followup preparation: %v", err)
				}
			}
		})
	}
}

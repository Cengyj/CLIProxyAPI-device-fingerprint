package helps

import (
	"context"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentityLiveGlobalPolicy(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after config.CodexConvergenceMode
		change        string
		want          bool
	}{
		{"off_off", config.CodexConvergenceOff, config.CodexConvergenceOff, "", true},
		{"off_device", config.CodexConvergenceOff, config.CodexConvergenceDevice, "", false},
		{"device_off", config.CodexConvergenceDevice, config.CodexConvergenceOff, "", false},
		{"device_device", config.CodexConvergenceDevice, config.CodexConvergenceDevice, "", true},
		{"installation", config.CodexConvergenceDevice, config.CodexConvergenceDevice, "installation", false},
		{"static_profile", config.CodexConvergenceDevice, config.CodexConvergenceDevice, "profile", false},
		{"token_rotation", config.CodexConvergenceDevice, config.CodexConvergenceDevice, "token", true},
		{"credential_off_overrides_global", config.CodexConvergenceOff, config.CodexConvergenceDevice, "credential_off", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := identityTestConfig()
			old.Codex.IdentityConvergence.Mode = tc.before
			next := identityTestConfig()
			next.Codex.IdentityConvergence.Mode = tc.after
			auth := identityTestAuth()
			if tc.change == "credential_off" {
				auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
			}
			identity, err := PrepareCodexWebsocketIdentity(t.Context(), old, auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			current := auth.Clone()
			switch tc.change {
			case "installation":
				next.Codex.IdentityConvergence.InstallationID = "custom-installation"
			case "profile":
				next.CodexHeaderDefaults.Version = "0.300.0"
			case "token":
				current.Metadata["access_token"] = "new-token"
			}
			lookups := 0
			ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(id string) (*coreauth.Auth, bool) { lookups++; return current, id == auth.ID })
			ctx = coreauth.WithWebsocketConvergencePolicy(ctx, func(live *coreauth.Auth, useSIWC bool) coreauth.CodexConvergencePolicySnapshot {
				if live != current {
					t.Error("policy did not use same live credential")
				}
				mode, source := coreauth.CodexConvergencePolicy(next, live, useSIWC)
				return coreauth.CodexConvergencePolicySnapshot{Mode: mode, Source: source, Identity: next.Codex.IdentityConvergence, HeaderDefaults: next.CodexHeaderDefaults}
			})
			if got := MatchesLiveCodexIdentity(ctx, old, auth, nil, identity); got != tc.want {
				t.Errorf("match=%t want=%t", got, tc.want)
			}
			if lookups != 1 {
				t.Errorf("credential lookups=%d", lookups)
			}
		})
	}
}

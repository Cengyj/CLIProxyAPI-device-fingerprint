package helps

import "testing"

func TestCodexDeviceFingerprintBearerConflictsWithSparseHints(t *testing.T) {
	for _, tc := range []struct {
		name, account, bearerAccount, bearerMember string
		recover                                    bool
	}{
		{"different-member", "workspace-a", "workspace-a", "member-b", false},
		{"different-workspace", "", "workspace-b", "member-a", false},
		{"account-only-bearer", "", "workspace-b", "", false},
		{"member-only-bearer", "workspace-a", "", "member-b", false},
		{"same-member", "workspace-a", "workspace-a", "member-a", true},
		{"opaque-renewal", "workspace-a", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := codexDeviceTestConfig()
			var warm, cold CodexDeviceResolver
			old := codexDeviceTestAuth("record", "workspace-a")
			old.RegistrationEpoch, old.CredentialVersion = 1, 1
			old.Metadata["plan_type"] = "team"
			old.Metadata["chatgpt_user_id"] = "member-a"
			old.Metadata["access_token"] = codexDeviceTestToken(t, "workspace-a", "member-a", "team")
			first := warm.Resolve(cfg, old, false, codexDeviceTestURL)

			next := codexDeviceTestAuth(old.ID, tc.account)
			next.RegistrationEpoch, next.CredentialVersion = 1, 2
			next.Metadata["plan_type"] = "team"
			next.Metadata["access_token"] = "opaque-renewal"
			if tc.bearerAccount != "" || tc.bearerMember != "" {
				next.Metadata["access_token"] = codexDeviceTestToken(t, tc.bearerAccount, tc.bearerMember, "team")
			}
			want := cold.Resolve(cfg, next, false, codexDeviceTestURL).ID
			if want == first.ID {
				t.Fatal("cold fixture did not need a member hint")
			}
			if tc.recover {
				want = first.ID
			}
			if got := warm.Resolve(cfg, next, false, codexDeviceTestURL).ID; got != want {
				t.Errorf("partial credential resolved to %q, want %q", got, want)
			}
			// A late complete request and a later opaque renewal must not
			// re-establish a member already disproved by the selected bearer.
			warm.Resolve(cfg, old, false, codexDeviceTestURL)
			next.CredentialVersion++
			next.Metadata["access_token"] = "another-opaque-renewal"
			if got := warm.Resolve(cfg, next, false, codexDeviceTestURL).ID; got != want {
				t.Errorf("later renewal resolved to %q, want %q", got, want)
			}
		})
	}
}

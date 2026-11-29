package helps

import (
	"strings"
	"testing"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

func TestCodexDeviceFingerprintPlanProvenancePrecedence(t *testing.T) {
	for _, source := range []string{"attributes", "metadata"} {
		for _, defaulted := range []bool{false, true} {
			t.Run(source+map[bool]string{false: "/explicit-free", true: "/defaulted-free"}[defaulted], func(t *testing.T) {
				cfg := codexDeviceTestConfig()
				var resolver CodexDeviceResolver
				initial := codexDeviceTestAuth("team-file", "acc-team-1")
				initial.Metadata["id_token"] = codexDeviceTestToken(t, "acc-team-1", "user-aaa", "team")
				first := resolver.Resolve(cfg, initial, false, codexDeviceTestURL)
				current := codexDeviceTestAuth(initial.ID, "acc-team-1")
				current.Metadata["id_token"] = codexDeviceTestToken(t, "acc-team-1", "user-aaa", "")
				// A stale storage marker must never overrule an explicit source value.
				current.Storage = &codexauth.CodexTokenStorage{PlanType: "free", PlanTypeDefaulted: true}
				current.Metadata["plan_type"] = "free"
				current.Metadata["plan_type_defaulted"] = defaulted
				if source == "attributes" {
					current.Metadata["plan_type_defaulted"] = true
					current.Attributes["plan_type"] = "free"
					if defaulted {
						current.Attributes["plan_type_defaulted"] = "true"
					}
				}
				want := codexDeviceUUID("account\x00acc-team-1")
				if defaulted {
					want = first.ID
				}
				if got := resolver.Resolve(cfg, current, false, codexDeviceTestURL); got.ID != want {
					t.Fatal("plan provenance escaped its source or lost explicit free")
				}
			})
		}
	}
}

// TestCodexDeviceFingerprintWorkspacePlanPerMember verifies that the full set of
// multi-seat workspace plan names routes each member to its own installation ID.
// Before the fix, plans not in the original four-name list (team/business/enterprise/edu)
// fell through to the account-only branch and all members shared one ID.
func TestCodexDeviceFingerprintWorkspacePlanPerMember(t *testing.T) {
	// These plan names all map to the workspace/per-member branch.
	workspacePlans := []string{
		"team", "business", "enterprise", "edu",
		"self_serve_business_prolite",
		"self_serve_business_usage_based",
		"free_workspace",
		"enterprise_cbp_usage_based",
		"enterprise_cbp_automation",
		"education",
		// Case variants must also route correctly.
		"SELF_SERVE_BUSINESS_PROLITE",
		"Enterprise_CBP_Usage_Based",
	}
	for _, plan := range workspacePlans {
		t.Run("plan="+plan, func(t *testing.T) {
			cfg := codexDeviceTestConfig()
			var resolver CodexDeviceResolver
			account := "acc-ws-1"
			userA := codexDeviceTestAuth("member-a", account)
			userA.Metadata["chatgpt_user_id"] = "user-aaa"
			userA.Metadata["plan_type"] = plan
			userB := codexDeviceTestAuth("member-b", account)
			userB.Metadata["chatgpt_user_id"] = "user-bbb"
			userB.Metadata["plan_type"] = plan
			idA := resolver.Resolve(cfg, userA, false, codexDeviceTestURL).ID
			idB := resolver.Resolve(cfg, userB, false, codexDeviceTestURL).ID
			if idA == "" || idB == "" {
				t.Fatalf("plan=%q: one or both members got empty ID: a=%s b=%s", plan, idA, idB)
			}
			if idA == idB {
				t.Fatalf("plan=%q: different members share the same installation ID: %s", plan, idA)
			}
			// Both IDs must be derived from account+user, not account-only.
			wantA := codexDeviceUUID("account-user\x00" + account + "\x00user-aaa")
			wantB := codexDeviceUUID("account-user\x00" + account + "\x00user-bbb")
			if idA != wantA {
				t.Fatalf("plan=%q: member-a: got %s want %s", plan, idA, wantA)
			}
			if idB != wantB {
				t.Fatalf("plan=%q: member-b: got %s want %s", plan, idB, wantB)
			}
		})
	}

	// Plans that are NOT workspace plans must use the account-only branch.
	consumerPlans := []string{"free", "plus", "pro", "prolite"}
	for _, plan := range consumerPlans {
		t.Run("consumer-plan="+plan, func(t *testing.T) {
			cfg := codexDeviceTestConfig()
			var resolver CodexDeviceResolver
			account := "acc-consumer-1"
			userA := codexDeviceTestAuth("consumer-a", account)
			userA.Metadata["chatgpt_user_id"] = "user-aaa"
			userA.Metadata["plan_type"] = plan
			userB := codexDeviceTestAuth("consumer-b", account)
			userB.Metadata["chatgpt_user_id"] = "user-bbb"
			userB.Metadata["plan_type"] = plan
			idA := resolver.Resolve(cfg, userA, false, codexDeviceTestURL).ID
			idB := resolver.Resolve(cfg, userB, false, codexDeviceTestURL).ID
			wantAccount := codexDeviceUUID("account\x00" + account)
			if idA != wantAccount {
				t.Fatalf("consumer plan=%q: member-a got %s want account-only %s", plan, idA, wantAccount)
			}
			if idB != wantAccount {
				t.Fatalf("consumer plan=%q: member-b got %s want account-only %s", plan, idB, wantAccount)
			}
			// Consumer plan: different members may share the account-level ID.
			if !strings.HasPrefix(plan, "_") && idA != idB {
				t.Fatalf("consumer plan=%q: members diverged but should share account ID", plan)
			}
		})
	}
}

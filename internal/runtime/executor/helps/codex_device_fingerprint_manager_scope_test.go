package helps

import (
	"testing"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexDeviceFingerprintRecoveryDoesNotCrossManagers(t *testing.T) {
	full := codexDeviceTestAuth("same.json", "workspace")
	full.Metadata["plan_type"] = "team"
	full.Metadata["chatgpt_user_id"] = "member-a"
	first := coreauth.NewManager(nil, nil, nil)
	firstAuth, err := first.Register(t.Context(), full)
	if err != nil {
		t.Fatal(err)
	}
	sparse := codexDeviceTestAuth("same.json", "workspace")
	sparse.Metadata["plan_type"] = "team"
	second := coreauth.NewManager(nil, nil, nil)
	secondAuth, err := second.Register(t.Context(), sparse)
	if err != nil {
		t.Fatal(err)
	}
	if firstAuth.RegistrationEpoch != secondAuth.RegistrationEpoch || firstAuth.CredentialVersion != secondAuth.CredentialVersion {
		t.Fatal("fixture requires equal local versions")
	}
	var shared, cold CodexDeviceResolver
	cfg := codexDeviceTestConfig()
	memberID := shared.Resolve(cfg, firstAuth, false, codexDeviceTestURL).ID
	want := cold.Resolve(cfg, secondAuth, false, codexDeviceTestURL).ID
	if want == memberID {
		t.Fatal("sparse positive control unexpectedly knew the other member")
	}
	if got := shared.Resolve(cfg, secondAuth, false, codexDeviceTestURL).ID; got != want {
		t.Fatalf("shared resolver borrowed another manager's member: got %s want %s", got, want)
	}
	// Ordinary token refreshes preserve the same registration and are allowed
	// to recover omitted hints from its preceding complete identity.
	refreshed := firstAuth.Clone()
	delete(refreshed.Metadata, "chatgpt_user_id")
	refreshed.Metadata["access_token"] = "rotated-opaque-bearer"
	refreshed, err = first.UpdateRefreshedAuth(t.Context(), firstAuth, refreshed)
	if err != nil {
		t.Fatal(err)
	}
	if got := shared.Resolve(cfg, refreshed, false, codexDeviceTestURL).ID; got != memberID {
		t.Fatalf("same-registration refresh lost recovery: got %s want %s", got, memberID)
	}
}

package helps

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexSessionClearedPlanPreservesUnrevokedMember(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}}
			known := codexDeviceTestAuth("known", "account")
			known.Metadata["chatgpt_user_id"] = "member"
			known.Metadata["plan_type"] = "team"
			member := new(CodexDeviceResolver).Resolve(cfg, known, false, codexDeviceTestURL)
			if !member.SessionMode() {
				t.Fatal("positive member control did not enable session convergence")
			}
			cleared := codexDeviceTestAuth("cleared", "account")
			cleared.Metadata["id_token"] = codexDeviceTestToken(t, "account", "member", "plus")
			cleared.Metadata["plan_type"] = ""
			got := new(CodexDeviceResolver).Resolve(cfg, cleared, false, codexDeviceTestURL)
			if !got.SessionMode() || got.sessionID != member.sessionID {
				t.Fatal("cleared plan restored the personal-account identity or discarded the unrevoked member")
			}
			cleared.Metadata["chatgpt_user_id"] = ""
			revoked := new(CodexDeviceResolver).Resolve(cfg, cleared, false, codexDeviceTestURL)
			if revoked.SessionMode() {
				t.Fatal("explicit member revocation was replaced by retained ID-token claims")
			}
		})
	}
}

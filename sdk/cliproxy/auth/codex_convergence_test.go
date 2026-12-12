package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConvergencePolicy(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.InstallationID = "pin"
	a := &Auth{Provider: "CoDeX", Metadata: map[string]any{"access_token": "synthetic"}}
	if CodexConvergenceEnabled(cfg, a, false) || CodexConvergenceEnabled(nil, a, false) {
		t.Fatal("default or pin enabled convergence")
	}
	for _, tc := range []struct {
		mode   any
		global config.CodexConvergenceMode
		want   bool
	}{
		{"  device  ", "off", true}, {"DeVice", "", true}, {" OFF ", "device", false},
		{nil, "device", true}, {"", "device", true}, {" \t ", "DEVICE", true},
		{"invalid", "device", false}, {true, "device", false}, {123, "device", false},
	} {
		cfg.Codex.IdentityConvergence.Mode = tc.global
		a.Metadata[config.CodexConvergenceMetadataKey] = tc.mode
		if CodexConvergenceEnabled(cfg, a, false) != tc.want {
			t.Errorf("credential %v, global %s", tc.mode, tc.global)
		}
	}
	a.Metadata[config.CodexConvergenceMetadataKey] = "device"
	a.Metadata["use_siwc"] = true
	if CodexConvergenceEnabled(cfg, a, true) || !CodexConvergenceEnabled(cfg, a, false) {
		t.Fatal("mixed credential partition")
	}
	for _, other := range []*Auth{
		nil, {Provider: "other", Metadata: a.Metadata},
		{Provider: "codex", Metadata: map[string]any{"account_id": "test", "codex_convergence_mode": "device"}},
		{Provider: "codex", Metadata: a.Metadata, Attributes: map[string]string{AttributeAPIKey: "api", AttributeAuthKind: "oauth"}},
		{Provider: "codex", Metadata: a.Metadata, Attributes: map[string]string{AttributeAuthKind: "apikey"}},
		{Provider: "codex", Metadata: map[string]any{"auth_kind": "oauth", "api_key": "api", "codex_convergence_mode": "device"}},
	} {
		if CodexConvergenceEnabled(cfg, other, false) {
			t.Fatal("ineligible auth accepted")
		}
	}
}

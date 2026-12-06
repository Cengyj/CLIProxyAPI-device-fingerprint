package helps

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Literal vectors cover coherent completion rather than reproducing the
// reference's permissive observation classifier. Missing products select the
// builtin CLI; unknown or conflicting products reset the whole static bundle.
func TestCodexClientProfileStaticPresetVectors(t *testing.T) {
	for _, tc := range []struct {
		name, ua, origin string
		valid            bool
	}{
		{"version_beta_only", "", "", true},
		{"cli", "codex_cli_rs/0.100.0", "codex_cli_rs", true},
		{"case_trim", " CODEX_CLI_RS/0.100.0 ", " CODEX_CLI_RS ", true},
		{"cli_ua_only", "codex_cli_rs/0.100.0", "", true},
		{"cli_origin_only", "", "codex_cli_rs", true},
		{"unknown_agent", "arbitrary/1.0", "codex_cli_rs", false},
		{"unknown_origin", "codex_cli_rs/0.100.0", "static-product", false},
		{"cross_product", "codex_cli_rs/0.100.0", "Codex Desktop", false},
		{"desktop", "Codex Desktop/0.100.0", "Codex Desktop", true},
		{"desktop_marker", "agent/1 (Codex Desktop; 26.0)", "Codex Desktop", true},
		{"desktop_first_match_elsewhere", "prefix Codex Desktop/0.100.0 codex_cli_rs/0.100.0", "codex_cli_rs", false},
		{"legacy_alias", "codex_tui/0.100.0", "codex-tui", true},
		{"embedded_token", "shell/1 codex_exec/0.100.0", "codex_exec", true},
		{"first_unknown_token", "unknown_codex/1.0 codex_cli_rs/0.100.0", "codex_cli_rs", false},
		{"unknown_codex_origin", "codex_cli_rs/0.100.0", "codex_future", false},
		{"unknown_codex_origin_only", "", "codex_future", false},
		{"unknown_origin_bad_char", "codex_cli_rs/0.100.0", "codex/future", false},
		{"unknown_origin_long", "codex_cli_rs/0.100.0", "codex_123456789012345678901234567890123456789", false},
		{"no_version_number", "codex_cli_rs/test", "codex_cli_rs", false},
		{"desktop_no_digits", "Codex Desktop/test", "Codex Desktop", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := config.CodexHeaderDefaults{UserAgent: tc.ua, Originator: tc.origin, Version: "0.300.0", BetaFeatures: "fixture-beta"}
			got := ResolveCodexStaticClientProfile(input)
			if tc.valid {
				if got.Version != "0.300.0" || got.BetaFeatures != "fixture-beta" {
					t.Errorf("valid preset discarded: %+v", got)
				}
			} else {
				want := config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.149.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9", Originator: "codex_cli_rs"}
				if got != want {
					t.Errorf("invalid preset not atomically reset: %+v", got)
				}
			}
		})
	}
}

// The reference validates learned observations separately from explicit presets.
// An old version is upgraded later; unusual platform text must not discard the
// caller's configured product bundle before that upgrade.
func TestCodexStaticProfileDoesNotApplyLearningPlausibility(t *testing.T) {
	for _, tc := range []struct{ name, ua, version string }{
		{"ancient_ua_high_header", "codex_cli_rs/0.80.0 (Windows 10.0; x86_64)", "0.300.0"},
		{"unusual_windows", "codex_cli_rs/0.200.0 (Windows 15.7.2; x86_64)", "0.300.0"},
		{"old_windows", "codex_cli_rs/0.200.0 (Windows NT 5.1)", ""},
		{"header_only_old", "", "0.80.0"},
		{"header_only_prerelease", "", "0.99.0-alpha.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := config.CodexHeaderDefaults{UserAgent: tc.ua, Originator: "codex_cli_rs", Version: tc.version, BetaFeatures: "sentinel"}
			expected := input
			if expected.UserAgent == "" {
				expected.UserAgent = "codex_cli_rs/" + tc.version + " (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"
			}
			if got := ResolveCodexStaticClientProfile(input); got != expected {
				t.Fatalf("explicit bundle changed: got %+v, want %+v", got, expected)
			}
		})
	}
}

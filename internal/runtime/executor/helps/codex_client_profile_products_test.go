package helps

import (
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Expected products and literal output templates are independent of the parser.
// Exercise the complete profile chain so validating the input alone cannot hide
// a cross-product default or a destructive version replacement.
func TestCodexClientProfileProductsSurviveCompletionAndUpgrade(t *testing.T) {
	products := []struct{ ua, origin string }{
		{"codex_cli_rs", "codex_cli_rs"}, {"codex_exec", "codex_exec"},
		{"codex_sdk_ts", "codex_sdk_ts"}, {"codex_vscode", "codex_vscode"},
		{"codex_app", "codex_app"}, {"codex_tui", "codex-tui"},
		{"codex-tui", "codex-tui"}, {"codex_chatgpt_desktop", "codex_chatgpt_desktop"},
		{"codex_atlas", "codex_atlas"}, {"Codex Desktop", "Codex Desktop"},
		{"codex-cli", "codex_cli_rs"}, {"CODEX_EXEC", "codex_exec"},
	}
	for _, product := range products {
		for _, partial := range []bool{false, true} {
			for _, version := range []string{"", "0.100.0", "9.8.7"} {
				for _, ws := range []bool{false, true} {
					t.Run(product.ua+"/"+version+"/"+map[bool]string{true: "partial", false: "complete"}[partial]+"/"+map[bool]string{true: "ws", false: "http"}[ws], func(t *testing.T) {
						tail := " (Mac OS 26.3.1; arm64) review"
						defaults := config.CodexHeaderDefaults{UserAgent: product.ua + "/0.100.0" + tail, Version: version, Originator: product.origin, BetaFeatures: "test-feature"}
						if partial {
							defaults.Originator = ""
						}
						ctx, err := WithCodexClientProfile(t.Context(), defaults, CodexClientVersionSnapshot{official: "0.210.0", minimums: map[string]string{"high": "0.888.0"}})
						if err != nil {
							t.Fatal(err)
						}
						wantVersion, wantUA := "0.888.0", product.ua+"/0.888.0"+tail
						if ws {
							wantVersion, wantUA = "0.210.0", ""
						}
						if version == "9.8.7" {
							wantVersion = version
							if !ws {
								wantUA = defaults.UserAgent
							}
						}
						h := http.Header{"Session_id": {"original-session"}, "User-Agent": {"late-auth-override"}, "Originator": {"wrong-late-model-product"}}
						for range 2 {
							if errApply := ApplyCodexClientProfileHeaders(ctx, h, "high", ws); errApply != nil {
								t.Fatal(errApply)
							}
							if h.Get("User-Agent") != wantUA || h.Get("Originator") != product.origin || h.Get("Version") != wantVersion || h.Get("X-Codex-Beta-Features") != "test-feature" || h.Get("Session_id") != "original-session" {
								t.Fatalf("final bundle = %v; want UA=%q origin=%q version=%q", h, wantUA, product.origin, wantVersion)
							}
						}
					})
				}
			}
		}
	}
}

func TestCodexClientProfileOriginOnlyAndDesktopCarrier(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		input                     config.CodexHeaderDefaults
		ua, origin, version, beta string
	}{
		{"exec", config.CodexHeaderDefaults{Originator: "codex_exec"}, "codex_exec/0.210.0", "codex_exec", "0.210.0", ""},
		{"desktop", config.CodexHeaderDefaults{Originator: "Codex Desktop", Version: "0.300.0"}, "Codex Desktop/0.300.0", "Codex Desktop", "0.300.0", ""},
		{"desktop_alias", config.CodexHeaderDefaults{Originator: "CODEX_DESKTOP"}, "Codex Desktop/0.210.0", "CODEX_DESKTOP", "0.210.0", ""},
		{"tui_alias", config.CodexHeaderDefaults{Originator: "codex_tui"}, "codex-tui/0.210.0", "codex_tui", "0.210.0", ""},
		{"only_version_beta", config.CodexHeaderDefaults{Version: "0.300.0", BetaFeatures: "feature"}, "codex_cli_rs/0.300.0 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9", "codex_cli_rs", "0.300.0", "feature"},
		{"marker_only", config.CodexHeaderDefaults{UserAgent: "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2"}, "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2", "Codex Desktop", "0.210.0", ""},
		{"prerelease_and_build", config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0-alpha.1+build.5 (Linux) review"}, "codex_exec/0.210.0-alpha.1+build.5 (Linux) review", "codex_exec", "0.210.0", ""},
		{"version_suffix", config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0+build.5 (Linux) review"}, "codex_exec/0.210.0+build.5 (Linux) review", "codex_exec", "0.210.0", ""},
		{"high_ua_without_version", config.CodexHeaderDefaults{UserAgent: "codex_exec/9.8.7 review"}, "codex_exec/9.8.7 review", "codex_exec", "", ""},
		{"unknown_version", config.CodexHeaderDefaults{Originator: "codex_exec", Version: "newest"}, "codex_exec/0.210.0", "codex_exec", "0.210.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, err := WithCodexClientProfile(t.Context(), tc.input, CodexClientVersionSnapshot{official: "0.210.0"})
			if err != nil {
				t.Fatal(err)
			}
			h := http.Header{"Session_id": {"keep"}}
			if errApply := ApplyCodexClientProfileHeaders(ctx, h, "model", false); errApply != nil {
				t.Fatal(errApply)
			}
			if h.Get("User-Agent") != tc.ua || h.Get("Originator") != tc.origin || h.Get("Version") != tc.version || h.Get("X-Codex-Beta-Features") != tc.beta {
				t.Fatalf("final bundle = %v; want UA=%q origin=%q version=%q beta=%q", h, tc.ua, tc.origin, tc.version, tc.beta)
			}
		})
	}
}

func TestCodexClientProfileAmbiguousInputFallsBackAsWhole(t *testing.T) {
	for _, tc := range []struct{ ua, origin string }{
		{"codex_exec/0.100.0", "codex_cli_rs"},
		{"codex_cli_rs/0.100.0", "codex_future"}, {"", "codex_future"},
		{"Codex Desktop/test", "Codex Desktop"},
		{"codex_exec/0.100.0 codex_cli_rs/0.200.0", "codex_exec"},
		{"codex_exec/0.100.0 codex_exec/0.100.0", "codex_exec"},
		{"codex_exec/0.100.0 (Codex Desktop; 26.0)", "codex_exec"},
		{"prefix_codex_exec/0.100.0", "codex_exec"},
		{"codex_exec/0.100.0\r\nInjected: invalid", "codex_exec"},
	} {
		t.Run(tc.ua+"/"+tc.origin, func(t *testing.T) {
			ctx, err := WithCodexClientProfile(t.Context(), config.CodexHeaderDefaults{UserAgent: tc.ua, Originator: tc.origin, Version: "9.8.7", BetaFeatures: "wrong-bundle"}, CodexClientVersionSnapshot{official: "0.210.0"})
			if err != nil {
				t.Fatal(err)
			}
			h := http.Header{"Session_id": {"keep"}}
			if errApply := ApplyCodexClientProfileHeaders(ctx, h, "", false); errApply != nil {
				t.Fatal(errApply)
			}
			if h.Get("User-Agent") != "codex_cli_rs/0.210.0 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9" || h.Get("Originator") != "codex_cli_rs" || h.Get("Version") != "0.210.0" || h.Get("X-Codex-Beta-Features") != "" {
				t.Fatalf("fallback mixed bundles: %v", h)
			}
		})
	}
}

func TestCodexClientProfileSnapshotDoesNotReadChangedConfiguration(t *testing.T) {
	defaults := config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0 review"}
	old, err := WithCodexClientProfile(t.Context(), defaults, CodexClientVersionSnapshot{official: "0.210.0"})
	if err != nil {
		t.Fatal(err)
	}
	defaults.UserAgent = "codex_sdk_ts/0.100.0 changed"
	fresh, err := WithCodexClientProfile(t.Context(), defaults, CodexClientVersionSnapshot{official: "0.210.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, want string }{{"old", "codex_exec/0.210.0 review"}, {"fresh", "codex_sdk_ts/0.210.0 changed"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := old
			if tc.name == "fresh" {
				ctx = fresh
			}
			for range 10 {
				h := http.Header{"Session_id": {"keep"}}
				if errApply := ApplyCodexClientProfileHeaders(ctx, h, "", false); errApply != nil {
					t.Fatal(errApply)
				}
				if h.Get("User-Agent") != tc.want || !strings.HasPrefix(tc.want, h.Get("Originator")+"/") {
					t.Fatalf("mixed snapshot: %v", h)
				}
			}
		})
	}
}

func TestCodexClientProfileMalformedSourceCannotBreakProduct(t *testing.T) {
	ctx, err := WithCodexClientProfile(t.Context(), config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0 review"}, CodexClientVersionSnapshot{official: "1..2", minimums: map[string]string{"high": "."}})
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Session_id": {"keep"}}
	if errApply := ApplyCodexClientProfileHeaders(ctx, headers, "high", false); errApply != nil {
		t.Fatal(errApply)
	}
	if headers.Get("User-Agent") != "codex_exec/0.159.1 review" || headers.Get("Originator") != "codex_exec" || headers.Get("Version") != "0.159.1" {
		t.Fatalf("malformed source corrupted bundle: %v", headers)
	}
}

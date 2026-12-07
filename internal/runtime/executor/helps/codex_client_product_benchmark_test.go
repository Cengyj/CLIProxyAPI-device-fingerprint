package helps

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// Each iteration includes profile completion, version-source selection and final
// header application. Fresh inputs keep parsing work inside the measured chain;
// an existing session excludes unrelated random generation from this component.
func BenchmarkCodexClientProductPreparation(b *testing.B) {
	oldLevel, oldOut := log.GetLevel(), log.StandardLogger().Out
	log.SetLevel(log.InfoLevel)
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetLevel(oldLevel); log.SetOutput(oldOut) })
	source := CodexClientVersionSnapshot{official: "0.210.0", minimums: map[string]string{"higher": "0.888.0"}}
	for _, tc := range []struct {
		name, model string
		defaults    config.CodexHeaderDefaults
		websocket   bool
	}{
		{name: "BuiltinHTTP"},
		{name: "BuiltinWS", websocket: true},
		{name: "CLIUpgrade", defaults: config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.100.0 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9", Originator: "codex_cli_rs"}},
		{name: "ExecSuffixUpgrade", model: "higher", defaults: config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0-alpha.1+build.5 (Linux; x86_64) custom"}},
		{name: "VSCodeSufficient", defaults: config.CodexHeaderDefaults{UserAgent: "codex_vscode/9.8.7 (Mac OS; arm64) custom"}},
		{name: "VersionWins", defaults: config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.100.0", Version: "9.8.7"}},
		{name: "VersionForcesUpgrade", defaults: config.CodexHeaderDefaults{UserAgent: "codex_exec/9.8.7 custom", Version: "0.100.0"}},
		{name: "OriginOnly", defaults: config.CodexHeaderDefaults{Originator: "codex_exec"}},
		{name: "AliasOriginOnly", defaults: config.CodexHeaderDefaults{Originator: "codex_tui", Version: "0.100.0"}},
		{name: "DesktopBrowser", defaults: config.CodexHeaderDefaults{UserAgent: "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2"}},
		{name: "DesktopBrowserWS", websocket: true, defaults: config.CodexHeaderDefaults{UserAgent: "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2"}},
		{name: "DesktopToken", defaults: config.CodexHeaderDefaults{UserAgent: "CoDeX DeSkToP/0.100.0+build.5 (Mac OS; arm64) custom"}},
		{name: "ConflictingProducts", defaults: config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0 custom", Originator: "codex_cli_rs", Version: "9.8.7"}},
		{name: "MultipleMarkers", defaults: config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0 codex_vscode/0.200.0"}},
		{name: "MalformedVersion", defaults: config.CodexHeaderDefaults{UserAgent: "codex_exec/1..2 custom"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ctx, err := WithCodexClientProfile(context.Background(), tc.defaults, source)
				if err != nil {
					b.Fatal(err)
				}
				headers := http.Header{"Session_id": {"existing-session"}, "User-Agent": {"late-auth-default"}, "Originator": {"late-model-default"}}
				if err := ApplyCodexClientProfileHeaders(ctx, headers, tc.model, tc.websocket); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Standalone version projection also needs to work without a prepared profile.
func BenchmarkCodexClientVersionProjection(b *testing.B) {
	for _, tc := range []struct{ name, agent, version string }{
		{"CLIUpgrade", "codex_cli_rs/0.100.0 (Mac OS; arm64) custom", ""},
		{"ExecSuffixUpgrade", "codex_exec/0.100.0-alpha.1+build.5 (Linux) custom", ""},
		{"VersionSufficient", "codex_vscode/0.100.0", "9.8.7"},
		{"VersionForcesUpgrade", "codex_exec/9.8.7", "0.100.0"},
		{"DesktopBrowser", "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2", ""},
		{"AmbiguousProducts", "codex_exec/0.100.0 codex_cli_rs/0.100.0", ""},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				headers := http.Header{"User-Agent": {tc.agent}}
				if tc.version != "" {
					headers.Set("Version", tc.version)
				}
				ApplyCodexClientVersionHeaders(headers, "0.210.0", false)
			}
		})
	}
}

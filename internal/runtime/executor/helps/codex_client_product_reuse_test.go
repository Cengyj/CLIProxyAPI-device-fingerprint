package helps

import (
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Model changes and encoding resends share one immutable profile, but each
// outgoing UA must be constructed from its own current numeric span.
func TestCodexClientProductPreparationModelAndTransportBoundaries(t *testing.T) {
	const original = "codex_vscode/0.100.0-alpha.1+build.5 (Linux; x86_64) custom"
	ctx, err := WithCodexClientProfile(t.Context(), config.CodexHeaderDefaults{UserAgent: original}, CodexClientVersionSnapshot{
		official: "0.210.0", minimums: map[string]string{"higher": "12.345.678"},
	})
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Session_id": {"existing-session"}}
	for _, tc := range []struct {
		name, model, wantUA, wantVersion string
		websocket                        bool
	}{
		{"initial", "", "codex_vscode/0.210.0-alpha.1+build.5 (Linux; x86_64) custom", "0.210.0", false},
		{"longer_model_version", "higher", "codex_vscode/12.345.678-alpha.1+build.5 (Linux; x86_64) custom", "12.345.678", false},
		{"websocket_has_no_model_floor", "higher", "", "0.210.0", true},
		{"rebuild_original_span", "", "codex_vscode/0.210.0-alpha.1+build.5 (Linux; x86_64) custom", "0.210.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Simulate a late model/auth header writer and a previous encoded send.
			headers.Set("User-Agent", "Codex Desktop/99.888.7777 previous")
			headers.Set("Originator", "Codex Desktop")
			headers.Set("Version", "99.888.7777")
			for range 2 {
				if err := ApplyCodexClientProfileHeaders(ctx, headers, tc.model, tc.websocket); err != nil {
					t.Fatal(err)
				}
				if headers.Get("User-Agent") != tc.wantUA || headers.Get("Version") != tc.wantVersion || headers.Get("Originator") != "codex_vscode" || headers.Get("Session_id") != "existing-session" {
					t.Fatalf("product from wrong preparation: %v", headers)
				}
			}
		})
	}
}

func TestCodexClientProductSnapshotChangesKeepOldPreparation(t *testing.T) {
	source := &CodexClientVersionSource{}
	source.snapshot.Store(&CodexClientVersionSnapshot{official: "0.210.0"})
	defaults := config.CodexHeaderDefaults{UserAgent: "codex_exec/0.100.0 old-platform"}
	old, err := WithCodexClientProfile(t.Context(), defaults, source.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	source.snapshot.Store(&CodexClientVersionSnapshot{official: "12.345.678"})
	defaults.UserAgent = "Codex Desktop/0.100.0+build.5 new-platform"
	fresh, err := WithCodexClientProfile(t.Context(), defaults, source.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range []bool{false, true} {
		t.Run(map[bool]string{false: "captured", true: "updated"}[current], func(t *testing.T) {
			t.Parallel()
			ctx, wantUA, wantOrigin := old, "codex_exec/0.210.0 old-platform", "codex_exec"
			if current {
				ctx, wantUA, wantOrigin = fresh, "Codex Desktop/12.345.678+build.5 new-platform", "Codex Desktop"
			}
			for range 10 {
				headers := http.Header{"Session_id": {"existing-session"}}
				if err := ApplyCodexClientProfileHeaders(ctx, headers, "", false); err != nil {
					t.Fatal(err)
				}
				if headers.Get("User-Agent") != wantUA || headers.Get("Originator") != wantOrigin {
					t.Fatalf("configuration and version-source snapshots mixed: %v", headers)
				}
			}
		})
	}
}

// A caller without a profile can reuse its header map after changing product
// strings. Neither the old product classification nor the old span may survive.
func TestCodexClientVersionProjectionReanalyzesChangedAgent(t *testing.T) {
	headers := make(http.Header)
	for _, tc := range []struct{ name, agent, required, want string }{
		{"cli", "codex_cli_rs/0.100.0 custom", "0.210.0", "codex_cli_rs/0.210.0 custom"},
		{"longer", "codex_exec/0.1.0-alpha.1+build.5 (Linux) custom", "12.345.678", "codex_exec/12.345.678-alpha.1+build.5 (Linux) custom"},
		{"browser", "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2", "0.210.0", "Mozilla/5.0 (Codex Desktop; 26.0) AppleWebKit/1.2"},
		{"invalid_after_browser", "other-client/1.2.3", "0.210.0", "codex_cli_rs/0.210.0"},
		{"ambiguous", "codex_exec/0.100.0 codex_cli_rs/0.200.0", "0.210.0", "codex_cli_rs/0.210.0"},
		{"shorter_prefix", "codex-tui/0.1.0 suffix", "0.210.0", "codex-tui/0.210.0 suffix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers.Set("User-Agent", tc.agent)
			headers.Del("Version")
			ApplyCodexClientVersionHeaders(headers, tc.required, false)
			if headers.Get("User-Agent") != tc.want || headers.Get("Version") != tc.required {
				t.Fatalf("agent analysis survived a changed input: %v", headers)
			}
		})
	}
}

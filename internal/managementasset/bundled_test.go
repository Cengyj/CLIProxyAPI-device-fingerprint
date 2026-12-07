package managementasset

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestBundledPanelSelectionAndUpdateBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, repository, static string
		bundled                  bool
	}{
		{"default", "", "", true},
		{"explicit default", config.DefaultPanelGitHubRepository + "/", "", true},
		{"custom repository", "https://github.com/example/custom-panel", "", false},
		{"custom directory", "", "/custom/static", false},
		{"custom file", "", "/custom/management.html", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MANAGEMENT_STATIC_PATH", tc.static)
			cfg := &config.Config{RemoteManagement: config.RemoteManagement{PanelGitHubRepository: tc.repository}}
			if UsesBundledPanel(cfg) != tc.bundled {
				t.Fatal("panel selection did not preserve configured source")
			}
			_, skipped := autoUpdateSkipReason(cfg)
			if skipped != tc.bundled {
				t.Fatal("default bundle must not be replaced by the external updater")
			}
		})
	}
	if UsesBundledPanel(nil) {
		t.Fatal("missing config cannot select a panel")
	}
}

func TestBundledPanelIncludesDeviceManagement(t *testing.T) {
	body, etag := BundledPanel()
	for _, marker := range []string{"identity-convergence", "codexConvergenceMode", "codex_convergence", "v1.29.5-device"} {
		if !strings.Contains(string(body), marker) {
			t.Fatalf("rebuild the panel from web/management: missing %q", marker)
		}
	}
	if len(etag) != 66 || etag[0] != '"' || etag[65] != '"' {
		t.Fatalf("invalid asset ETag %q", etag)
	}
}

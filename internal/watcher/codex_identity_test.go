package watcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexIdentityReloadKeepsLastValidMode(t *testing.T) {
	dir := t.TempDir()
	w := &Watcher{configPath: filepath.Join(t.TempDir(), "config.yaml"), authDir: dir, mirroredAuthDir: dir}
	for _, tc := range []struct {
		section string
		valid   bool
		mode    config.CodexConvergenceMode
		pin     config.CodexInstallationID
	}{
		{"{mode: device, installation-id: first}", true, config.CodexConvergenceDevice, "first"},
		{"{mode: invalid, installation-id: second}", false, config.CodexConvergenceDevice, "first"},
		{"{mode: off, installation-id: []}", false, config.CodexConvergenceDevice, "first"},
		{"{mode: device, installation-id: ' second '}", true, config.CodexConvergenceDevice, "second"},
		{"{mode: off}", true, config.CodexConvergenceOff, ""},
		{"{installation-id: pinned}", true, "", "pinned"},
		{"", true, "", ""},
	} {
		data := "oauth:\n  providers:\n    codex: {}\n"
		if tc.section != "" {
			data = "oauth:\n  providers:\n    codex:\n      identity-convergence: " + tc.section + "\n"
		}
		if err := os.WriteFile(w.configPath, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		want := config.CodexIdentityConvergenceConfig{Mode: tc.mode, InstallationID: tc.pin}
		if w.reloadConfig() != tc.valid || w.config == nil || w.config.Codex.IdentityConvergence != want {
			t.Fatalf("unexpected reload for %s", tc.section)
		}
	}
}

package watcher

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentityInvalidModeHotReloadKeepsSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "config.yaml")
	var snapshots []*config.Config
	w := &Watcher{configPath: path, authDir: dir, reloadCallback: func(cfg *config.Config) { snapshots = append(snapshots, cfg.CloneForRuntime()) }}
	w.SetConfig(&config.Config{AuthDir: dir})
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{"device", true}, {"session", false}, {" FULL ", false}, {"off", true}, {"device", true},
	} {
		source := []byte("config-version: 8\nserver: {port: 8317, server-id: 11111111-1111-4111-8111-111111111111}\noauth:\n  auth-dir: " + dir + "\n  providers:\n    codex:\n      identity-convergence: {mode: '" + tc.value + "', installation-id: preserved-device}\n")
		if err := os.WriteFile(path, source, 0o600); err != nil {
			t.Fatal(err)
		}
		count := len(snapshots)
		previousMode := w.config.Codex.IdentityConvergence.Mode
		w.ReloadConfigIfChanged()
		stored, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(stored, source) {
			t.Fatalf("reload rewrote source configuration: %v", err)
		}
		if !tc.valid {
			if len(snapshots) != count || w.config.Codex.IdentityConvergence.Mode != previousMode {
				t.Fatalf("invalid mode %q replaced the active snapshot", tc.value)
			}
			continue
		}
		want := config.CodexConvergenceMode(tc.value)
		if len(snapshots) != count+1 || snapshots[count].Codex.IdentityConvergence.Mode != want || w.config.Codex.IdentityConvergence.Mode != want {
			t.Fatalf("hot reload %q did not publish mode %s", tc.value, want)
		}
		if snapshots[count].Codex.IdentityConvergence.InstallationID != "preserved-device" || snapshots[count].ForAPIKey().Codex.IdentityConvergence.Mode != "" {
			t.Fatal("mode reload changed the installation identity or API-key scope")
		}
		if snapshots[count].SourceHash != config.ComputeSourceHash(stored) {
			t.Fatal("reload did not bind the persisted snapshot")
		}
		w.ReloadConfigIfChanged()
		if len(snapshots) != count+1 {
			t.Fatal("unchanged policy was published twice")
		}
	}
	if len(snapshots) != 3 || snapshots[0].Codex.IdentityConvergence.Mode != config.CodexConvergenceDevice || snapshots[1].Codex.IdentityConvergence.Mode != config.CodexConvergenceOff {
		t.Fatal("later mode reload mutated an earlier in-flight snapshot")
	}
}

func TestCodexIdentityInvalidCredentialPolicyWatcherReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "account.json")
	w, err := NewWatcher("", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Stop(); err != nil {
			t.Error(err)
		}
	})
	cfg := &config.Config{AuthDir: dir}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	w.SetConfig(cfg)
	var first *coreauth.Auth
	for _, value := range []string{"session", " FULL "} {
		raw := []byte(`{"type":"codex","account_id":"account-a","chatgpt_user_id":"user-a","access_token":"synthetic","codex_convergence_mode":"` + value + `"}`)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		w.addOrUpdateClient(path)
		w.clientsMutex.RLock()
		items := w.fileAuthsByPath[w.normalizeAuthPath(path)]
		var current *coreauth.Auth
		for id := range items {
			current = w.currentAuths[id].Clone()
		}
		w.clientsMutex.RUnlock()
		if len(items) != 1 || current == nil || current.Metadata[config.CodexConvergenceMetadataKey] != value {
			t.Fatal("watcher changed the stored credential policy")
		}
		if mode, source := coreauth.CodexConvergencePolicy(w.config, current, false); mode != config.CodexConvergenceOff || source != "invalid_credential_policy" {
			t.Fatal("invalid credential policy enabled convergence")
		}
		if first != nil && (current.ID != first.ID || current.Index != first.Index || current.Metadata["account_id"] != first.Metadata["account_id"]) {
			t.Fatal("policy reload changed internal ownership or account identity")
		}
		first = current
		stored, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(stored, raw) || !current.FileSnapshotMatchesDisk() {
			t.Fatal("watcher loading rewrote the source or invalidated its snapshot binding")
		}
	}
}

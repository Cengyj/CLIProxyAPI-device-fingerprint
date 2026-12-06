package watcher

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexIdentityInstallationWatcherSnapshots(t *testing.T) {
	authDir := t.TempDir()
	path := filepath.Join(t.TempDir(), "config.yaml")
	write := func(mode config.CodexConvergenceMode, installation string) []byte {
		t.Helper()
		fields := ""
		if mode != "" {
			fields = "mode: " + string(mode)
		}
		if installation != "" {
			if fields != "" {
				fields += ", "
			}
			fields += "installation-id: " + installation
		}
		raw := []byte(fmt.Sprintf("config-version: 8\nserver: {port: 8317, server-id: e8bd1fce-3d81-4e40-9589-17b8709159eb}\noauth:\n  auth-dir: %q\n  providers:\n    codex:\n      identity-convergence: {%s}\n", filepath.ToSlash(authDir), fields))
		if errWrite := os.WriteFile(path, raw, 0o600); errWrite != nil {
			t.Fatal(errWrite)
		}
		return raw
	}
	initialRaw := write(config.CodexConvergenceOff, "'  pinned-device-A  '")
	initial, errLoad := config.LoadConfig(path)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	var published []*config.Config
	w := &Watcher{
		configPath: path,
		authDir:    authDir,
		reloadCallback: func(cfg *config.Config) {
			published = append(published, cfg.CloneForRuntime())
		},
	}
	w.SetConfig(initial)
	initial.Codex.IdentityConvergence.InstallationID = "mutated-input-copy"
	delete(initial.OAuthOnlyFields, "codex.identity-convergence.installation-id")
	assertSnapshot := func(wantMode config.CodexConvergenceMode, wantInstallation string, wantScope bool, wantHash string) {
		t.Helper()
		w.clientsMutex.RLock()
		runtime := w.config.CloneForRuntime()
		encoded := bytes.Clone(w.oldConfigYaml)
		lastHash := w.lastConfigHash
		w.clientsMutex.RUnlock()
		decoded, errParse := config.ParseConfigBytes(encoded)
		if errParse != nil {
			t.Fatal(errParse)
		}
		for name, value := range map[string]*config.Config{"runtime": runtime, "old_yaml": decoded} {
			if value.Codex.IdentityConvergence.Mode != wantMode || string(value.Codex.IdentityConvergence.InstallationID) != wantInstallation || value.OAuthOnlyFields["codex.identity-convergence.installation-id"] != wantScope {
				t.Fatalf("%s lost pinned identity or OAuth scope: policy=%+v scopes=%v", name, value.Codex.IdentityConvergence, value.OAuthOnlyFields)
			}
			if api := value.ForAPIKey(); api.Codex.IdentityConvergence.InstallationID != "" || api.Codex.IdentityConvergence.Mode != "" {
				t.Fatalf("%s leaked pinned identity into API-key configuration", name)
			}
		}
		if lastHash != wantHash {
			t.Fatalf("watcher applied hash=%q, want %q", lastHash, wantHash)
		}
	}
	assertSnapshot(config.CodexConvergenceOff, "pinned-device-A", true, "")
	w.ReloadConfigIfChanged()
	if len(published) != 1 || published[0].Codex.IdentityConvergence.InstallationID != "pinned-device-A" || published[0].SourceHash != config.ComputeSourceHash(initialRaw) {
		t.Fatal("initial file load lost the pinned identity or source version")
	}
	first := published[0]
	assertSnapshot(config.CodexConvergenceOff, "pinned-device-A", true, config.ComputeSourceHash(initialRaw))
	nextRaw := write(config.CodexConvergenceDevice, "'pinned-device-B'")
	w.ReloadConfigIfChanged()
	assertSnapshot(config.CodexConvergenceDevice, "pinned-device-B", true, config.ComputeSourceHash(nextRaw))
	if len(published) != 2 || published[1].Codex.IdentityConvergence.InstallationID != "pinned-device-B" || first.Codex.IdentityConvergence.InstallationID != "pinned-device-A" || first.Codex.IdentityConvergence.Mode != config.CodexConvergenceOff {
		t.Fatal("identity reload was lost or mutated an earlier published snapshot")
	}
	for _, invalid := range []string{"true", "123", "[device]", "{value: device}", "'first', installation-id: 'second'"} {
		write(config.CodexConvergenceDevice, invalid)
		w.ReloadConfigIfChanged()
		assertSnapshot(config.CodexConvergenceDevice, "pinned-device-B", true, config.ComputeSourceHash(nextRaw))
		if len(published) != 2 {
			t.Fatalf("invalid installation-id %s published a new snapshot", invalid)
		}
	}
	for _, change := range []struct {
		mode              config.CodexConvergenceMode
		raw, installation string
		present           bool
	}{
		{mode: config.CodexConvergenceDevice, raw: "null", present: true},
		{mode: config.CodexConvergenceDevice},
		{mode: config.CodexConvergenceOff, raw: "'pinned-off-device'", installation: "pinned-off-device", present: true},
		{raw: "'pinned-without-mode'", installation: "pinned-without-mode", present: true},
	} {
		raw := write(change.mode, change.raw)
		before := len(published)
		w.ReloadConfigIfChanged()
		assertSnapshot(change.mode, change.installation, change.present, config.ComputeSourceHash(raw))
		if len(published) != before+1 || published[before].Codex.IdentityConvergence.Mode != change.mode || string(published[before].Codex.IdentityConvergence.InstallationID) != change.installation || published[before].SourceHash != config.ComputeSourceHash(raw) {
			t.Fatalf("valid pinned identity change was not published: %+v", change)
		}
		w.ReloadConfigIfChanged()
		if len(published) != before+1 {
			t.Fatal("unchanged pinned identity reloaded more than once")
		}
	}
}

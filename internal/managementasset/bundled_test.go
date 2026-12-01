package managementasset

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestBundledManagementSelection(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.html")
	if err := os.WriteFile(bundle, []byte("bundled"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WRITABLE_PATH", "")
	t.Setenv("writable_path", "")
	configPath := filepath.Join(dir, "config.yaml")
	for _, tc := range []struct {
		name, repository, static, bundle string
		wantBundle                       bool
	}{
		{"empty repository", "", "", bundle, true},
		{"default repository", config.DefaultPanelGitHubRepository, "", bundle, true},
		{"default normalized", "https://github.com/ROUTER-FOR-ME/Cli-Proxy-API-Management-Center.git/", " ", bundle, true},
		{"default API", defaultManagementReleaseURL + "/", "", bundle, true},
		{"default API repository", "https://api.github.com/repos/router-for-me/Cli-Proxy-API-Management-Center", "", bundle, true},
		{"custom repository", "https://github.com/example/custom", "", bundle, false},
		{"invalid explicit repository", "custom", "", bundle, false},
		{"explicit version path", config.DefaultPanelGitHubRepository + "/releases/tag/custom", "", bundle, false},
		{"explicit query", config.DefaultPanelGitHubRepository + "?source=custom", "", bundle, false},
		{"explicit static directory", "", filepath.Join(dir, "static-override"), bundle, false},
		{"explicit static file", "", filepath.Join(dir, "override", "management.html"), bundle, false},
		{"missing bundle", "", "", filepath.Join(dir, "absent.html"), false},
		{"bundle directory", "", "", dir, false},
		{"unset bundle", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MANAGEMENT_STATIC_PATH", tc.static)
			t.Setenv("MANAGEMENT_BUNDLED_PATH", tc.bundle)
			legacy := FilePath(configPath)
			want := legacy
			if tc.wantBundle {
				want = bundle
			}
			if got := ServingFilePath(configPath, tc.repository); got != want {
				t.Fatalf("serving path = %q, want %q", got, want)
			}
			cfg := &config.Config{RemoteManagement: config.RemoteManagement{PanelGitHubRepository: tc.repository}}
			if reason, skip := autoUpdateSkipReason(cfg); skip != tc.wantBundle {
				t.Fatalf("updater skip = %t (%s), bundle selected = %t", skip, reason, tc.wantBundle)
			}
			if got := FilePath(configPath); got != legacy {
				t.Fatal("bundle changed writable cache path")
			}
		})
	}
}

func TestBundledManagementUpdaterPreservesCachedAndBundledFiles(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.html")
	staticDir := filepath.Join(dir, "static")
	if err := os.MkdirAll(staticDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(staticDir, ManagementFileName)
	for path, contents := range map[string]string{bundle: "bundled", cache: "old cached official"} {
		if err := os.WriteFile(path, []byte(contents), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MANAGEMENT_STATIC_PATH", "")
	t.Setenv("MANAGEMENT_BUNDLED_PATH", bundle)
	t.Setenv("WRITABLE_PATH", "")
	t.Setenv("writable_path", "")
	previous := currentConfigPtr.Load()
	t.Cleanup(func() { SetCurrentConfig(previous) })
	SetCurrentConfig(&config.Config{})
	previousPath, _ := schedulerConfigPath.Load().(string)
	schedulerConfigPath.Store(filepath.Join(dir, "config.yaml"))
	t.Cleanup(func() { schedulerConfigPath.Store(previousPath) })
	// A canceled context still runs the initial update decision. A bundled
	// asset must skip it without even advancing the network throttle clock.
	lastUpdateCheckMu.Lock()
	previousCheck := lastUpdateCheckTime
	lastUpdateCheckTime = time.Time{}
	lastUpdateCheckMu.Unlock()
	t.Cleanup(func() {
		lastUpdateCheckMu.Lock()
		lastUpdateCheckTime = previousCheck
		lastUpdateCheckMu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runAutoUpdater(ctx)
	lastUpdateCheckMu.Lock()
	after := lastUpdateCheckTime
	lastUpdateCheckMu.Unlock()
	if !after.IsZero() {
		t.Fatal("bundled panel attempted remote synchronization")
	}
	if got := ServingFilePath(filepath.Join(dir, "config.yaml"), ""); got != bundle {
		t.Fatal("old static file hid bundled panel")
	}
	for path, contents := range map[string]string{bundle: "bundled", cache: "old cached official"} {
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != contents {
			t.Fatalf("panel changed: %s, %v", path, err)
		}
	}
	for _, tc := range []struct {
		cfg    config.Config
		reason string
	}{
		{config.Config{Home: config.HomeConfig{Enabled: true}}, "cluster mode enabled"},
		{config.Config{RemoteManagement: config.RemoteManagement{DisableControlPanel: true}}, "control panel disabled"},
	} {
		if reason, skip := autoUpdateSkipReason(&tc.cfg); !skip || reason != tc.reason {
			t.Fatalf("highest priority skip = %q, %t", reason, skip)
		}
	}
}

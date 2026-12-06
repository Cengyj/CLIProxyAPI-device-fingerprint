package watcher

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentityAuthFileWatchScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global config.CodexConvergenceMode
		change func(*coreauth.Auth)
		want   bool
	}{
		{name: "default_off"},
		{name: "global_device", global: config.CodexConvergenceDevice, want: true},
		{name: "credential_device", change: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = " DEVICE " }, want: true},
		{name: "explicit_off", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }},
		{name: "null_inherits", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = nil }, want: true},
		{name: "invalid_value", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "wrong" }},
		{name: "invalid_type", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = true }},
		{name: "api_key", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Attributes["api_key"] = "test-key" }},
		{name: "api_key_kind", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Metadata["auth_kind"] = "api_key" }},
		{name: "other_provider", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { a.Provider = "claude" }},
		{name: "siwc_only", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
			delete(a.Metadata, "access_token")
		}},
		{name: "siwc_dual_grant", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
		}, want: true},
		{name: "siwc_outer_renewable", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			delete(a.Metadata, "access_token")
			a.Metadata["refresh_token"] = "outer-refresh"
		}, want: true},
		{name: "nested_without_switch", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) {
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
		}, want: true},
		{name: "virtual_plugin", global: config.CodexConvergenceDevice, change: func(a *coreauth.Auth) { coreauth.MarkPluginVirtualAuth(a, "virtual.json", 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &coreauth.Auth{Provider: "codex", Attributes: map[string]string{}, Metadata: map[string]any{"access_token": "test-outer"}}
			if tc.change != nil {
				tc.change(a)
			}
			cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: tc.global}}}
			if got := needsCodexAuthFileWatch(cfg, []*coreauth.Auth{nil, a}); got != tc.want {
				t.Fatalf("watch required = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexIdentityAuthFileReadFollowsWatchRegistration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "account.json")
	if errWrite := os.WriteFile(path, []byte(`{"account_id":"old"}`), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	want := []byte(`{"account_id":"new"}`)
	data, errRead := readAuthFileAfterWatch(path, func(gotPath string) error {
		if gotPath != path {
			t.Fatalf("watch path = %q, want %q", gotPath, path)
		}
		return os.WriteFile(path, want, 0o600)
	})
	if errRead != nil || !bytes.Equal(data, want) {
		t.Fatalf("read after registration = %q, %v", data, errRead)
	}
	failure := errors.New("registration failed")
	if data, errRead := readAuthFileAfterWatch(path, func(string) error { return failure }); data != nil || !errors.Is(errRead, failure) {
		t.Fatalf("failed registration must not return a publishable snapshot: %q, %v", data, errRead)
	}
}

func TestCodexIdentityAuthFileWatchLifecycle(t *testing.T) {
	if !usesKqueueAuthFileWatch() {
		t.Skip("explicit file watches protect the kqueue backend")
	}
	root := t.TempDir()
	authDir := filepath.Join(root, "auth")
	nextDir := filepath.Join(root, "next")
	for _, dir := range []string{authDir, nextDir} {
		if errMkdir := os.Mkdir(dir, 0o700); errMkdir != nil {
			t.Fatal(errMkdir)
		}
	}
	configPath := filepath.Join(root, "config.yaml")
	if errWrite := os.WriteFile(configPath, []byte(testConfigYAML(8207, authDir)), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	ports := make(chan int, 16)
	queue := make(chan AuthUpdate, 16)
	w, errNew := NewWatcher(configPath, authDir, func(cfg *config.Config) { ports <- cfg.Port })
	if errNew != nil {
		t.Fatal(errNew)
	}
	t.Cleanup(func() {
		if errStop := w.Stop(); errStop != nil {
			t.Error(errStop)
		}
	})
	w.SetAuthUpdateQueue(queue)
	w.SetConfig(&config.Config{Port: 8207, AuthDir: authDir})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if errStart := w.Start(ctx); errStart != nil {
		t.Fatal(errStart)
	}
	waitForReloadPort(t, ports, 8207, 3*time.Second)
	path := filepath.Join(authDir, "enabled.json")
	write := func(account, token, mode string) {
		t.Helper()
		doc := ojson.NewDocString(`{"type":"codex"}`)
		_ = doc.Set("account_id", account)
		_ = doc.Set("access_token", token)
		_ = doc.Set(config.CodexConvergenceMetadataKey, mode)
		if errWrite := os.WriteFile(path, doc.Bytes(), 0o600); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	assertUpdate := func(action AuthUpdateAction, account, token, mode string) {
		t.Helper()
		got := waitForAuthUpdate(t, queue, action, "enabled.json", 3*time.Second)
		if got.Auth == nil || got.Auth.Metadata["account_id"] != account || got.Auth.Metadata["access_token"] != token || got.Auth.Metadata[config.CodexConvergenceMetadataKey] != mode {
			t.Fatalf("unexpected auth snapshot for %s", action)
		}
	}
	assertWatch := func(want bool) {
		t.Helper()
		w.watchMu.Lock()
		defer w.watchMu.Unlock()
		found := false
		if w.codexAuthWatcher != nil {
			for _, watched := range w.codexAuthWatcher.WatchList() {
				found = found || w.sameNormalizedAuthPath(watched, path)
			}
		}
		if found != want {
			t.Fatalf("explicit file watch present = %v, want %v", found, want)
		}
	}
	write("account-a", "outer-a", "device")
	assertUpdate(AuthUpdateActionAdd, "account-a", "outer-a", "device")
	assertWatch(true)
	write("account-b", "outer-b", "device")
	assertUpdate(AuthUpdateActionModify, "account-b", "outer-b", "device")
	write("account-b", "outer-b", "off")
	assertUpdate(AuthUpdateActionModify, "account-b", "outer-b", "off")
	assertWatch(false)
	write("account-b", "outer-c", "off")
	assertUpdate(AuthUpdateActionModify, "account-b", "outer-c", "off")
	if errRemove := os.Remove(path); errRemove != nil {
		t.Fatal(errRemove)
	}
	waitForAuthUpdate(t, queue, AuthUpdateActionDelete, "enabled.json", 3*time.Second)
	assertWatch(false)
	write("account-c", "outer-d", "device")
	assertUpdate(AuthUpdateActionAdd, "account-c", "outer-d", "device")
	assertWatch(true)
	w.SetConfig(&config.Config{Port: 8207, AuthDir: nextDir})
	assertWatch(false)
	w.watchMu.Lock()
	owned := len(w.codexAuthFileWatches)
	w.watchMu.Unlock()
	if owned != 0 {
		t.Fatalf("directory switch retained %d owned file watches", owned)
	}
}

func TestCodexIdentityAuthScanRechecksAfterWatch(t *testing.T) {
	if !usesKqueueAuthFileWatch() {
		t.Skip("explicit file watches protect the kqueue backend")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "account.json")
	cfg := &config.Config{AuthDir: dir}
	old := []byte(`{"type":"codex","account_id":"old","access_token":"old-token","codex_convergence_mode":"device"}`)
	latest := []byte(`{"type":"codex","account_id":"new","access_token":"new-token","codex_convergence_mode":"off"}`)
	ctx := &synthesizer.SynthesisContext{Config: cfg, AuthDir: dir, IDGenerator: synthesizer.NewStableIDGenerator()}
	auths, errSynthesize := synthesizer.SynthesizeAuthFile(ctx, path, old)
	if errSynthesize != nil || len(auths) != 1 {
		t.Fatalf("synthesize initial auth: %v", errSynthesize)
	}
	if errWrite := os.WriteFile(path, latest, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	w, errNew := NewWatcher("", dir, nil)
	if errNew != nil {
		t.Fatal(errNew)
	}
	t.Cleanup(func() {
		if errStop := w.Stop(); errStop != nil {
			t.Error(errStop)
		}
	})
	w.started = true
	w.codexAuthWatchContext = t.Context()
	got, incomplete := w.protectCodexAuthScan(cfg, dir, nil, auths, nil)
	if len(got) != 1 || len(incomplete) != 0 || got[0].Metadata["account_id"] != "new" || got[0].Metadata["access_token"] != "new-token" || got[0].Metadata[config.CodexConvergenceMetadataKey] != "off" || !got[0].FileSnapshotMatchesDisk() {
		t.Fatal("scan did not publish the post-watch file snapshot")
	}
	if auths[0].Metadata["account_id"] != "old" {
		t.Fatal("scan mutated the original auth snapshot")
	}
	w.removeCodexAuthFileWatch(path)
	nextDir := t.TempDir()
	w.SetConfig(&config.Config{AuthDir: nextDir})
	if data, errWatch := w.watchCodexAuthFile(path, cfg, auths); data != nil || errWatch != nil {
		t.Fatalf("obsolete scan installed a watch outside the current auth directory: %q, %v", data, errWatch)
	}
	w.watchMu.Lock()
	if w.codexAuthWatcher != nil {
		for _, watched := range w.codexAuthWatcher.WatchList() {
			if w.sameNormalizedAuthPath(watched, path) {
				t.Error("obsolete scan restored a removed file watch")
			}
		}
	}
	w.watchMu.Unlock()
	w.SetConfig(cfg)
	if errRemove := os.Remove(path); errRemove != nil {
		t.Fatal(errRemove)
	}
	got, incomplete = w.protectCodexAuthScan(cfg, dir, nil, auths, nil)
	if len(got) != 0 {
		t.Fatal("failed watch registration returned a stale snapshot")
	}
	if _, ok := incomplete[path]; !ok {
		t.Fatal("failed watch registration did not retain the incomplete-file fence")
	}
}

func TestCodexIdentityAuthFileWatchAtomicReplacement(t *testing.T) {
	if !usesKqueueAuthFileWatch() {
		t.Skip("explicit file watches protect the kqueue backend")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "account.json")
	w, errNew := NewWatcher("", dir, nil)
	if errNew != nil {
		t.Fatal(errNew)
	}
	t.Cleanup(func() {
		if errStop := w.Stop(); errStop != nil {
			t.Error(errStop)
		}
	})
	w.SetConfig(&config.Config{AuthDir: dir})
	queue := make(chan AuthUpdate, 16)
	w.SetAuthUpdateQueue(queue)
	w.started = true
	w.codexAuthWatchContext = t.Context()
	old := []byte(`{"type":"codex","email":"old@example.invalid","account_id":"a","access_token":"a","codex_convergence_mode":"device"}`)
	replaced := []byte(`{"type":"codex","email":"replaced@example.invalid","account_id":"b","access_token":"b","codex_convergence_mode":"device"}`)
	latest := []byte(`{"type":"codex","email":"latest@example.invalid","account_id":"c","access_token":"c","codex_convergence_mode":"device"}`)
	if errWrite := os.WriteFile(path, old, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	w.addOrUpdateClient(path)
	waitForAuthUpdate(t, queue, AuthUpdateActionAdd, "account.json", 3*time.Second)
	before, errStat := os.Stat(path)
	if errStat != nil {
		t.Fatal(errStat)
	}
	// Hold event application so publication from the rescan path precedes any
	// queued removal event. Watch identity must not be inferred from its path.
	w.authRescanMu.Lock()
	locked := true
	defer func() {
		if locked {
			w.authRescanMu.Unlock()
		}
	}()
	tmp := filepath.Join(dir, "replacement.tmp")
	if errWrite := os.WriteFile(tmp, replaced, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	if errRename := os.Rename(tmp, path); errRename != nil {
		t.Fatal(errRename)
	}
	w.addOrUpdateClientLocked(path)
	after, errStat := os.Stat(path)
	if errStat != nil || os.SameFile(before, after) {
		t.Fatalf("fixture did not replace the inode: %v", errStat)
	}
	w.watchMu.Lock()
	owned := w.codexAuthFileWatches[w.normalizeAuthPath(path)]
	w.watchMu.Unlock()
	if owned.info == nil || !os.SameFile(owned.info, after) {
		t.Fatal("published replacement retained the previous inode binding")
	}
	if errWrite := os.WriteFile(path, latest, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	locked = false
	w.authRescanMu.Unlock()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case update := <-queue:
			if update.Auth != nil && update.Auth.Label == "latest@example.invalid" {
				if update.Auth.Metadata["account_id"] != "c" || update.Auth.Metadata["access_token"] != "c" {
					t.Fatal("replacement mixed credential snapshots")
				}
				if errRemove := os.Remove(path); errRemove != nil {
					t.Fatal(errRemove)
				}
				waitForAuthUpdate(t, queue, AuthUpdateActionDelete, "account.json", 3*time.Second)
				if w.hasCodexAuthFileWatch(path) {
					t.Fatal("immediate removal after replacement retained the file watch")
				}
				return
			}
		case <-deadline.C:
			t.Fatal("write immediately after atomic replacement was not adopted")
		}
	}
}

func TestCodexIdentityAuthFileWatchReleasesChangedScope(t *testing.T) {
	if !usesKqueueAuthFileWatch() {
		t.Skip("explicit file watches protect the kqueue backend")
	}
	for _, change := range []string{"global_off", "credential_off", "api_key_runtime_kind", "siwc_only"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "account.json")
			w, errNew := NewWatcher("", dir, nil)
			if errNew != nil {
				t.Fatal(errNew)
			}
			t.Cleanup(func() {
				if errStop := w.Stop(); errStop != nil {
					t.Error(errStop)
				}
			})
			cfg := &config.Config{AuthDir: dir, Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
			w.SetConfig(cfg)
			w.started = true
			w.codexAuthWatchContext = t.Context()
			doc := ojson.NewDocString(`{"type":"codex","access_token":"outer-token","account_id":"a"}`)
			if errWrite := os.WriteFile(path, doc.Bytes(), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			w.addOrUpdateClient(path)
			w.watchMu.Lock()
			installed := w.codexAuthWatcher != nil && len(w.codexAuthFileWatches) == 1
			w.watchMu.Unlock()
			if !installed {
				t.Fatal("enabled credential did not install an owned watcher")
			}
			w.clientsMutex.RLock()
			active := w.currentAuths["account.json"].Clone()
			w.clientsMutex.RUnlock()
			stale := &config.Config{AuthDir: dir}
			w.releaseDisabledCodexAuthFileWatch(path, stale, []*coreauth.Auth{active})
			if !w.hasCodexAuthFileWatch(path) {
				t.Fatal("a stale off configuration removed the current enabled watch")
			}
			if change == "global_off" {
				// Exercise the SDK setter itself, without a file reload or scan.
				next := cfg.CloneForRuntime()
				next.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
				w.SetConfig(next)
			} else if change == "api_key_runtime_kind" {
				// File synthesis explicitly sets auth_kind=oauth; changing a JSON
				// metadata hint alone cannot convert an OAuth file into an API key.
				w.clientsMutex.Lock()
				current := w.currentAuths["account.json"].Clone()
				current.Attributes[coreauth.AttributeAuthKind] = coreauth.AuthKindAPIKey
				w.currentAuths["account.json"] = current
				w.clientsMutex.Unlock()
				w.pruneCodexAuthFileWatches()
			} else {
				switch change {
				case "credential_off":
					_ = doc.Set(config.CodexConvergenceMetadataKey, "off")
				case "siwc_only":
					_ = doc.Delete("access_token")
					_ = doc.Set("use_siwc", true)
					_ = doc.Set("siwc", map[string]any{"access_token": "nested-token"})
				}
				if errWrite := os.WriteFile(path, doc.Bytes(), 0o600); errWrite != nil {
					t.Fatal(errWrite)
				}
				w.addOrUpdateClient(path)
			}
			w.watchMu.Lock()
			remaining := w.codexAuthWatcher != nil || len(w.codexAuthFileWatches) != 0
			w.watchMu.Unlock()
			if remaining {
				w.clientsMutex.RLock()
				current := w.currentAuths["account.json"].Clone()
				w.clientsMutex.RUnlock()
				raw, _ := os.ReadFile(path)
				t.Fatalf("scope change retained an owned watcher: kind=%s metadata=%v raw=%s", current.AuthKind(), current.Metadata, raw)
			}
			done := make(chan struct{})
			go func() { w.codexAuthWatchLoops.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("scope change retained the owned event loop")
			}
		})
	}
}

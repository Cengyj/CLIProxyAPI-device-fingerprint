package watcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentityDeviceWatchScope(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, scenario := range []string{"global", "override", "explicit_off", "api_key", "siwc_only", "mixed", "invalid_override"} {
			t.Run(string(mode)+"/"+scenario, func(t *testing.T) {
				cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: mode}}}
				auth := &coreauth.Auth{Provider: "codex", Attributes: map[string]string{}, Metadata: map[string]any{"access_token": "synthetic-outer"}}
				want := scenario == "global" || scenario == "override" || scenario == "mixed"
				switch scenario {
				case "override":
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					auth.Metadata[config.CodexConvergenceMetadataKey] = string(mode)
				case "explicit_off":
					auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
				case "api_key":
					auth.Attributes["api_key"] = "synthetic-api-key"
				case "siwc_only", "mixed":
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-nested"}
					if scenario == "siwc_only" {
						delete(auth.Metadata, "access_token")
					}
				case "invalid_override":
					auth.Metadata[config.CodexConvergenceMetadataKey] = true
				}
				if got := needsCodexAuthFileWatch(cfg, []*coreauth.Auth{auth}); got != want {
					t.Errorf("mode=%s scenario=%s file_watch=%t want=%t", mode, scenario, got, want)
				}
			})
		}
	}
}

func TestCodexIdentityDeviceAtomicReload(t *testing.T) {
	if !usesKqueueAuthFileWatch() {
		t.Skip("explicit file watches are specific to the kqueue backend")
	}
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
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
			fixture := func(account, label string) []byte {
				doc := ojson.NewDocString(`{"type":"codex","priority":7,"weight":3,"client_id":"preserved-client"}`)
				for key, value := range map[string]any{"account_id": account, "chatgpt_user_id": "user-" + account, "access_token": "synthetic-" + account, "email": label + "@example.invalid", config.CodexConvergenceMetadataKey: string(mode)} {
					if errSet := doc.Set(key, value); errSet != nil {
						t.Fatal(errSet)
					}
				}
				return doc.Bytes()
			}
			if errWrite := os.WriteFile(path, fixture("old", "old"), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			w.addOrUpdateClient(path)
			waitForAuthUpdate(t, queue, AuthUpdateActionAdd, "account.json", 3*time.Second)
			before, errStat := os.Stat(path)
			if errStat != nil {
				t.Fatal(errStat)
			}
			// Freeze event application while the rescan publishes the replacement.
			w.authRescanMu.Lock()
			locked := true
			defer func() {
				if locked {
					w.authRescanMu.Unlock()
				}
			}()
			tmp := filepath.Join(dir, "replacement.tmp")
			if errWrite := os.WriteFile(tmp, fixture("replaced", "replaced"), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			if errRename := os.Rename(tmp, path); errRename != nil {
				t.Fatal(errRename)
			}
			w.addOrUpdateClientLocked(path)
			after, errStat := os.Stat(path)
			if errStat != nil || os.SameFile(before, after) {
				t.Fatalf("fixture did not replace the file inode: %v", errStat)
			}
			w.watchMu.Lock()
			owned := w.codexAuthFileWatches[w.normalizeAuthPath(path)]
			w.watchMu.Unlock()
			if owned.info == nil || !os.SameFile(owned.info, after) {
				t.Fatal("replacement retained the old file watch")
			}
			if errWrite := os.WriteFile(path, fixture("latest", "latest"), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			locked = false
			w.authRescanMu.Unlock()
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			for {
				select {
				case update := <-queue:
					if update.Auth == nil || update.Auth.Label != "latest@example.invalid" {
						continue
					}
					for key, want := range map[string]string{"account_id": "latest", "chatgpt_user_id": "user-latest", "access_token": "synthetic-latest", "client_id": "preserved-client", config.CodexConvergenceMetadataKey: string(mode)} {
						if update.Auth.Metadata[key] != want {
							t.Errorf("reload mixed or lost field %s", key)
						}
					}
					if gotMode, _ := coreauth.CodexConvergencePolicy(&config.Config{}, update.Auth, false); gotMode != mode {
						t.Error("reloaded credential override did not remain effective")
					}
					if errRemove := os.Remove(path); errRemove != nil {
						t.Fatal(errRemove)
					}
					waitForAuthUpdate(t, queue, AuthUpdateActionDelete, "account.json", 3*time.Second)
					if w.hasCodexAuthFileWatch(path) {
						t.Fatal("deleted credential retained a file watch")
					}
					t.Logf("mode=%s atomic_replacement=true current_subject=latest token_subject_consistent=true override_preserved=true deleted_watch_removed=true evidence_level=component_filesystem", mode)
					return
				case <-deadline.C:
					t.Fatal("post-replacement update was not observed")
				}
			}
		})
	}
}

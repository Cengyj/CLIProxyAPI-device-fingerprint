package cliproxy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type deviceRegistrationSaveGate struct {
	coreauth.Store
	saved, resume chan struct{}
}

func TestCodexDeviceFingerprintWatcherExactFileIDs(t *testing.T) {
	const plain, spaced = "device-pair.json", " device-pair.json"
	for _, operation := range []string{"add-batch", "delete-file"} {
		t.Run(operation, func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "device")
			h.authID = plain
			t.Cleanup(func() { GlobalModelRegistry().UnregisterClient(spaced) })
			dir := filepath.Dir(h.authPath)
			for id, member := range map[string]string{plain: "A", spaced: "B"} {
				if err := os.WriteFile(filepath.Join(dir, id), reloadMemberAuth(member).Bytes(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			w, err := watcher.NewWatcher(h.configPath, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(func() { cancel(); _ = w.Stop() })
			queue := make(chan watcher.AuthUpdate, 8)
			w.SetConfig(h.service.currentConfig())
			w.SetAuthUpdateQueue(queue)
			if err := w.Start(ctx); err != nil {
				t.Fatal(err)
			}
			next := func() watcher.AuthUpdate {
				t.Helper()
				select {
				case u := <-queue:
					return u
				case <-time.After(5 * time.Second):
					t.Fatal("watcher did not deliver a file update")
					return watcher.AuthUpdate{}
				}
			}
			adds := []watcher.AuthUpdate{next(), next()}
			seen := make(map[string]bool)
			for _, u := range adds {
				if u.Action != watcher.AuthUpdateActionAdd || u.Auth == nil || u.Auth.ID != u.ID || u.Revision() == 0 {
					t.Fatalf("unexpected watcher action or identity: %q %q", u.Action, u.ID)
				}
				seen[u.ID] = true
				u.Auth.Attributes["base_url"] = h.upstreamURL
			}
			if !seen[plain] || !seen[spaced] {
				t.Fatalf("watcher synthesized unexpected IDs: %v", seen)
			}
			if operation == "add-batch" {
				h.service.handleAuthUpdates(coreauth.WithSkipPersist(ctx), adds)
			} else {
				// Register both initial identities individually, independently of
				// whether the batched startup case passed.
				for _, u := range adds {
					h.service.applyCoreAuthAddOrUpdate(coreauth.WithSkipPersist(ctx), u.Auth)
				}
				if err := os.Remove(filepath.Join(dir, spaced)); err != nil {
					t.Fatal(err)
				}
				removed := next()
				if removed.Action != watcher.AuthUpdateActionDelete || !removed.IsFileRemoval() || removed.ID != spaced || removed.Auth != nil {
					t.Fatalf("unexpected file removal: %q %q", removed.Action, removed.ID)
				}
				h.service.handleAuthUpdate(coreauth.WithSkipPersist(ctx), removed)
			}
			one, first := h.service.coreManager.GetByID(plain)
			two, second := h.service.coreManager.GetByID(spaced)
			t.Logf("FILE_IDS operation=%s plain_present=%t spaced_present=%t", operation, first, second)
			if !first || one.Metadata["chatgpt_user_id"] != "user-aaa" || second != (operation == "add-batch") || second && two.Metadata["chatgpt_user_id"] != "user-bbb" {
				t.Fatal("the watcher operation targeted another filename's member")
			}
			checkReloadWire(t, operation, h.run(ctx, reloadRequest), "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")
		})
	}
}

func TestCodexDeviceFingerprintMissingSnapshotKeepsNewManagerModels(t *testing.T) {
	h := newServiceDeviceHarness(t, false, "device")
	h.loadAuth(reloadMemberAuth("B"))
	first := &Service{cfg: h.service.currentConfig(), coreManager: coreauth.NewManager(nil, nil, nil)}
	old, err := first.coreManager.Register(t.Context(), &coreauth.Auth{ID: h.authID, Provider: "codex", Status: coreauth.StatusActive})
	if err != nil {
		t.Fatal(err)
	}
	first.coreManager.Remove(t.Context(), old.ID)
	if !GlobalModelRegistry().ClientSupportsModel(h.authID, serviceDeviceModel) {
		t.Fatal("member B has no model before the delayed watcher notification")
	}
	first.handleAuthUpdate(coreauth.WithSkipPersist(t.Context()), watcher.AuthUpdate{Action: watcher.AuthUpdateActionDelete, ID: old.ID, Auth: old})
	hasModel := GlobalModelRegistry().ClientSupportsModel(h.authID, serviceDeviceModel)
	t.Logf("MISSING_SNAPSHOT other_manager_model=%t", hasModel)
	if !hasModel {
		t.Fatal("a watcher snapshot with no local registration removed the other manager's model")
	}
	checkReloadWire(t, "other-manager", h.run(t.Context(), reloadRequest), "B", reloadMemberBID)
}

func TestCodexDeviceFingerprintMissingFileKeepsTrimmedNeighbor(t *testing.T) {
	for _, owner := range []string{"other-provider", "other-manager"} {
		t.Run(owner, func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "device")
			id := "surviving-file.json"
			h.authID = id
			manager := h.service.coreManager
			provider := "claude"
			if owner == "other-manager" {
				manager = coreauth.NewManager(nil, nil, nil)
				provider = "codex"
			}
			if _, err := manager.Register(t.Context(), &coreauth.Auth{ID: id, Provider: provider, Status: coreauth.StatusActive}); err != nil {
				t.Fatal(err)
			}
			registry := GlobalModelRegistry()
			registry.RegisterClient(id, provider, []*ModelInfo{{ID: serviceDeviceModel}})
			// A duplicate notification can remain after the exact file's auth
			// is already absent. Its revision belongs solely to the spaced ID.
			old := watcher.AuthUpdate{Action: watcher.AuthUpdateActionDelete, ID: " " + id}
			old.SetFileRemoval(true)
			old.SetRevision(2)
			h.service.handleAuthUpdate(coreauth.WithSkipPersist(t.Context()), old)
			_, present := manager.GetByID(id)
			model := registry.ClientSupportsModel(id, serviceDeviceModel)
			t.Logf("MISSING_FILE owner=%s neighbor_present=%t neighbor_model=%t", owner, present, model)
			if !present || !model {
				t.Fatal("a file notification for an absent exact key changed the unspaced neighbor")
			}
		})
	}
}

func (g *deviceRegistrationSaveGate) Save(ctx context.Context, a *coreauth.Auth) (string, error) {
	path, err := g.Store.Save(ctx, a)
	close(g.saved)
	<-g.resume
	return path, err
}

func TestCodexDeviceFingerprintWatcherDeleteDuringRegistration(t *testing.T) {
	for _, state := range []string{"missing", "old-file", "old-snapshot"} {
		t.Run(state, func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "device")
			const id = "device-registration.json"
			h.authID = id
			manager := h.service.coreManager
			root := t.TempDir()
			oldPath := filepath.Join(root, "old", id)
			newPath := filepath.Join(root, "new", id)
			fileStore := sdkAuth.NewFileTokenStore()
			auth := func(member, path string) *coreauth.Auth {
				var meta map[string]any
				if err := json.Unmarshal(reloadMemberAuth(member).Bytes(), &meta); err != nil {
					t.Fatal(err)
				}
				return &coreauth.Auth{ID: id, Provider: "codex", Status: coreauth.StatusActive,
					Attributes: map[string]string{"path": path, "base_url": h.upstreamURL, "plan_type": "team"}, Metadata: meta}
			}
			h.service.ensureExecutorsForAuth(auth("A", oldPath))
			synctest.Test(t, func(t *testing.T) {
				manager.SetStore(fileStore)
				old, err := manager.Register(t.Context(), auth("A", oldPath))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(oldPath); err != nil {
					t.Fatal(err)
				}
				deletion := watcher.AuthUpdate{Action: watcher.AuthUpdateActionDelete, ID: id}
				deletion.SetFileRemoval(true)
				switch state {
				case "missing":
					manager.Remove(t.Context(), id)
				case "old-snapshot":
					deletion.Auth = old
				}
				gate := &deviceRegistrationSaveGate{Store: fileStore, saved: make(chan struct{}), resume: make(chan struct{})}
				manager.SetStore(gate)
				registered := make(chan error, 1)
				go func() {
					_, err := manager.Register(t.Context(), auth("B", newPath))
					registered <- err
				}()
				<-gate.saved // Real file save finished. The Manager has yet to publish B.
				done := make(chan struct{})
				go func() {
					defer close(done)
					h.service.handleAuthUpdate(coreauth.WithSkipPersist(t.Context()), deletion)
				}()
				synctest.Wait()
				close(gate.resume)
				if err := <-registered; err != nil {
					t.Fatal(err)
				}
				<-done
				manager.SetStore(nil)
				raw, err := os.ReadFile(newPath)
				var disk map[string]any
				if err != nil || json.Unmarshal(raw, &disk) != nil || disk["chatgpt_user_id"] != "user-bbb" {
					t.Fatal("the new member was not persisted")
				}
				current, present := manager.GetByID(id)
				t.Logf("DELETE_ORDER state=%s disk_member=B manager_present=%t", state, present)
				if !present || current.Metadata["chatgpt_user_id"] != "user-bbb" {
					t.Fatal("the earlier deletion removed the newly registered member")
				}
				h.service.completeModelRegistrationForAuth(t.Context(), current)
			})
			if t.Failed() {
				return
			}
			// Exercise the native HTTP executor with the surviving Manager snapshot.
			// The receiver's real network I/O stays outside the virtual-time bubble.
			current, _ := manager.GetByID(id)
			native, _ := manager.Executor("codex")
			response, err := native.ExecuteStream(t.Context(), current, coreexecutor.Request{
				Model: serviceDeviceModel, Payload: []byte(reloadRequest),
			}, h.options())
			if err != nil {
				t.Fatal(err)
			}
			for chunk := range response.Chunks {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
			}
			// Register received an SDK runtime record. Its generic save
			// cannot retroactively give that record file provenance.
			checkReloadWire(t, state, h.capture(), "B", "client-device")
			fileStore.SetBaseDir(filepath.Dir(newPath))
			files, err := fileStore.List(t.Context())
			if err != nil || len(files) != 1 || !files[0].IsActiveCodexFileCredential() {
				t.Fatalf("reloading the surviving credential from disk: count=%d, err=%v", len(files), err)
			}
		})
	}
}

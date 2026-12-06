package management

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type codexDeleteTestStore struct {
	inner      *sdkauth.FileTokenStore
	armed      atomic.Bool
	entered    chan struct{}
	release    chan struct{}
	deleted    chan struct{}
	deleteOnce sync.Once
	deleteErr  error
}

func (s *codexDeleteTestStore) Save(ctx context.Context, auth *coreauth.Auth) (string, error) {
	if s.armed.Swap(false) {
		close(s.entered)
		<-s.release
	}
	return s.inner.Save(ctx, auth)
}

func (s *codexDeleteTestStore) List(ctx context.Context) ([]*coreauth.Auth, error) {
	return s.inner.List(ctx)
}

func (s *codexDeleteTestStore) Delete(ctx context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	errDelete := s.inner.Delete(ctx, id)
	s.deleteOnce.Do(func() { close(s.deleted) })
	return errDelete
}

type codexDeleteTestCloser struct {
	coreauth.ProviderExecutor
	closed  chan string
	onClose func(string)
}

func (*codexDeleteTestCloser) Identifier() string { return "codex" }
func (e *codexDeleteTestCloser) CloseAuthExecutionSessions(id string) {
	e.closed <- id
	if e.onClose != nil {
		e.onClose(id)
	}
}

func codexDeleteWait(t *testing.T, channel <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-channel:
	case <-time.After(10 * time.Second):
		t.Fatalf("synchronization watchdog: %s", description)
	}
}

// Observe the blocked mutation call itself, rather than sleeping and assuming
// that the deletion goroutine reached the persistence boundary in time.
func codexDeleteWaitForMutation(t *testing.T) {
	t.Helper()
	watchdog := time.NewTimer(10 * time.Second)
	defer watchdog.Stop()
	buffer := make([]byte, 1<<20)
	for {
		stacks := string(buffer[:runtime.Stack(buffer, true)])
		for _, stack := range strings.Split(stacks, "\n\n") {
			if strings.Contains(stack, "(*Handler).deleteConvergedCodexFileV8") && strings.Contains(stack, "(*Manager).lockAuthMutationWithPersistCancel") {
				return
			}
		}
		select {
		case <-watchdog.C:
			t.Fatal("deletion did not reach the occupied credential mutation gate")
		default:
			runtime.Gosched()
		}
	}
}

func newCodexDeleteFixture(t *testing.T, mode config.CodexConvergenceMode) (*Handler, *coreauth.Manager, *coreauth.Auth, *codexDeleteTestStore, string) {
	t.Helper()
	t.Setenv("MANAGEMENT_PASSWORD", "")
	gin.SetMode(gin.TestMode)
	directory := t.TempDir()
	file := filepath.Join(directory, "delete.json")
	inner := sdkauth.NewFileTokenStore()
	inner.SetBaseDir(directory)
	store := &codexDeleteTestStore{inner: inner, entered: make(chan struct{}), release: make(chan struct{}), deleted: make(chan struct{})}
	manager := coreauth.NewManager(store, nil, nil)
	cfg := &config.Config{AuthDir: directory, DisableCooling: true}
	cfg.Codex.IdentityConvergence.Mode = mode
	manager.SetConfig(cfg)
	auth, errRegister := manager.Register(context.Background(), &coreauth.Auth{
		ID: "delete.json", FileName: "delete.json", Provider: "codex", Status: coreauth.StatusActive,
		Attributes: map[string]string{"path": file},
		Metadata:   map[string]any{"type": "codex", "account_id": "synthetic-account", "chatgpt_user_id": "synthetic-user", "access_token": "synthetic-token", "expired": "2099-01-01T00:00:00Z"},
	})
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	handler := NewHandlerWithoutConfigFilePath(cfg, manager)
	handler.tokenStore = store
	return handler, manager, auth, store, file
}

func codexDeleteStartResult(t *testing.T, manager *coreauth.Manager, auth *coreauth.Auth, store *codexDeleteTestStore) (<-chan struct{}, func()) {
	t.Helper()
	store.armed.Store(true)
	var once sync.Once
	release := func() { once.Do(func() { close(store.release) }) }
	t.Cleanup(release)
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.MarkResult(context.Background(), coreauth.Result{AuthID: auth.ID, Provider: "codex", Model: "gpt-5.6-sol", Success: true, AccessToken: "synthetic-token", RegistrationEpoch: auth.RegistrationEpoch, CredentialVersion: auth.CredentialVersion})
	}()
	codexDeleteWait(t, store.entered, "model result reached file persistence")
	return done, release
}

func codexDeleteStartHTTP(handler *Handler, endpoint string, v8 bool) (*httptest.ResponseRecorder, <-chan struct{}) {
	response := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(response)
	ctx.Request = httptest.NewRequest(http.MethodDelete, endpoint, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if v8 {
			handler.DeleteAuthFileV8(ctx)
		} else {
			handler.DeleteAuthFile(ctx)
		}
	}()
	return response, done
}

func TestCodexIdentityV8DeleteWaitsForModelResultPersistence(t *testing.T) {
	for _, selection := range []string{"?name=delete.json", "?name=delete.json&name=second.json", "?all=true"} {
		t.Run(selection, func(t *testing.T) {
			h, manager, auth, store, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
			if strings.Contains(selection, "second") {
				second := auth.Clone()
				second.ID, second.FileName = "second.json", "second.json"
				second.Attributes[coreauth.AttributePath] = filepath.Join(filepath.Dir(file), second.FileName)
				if _, errRegister := manager.Register(context.Background(), second); errRegister != nil {
					t.Fatal(errRegister)
				}
			}
			closer := &codexDeleteTestCloser{closed: make(chan string, 4)}
			manager.RegisterExecutor(closer)
			before := codexIdentityV8Read(t, file)
			queued := auth.Clone()
			queued.RegistrationEpoch, queued.CredentialVersion, queued.Generation = 0, 0, 0
			queued.BindFileSnapshot(file, before)
			resultDone, release := codexDeleteStartResult(t, manager, auth, store)
			response, deleteDone := codexDeleteStartHTTP(h, "/v8/management/credentials"+selection, true)
			codexDeleteWaitForMutation(t)
			if _, errStat := os.Stat(file); errStat != nil {
				t.Fatalf("file removed before the old model writer finished: %v", errStat)
			}
			release()
			codexDeleteWait(t, resultDone, "model result completed")
			codexDeleteWait(t, deleteDone, "public DELETE completed")
			codexIdentityV8Status(t, response, http.StatusOK)
			if _, errStat := os.Stat(file); !os.IsNotExist(errStat) {
				t.Fatalf("file recreated after public DELETE: %v", errStat)
			}
			if len(manager.List()) != 0 {
				t.Fatal("deleted runtime credentials remain")
			}
			foundClose := false
			for len(closer.closed) > 0 {
				foundClose = (<-closer.closed == auth.ID) || foundClose
			}
			if !foundClose {
				t.Fatal("removed auth execution sessions were not closed")
			}
			registered, exists, errRegister := manager.RegisterFileSnapshotIfAbsent(coreauth.WithSkipPersist(context.Background()), queued)
			if errRegister != nil || exists || registered != nil {
				t.Fatalf("queued stale watcher snapshot resurrected the file: auth=%v exists=%t err=%v", registered, exists, errRegister)
			}
			manager.MarkResult(context.Background(), coreauth.Result{AuthID: auth.ID, Provider: "codex", Model: "gpt-5.6-sol", Success: true, RegistrationEpoch: auth.RegistrationEpoch, CredentialVersion: auth.CredentialVersion})
			if _, errStat := os.Stat(file); !os.IsNotExist(errStat) {
				t.Fatalf("late result resurrected the deleted source: %v", errStat)
			}
		})
	}
}

func TestCodexIdentityV8DeleteRetainsOffAndLegacyOrdering(t *testing.T) {
	for _, row := range []struct {
		name string
		mode config.CodexConvergenceMode
		v8   bool
	}{{"off_v8", config.CodexConvergenceOff, true}, {"enabled_legacy", config.CodexConvergenceDevice, false}} {
		t.Run(row.name, func(t *testing.T) {
			h, manager, auth, store, file := newCodexDeleteFixture(t, row.mode)
			resultDone, release := codexDeleteStartResult(t, manager, auth, store)
			response, deleteDone := codexDeleteStartHTTP(h, "/credentials?name=delete.json", row.v8)
			codexDeleteWait(t, store.deleted, "legacy deletion precedes in-flight save completion")
			release()
			codexDeleteWait(t, resultDone, "legacy result writer completed")
			codexDeleteWait(t, deleteDone, "legacy deletion returned")
			codexIdentityV8Status(t, response, http.StatusOK)
			if _, errStat := os.Stat(file); errStat != nil {
				t.Fatalf("baseline off/legacy interleaving changed: %v", errStat)
			}
		})
	}
}

func TestCodexIdentityV8DeleteConflictsAndFailuresPreserveRuntime(t *testing.T) {
	for _, kind := range []string{"source_bytes", "source_path", "policy", "missing", "store_failure"} {
		t.Run(kind, func(t *testing.T) {
			h, manager, auth, store, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
			var response *httptest.ResponseRecorder
			wantStatus := http.StatusConflict
			if kind == "source_bytes" {
				resultDone, release := codexDeleteStartResult(t, manager, auth, store)
				var deleteDone <-chan struct{}
				response, deleteDone = codexDeleteStartHTTP(h, "/v8/management/credentials?name=delete.json", true)
				codexDeleteWaitForMutation(t)
				// An explicit disk grant is authoritative for an older Save. A
				// lone access token is intentionally merged with runtime metadata.
				if errWrite := os.WriteFile(file, []byte(`{"type":"codex","access_token":"replacement-token","refresh_token":"replacement-refresh","account_id":"replacement-account"}`), 0o600); errWrite != nil {
					t.Fatal(errWrite)
				}
				release()
				codexDeleteWait(t, resultDone, "old writer preserves the replacement grant")
				codexDeleteWait(t, deleteDone, "conflicting deletion returned")
				if !strings.Contains(string(codexIdentityV8Read(t, file)), "replacement-token") {
					t.Fatal("replacement file contents lost")
				}
			} else if kind == "source_path" || kind == "policy" {
				updated := auth.Clone()
				if kind == "source_path" {
					updated.Attributes[coreauth.AttributePath] = filepath.Join(filepath.Dir(file), "replacement.json")
				} else {
					updated.Metadata[config.CodexConvergenceMetadataKey] = "off"
				}
				if _, errUpdate := manager.Update(coreauth.WithSkipPersist(context.Background()), updated); errUpdate != nil {
					t.Fatal(errUpdate)
				}
				ctx := withV8AuthFileMutation(context.Background())
				handled, status, errDelete := h.deleteConvergedCodexFileV8(ctx, file, canonicalV8AuthFilePath(file), auth)
				if !handled || status != http.StatusConflict || errDelete == nil {
					t.Fatalf("changed selected owner was not rejected: handled=%t status=%d err=%v", handled, status, errDelete)
				}
				if _, errStat := os.Stat(file); errStat != nil {
					t.Fatalf("unselected source deleted: %v", errStat)
				}
			} else {
				if kind == "missing" {
					wantStatus = http.StatusNotFound
					if errRemove := os.Remove(file); errRemove != nil {
						t.Fatal(errRemove)
					}
				} else {
					wantStatus = http.StatusInternalServerError
					store.deleteErr = errors.New("synthetic storage deletion failed")
				}
				var deleteDone <-chan struct{}
				response, deleteDone = codexDeleteStartHTTP(h, "/v8/management/credentials?name=delete.json", true)
				codexDeleteWait(t, deleteDone, "failed deletion returned")
			}
			if response != nil {
				codexIdentityV8Status(t, response, wantStatus)
			}
			if _, exists := manager.GetByID(auth.ID); !exists {
				t.Fatal("failed deletion removed the active runtime credential")
			}
		})
	}
}

func TestCodexIdentityV8DeletePolicyScope(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	base := &coreauth.Auth{Provider: "codex", Attributes: map[string]string{coreauth.AttributePath: "/tmp/synthetic.json"}, Metadata: map[string]any{"access_token": "synthetic-outer"}}
	for _, row := range []struct {
		name string
		edit func(*coreauth.Auth)
		want bool
	}{
		{"ordinary", func(*coreauth.Auth) {}, true},
		{"mixed_siwc", func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "synthetic-inner"}
		}, true},
		{"siwc_only", func(a *coreauth.Auth) {
			delete(a.Metadata, "access_token")
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "synthetic-inner"}
		}, false},
		{"api_key", func(a *coreauth.Auth) { a.Attributes["api_key"] = "synthetic-api" }, false},
		{"other_provider", func(a *coreauth.Auth) { a.Provider = "claude" }, false},
		{"remote_store", func(a *coreauth.Auth) { a.Attributes[coreauth.AttributeSourceBackend] = coreauth.AuthSourcePostgres }, false},
		{"explicit_off", func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }, false},
		{"invalid_override", func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = true }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			auth := base.Clone()
			row.edit(auth)
			_, _, got := codexConvergenceFileDeletion(cfg, auth)
			if got != row.want {
				t.Fatalf("eligible=%t want=%t", got, row.want)
			}
		})
	}
}

func TestCodexIdentityV8DeleteSelectedRuntimeAlreadyAbsent(t *testing.T) {
	h, manager, selected, _, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
	manager.Remove(context.Background(), selected.ID)
	handled, status, errDelete := h.deleteConvergedCodexFileV8(withV8AuthFileMutation(context.Background()), file, canonicalV8AuthFilePath(file), selected)
	if !handled || status != http.StatusOK || errDelete != nil {
		t.Fatalf("captured source deletion failed: handled=%t status=%d err=%v", handled, status, errDelete)
	}
	if _, errStat := os.Stat(file); !os.IsNotExist(errStat) {
		t.Fatalf("source remains after captured runtime disappeared: %v", errStat)
	}
}

func TestCodexIdentityV8DeleteDoesNotRemoveNewRegistration(t *testing.T) {
	h, manager, selected, _, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
	modelID := "test-model-delete-reregister"
	registerModel := func() {
		registry.GetGlobalRegistry().RegisterClient(selected.ID, "codex", []*registry.ModelInfo{{ID: modelID, Object: "model", OwnedBy: "codex"}})
	}
	registerModel()
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(selected.ID) })
	var registerErr error
	var replacement *coreauth.Auth
	closer := &codexDeleteTestCloser{closed: make(chan string, 2), onClose: func(id string) {
		// RemoveIf releases the old mutation gate before closing its sessions.
		// Publish a new registration at that exact boundary, without sleeps.
		fresh := selected.Clone()
		fresh.RegistrationEpoch, fresh.CredentialVersion, fresh.Generation = 0, 0, 0
		fresh.Metadata["access_token"] = "new-registration-token"
		replacement, registerErr = manager.Register(context.Background(), fresh)
		if registerErr == nil {
			registerModel()
		}
	}}
	manager.RegisterExecutor(closer)
	response, done := codexDeleteStartHTTP(h, "/v8/management/credentials?name=delete.json", true)
	codexDeleteWait(t, done, "deletion plus independent re-registration completed")
	codexIdentityV8Status(t, response, http.StatusOK)
	if registerErr != nil || replacement == nil {
		t.Fatalf("new registration failed: %v", registerErr)
	}
	current, exists := manager.GetByID(selected.ID)
	if !exists || current.RegistrationEpoch != replacement.RegistrationEpoch || current.RegistrationEpoch == selected.RegistrationEpoch {
		t.Fatal("post-deletion cleanup removed or replaced a new registration")
	}
	if !registry.GetGlobalRegistry().ClientSupportsModel(selected.ID, modelID) {
		t.Fatal("post-deletion cleanup removed the new model registration")
	}
	if !strings.Contains(string(codexIdentityV8Read(t, file)), "new-registration-token") {
		t.Fatal("new source file was removed")
	}
}

func TestCodexIdentityV8DeleteRejectsSourceAliasPublishedWhileWaiting(t *testing.T) {
	h, manager, selected, store, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
	resultDone, release := codexDeleteStartResult(t, manager, selected, store)
	response, done := codexDeleteStartHTTP(h, "/v8/management/credentials?name=delete.json", true)
	codexDeleteWaitForMutation(t)
	alias := selected.Clone()
	alias.ID = "same-source-published-while-waiting"
	alias.RegistrationEpoch, alias.CredentialVersion, alias.Generation = 0, 0, 0
	if _, errRegister := manager.Register(coreauth.WithSkipPersist(context.Background()), alias); errRegister != nil {
		t.Fatal(errRegister)
	}
	release()
	codexDeleteWait(t, resultDone, "selected writer completed")
	codexDeleteWait(t, done, "new source ambiguity rejected")
	codexIdentityV8Status(t, response, http.StatusConflict)
	if len(manager.List()) != 2 {
		t.Fatal("source ambiguity removed runtime state")
	}
	if _, errStat := os.Stat(file); errStat != nil {
		t.Fatalf("source removed before alias conflict: %v", errStat)
	}
	select {
	case <-store.deleted:
		t.Fatal("token store deletion ran for ambiguous source")
	default:
	}
}

func TestCodexIdentityV8DeleteRetargetedSourceIsConflict(t *testing.T) {
	h, manager, selected, _, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
	original := filepath.Join(filepath.Dir(file), "original.json")
	if errRename := os.Rename(file, original); errRename != nil {
		t.Fatal(errRename)
	}
	if errLink := os.Symlink(original, file); errLink != nil {
		t.Skipf("symlinks unavailable: %v", errLink)
	}
	capturedPath := canonicalV8AuthFilePath(file)
	replacement := filepath.Join(filepath.Dir(file), "replacement.json")
	if errWrite := os.WriteFile(replacement, []byte(`{"type":"codex","access_token":"synthetic-new-target"}`), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	if errRemove := os.Remove(file); errRemove != nil {
		t.Fatal(errRemove)
	}
	if errLink := os.Symlink(replacement, file); errLink != nil {
		t.Fatal(errLink)
	}
	handled, status, errDelete := h.deleteConvergedCodexFileV8(withV8AuthFileMutation(context.Background()), file, capturedPath, selected)
	if !handled || status != http.StatusConflict || errDelete == nil {
		t.Fatalf("retargeted source not rejected: handled=%t status=%d err=%v", handled, status, errDelete)
	}
	for _, path := range []string{file, original, replacement} {
		if _, errStat := os.Stat(path); errStat != nil {
			t.Fatalf("source or replacement deleted: %s: %v", filepath.Base(path), errStat)
		}
	}
	if _, exists := manager.GetByID(selected.ID); !exists {
		t.Fatal("retarget conflict removed runtime credential")
	}
}

func TestCodexIdentityV8DeleteConflictSelectionStatus(t *testing.T) {
	for _, selection := range []struct {
		query  string
		status int
	}{
		{"?all=true", http.StatusConflict},
		{"?name=delete.json&name=missing.json", http.StatusMultiStatus},
	} {
		t.Run(selection.query, func(t *testing.T) {
			h, manager, selected, store, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
			resultDone, release := codexDeleteStartResult(t, manager, selected, store)
			response, done := codexDeleteStartHTTP(h, "/v8/management/credentials"+selection.query, true)
			codexDeleteWaitForMutation(t)
			if errWrite := os.WriteFile(file, []byte(`{"type":"codex","access_token":"replacement-token","refresh_token":"replacement-refresh"}`), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			release()
			codexDeleteWait(t, resultDone, "old writer completed")
			codexDeleteWait(t, done, "conflict selection returned")
			codexIdentityV8Status(t, response, selection.status)
			if selection.status == http.StatusMultiStatus {
				body := ojson.ParseBytes(response.Body.Bytes())
				if body.Get("status").String() != "partial" || body.Get("deleted").Int() != 0 || len(body.Get("failed").Array()) != 2 {
					t.Fatalf("batch partial result changed: %s", response.Body.String())
				}
			}
			if _, exists := manager.GetByID(selected.ID); !exists {
				t.Fatal("conflicting selected credential removed")
			}
			if !strings.Contains(string(codexIdentityV8Read(t, file)), "replacement-token") {
				t.Fatal("replacement source removed")
			}
		})
	}
}

func TestCodexIdentityV8DeleteRejectsSharedSourceBeforeAliasSave(t *testing.T) {
	h, manager, selected, store, file := newCodexDeleteFixture(t, config.CodexConvergenceDevice)
	alias := selected.Clone()
	alias.ID = "same-file-alias"
	alias.RegistrationEpoch, alias.CredentialVersion, alias.Generation = 0, 0, 0
	alias, errRegister := manager.Register(coreauth.WithSkipPersist(context.Background()), alias)
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	resultDone, release := codexDeleteStartResult(t, manager, alias, store)
	closer := &codexDeleteTestCloser{closed: make(chan string, 3), onClose: func(id string) {
		if id == selected.ID {
			// A stale writer for another ID can still own the same file.
			// Release it only after the selected ID has already been removed.
			release()
			codexDeleteWait(t, resultDone, "alias save after selected deletion")
		}
	}}
	manager.RegisterExecutor(closer)
	response, done := codexDeleteStartHTTP(h, "/v8/management/credentials?name=delete.json", true)
	codexDeleteWait(t, done, "shared-source deletion returned")
	release()
	codexDeleteWait(t, resultDone, "alias model result completed")
	_, errStat := os.Stat(file)
	_, selectedExists := manager.GetByID(selected.ID)
	_, aliasExists := manager.GetByID(alias.ID)
	t.Logf("DELETE=%d file_present=%t selected_runtime=%t alias_runtime=%t", response.Code, errStat == nil, selectedExists, aliasExists)
	codexIdentityV8Status(t, response, http.StatusConflict)
	if errStat != nil || !selectedExists || !aliasExists {
		t.Fatal("ambiguous source was partially deleted")
	}
	select {
	case <-store.deleted:
		t.Fatal("token store deletion ran for ambiguous source")
	default:
	}
}

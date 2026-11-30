package auth

import (
	"fmt"
	"testing"
)

type removalAllRecorder struct {
	ProviderExecutor
	closed string
}

func (r *removalAllRecorder) CloseExecutionSession(id string) { r.closed = "all:" + id }

type removalIDRecorder struct{ *removalAllRecorder }

func (r *removalIDRecorder) CloseAuthExecutionSessions(id string) { r.closed = "id:" + id }

type removalEpochRecorder struct{ *removalIDRecorder }

func (r *removalEpochRecorder) CloseAuthExecutionSessionsThroughEpoch(id string, epoch uint64) {
	r.closed = fmt.Sprintf("epoch:%s:%d", id, epoch)
}

type removalUnwrapper struct{ ProviderExecutor }

func (r *removalUnwrapper) Unwrap() ProviderExecutor { return r.ProviderExecutor }

type removalManagerRecorder struct {
	*removalEpochRecorder
	manager *Manager
}

func (r *removalManagerRecorder) CloseAuthExecutionSessionsForManager(id string, epoch uint64, manager *Manager) {
	r.manager = manager
	r.closed = fmt.Sprintf("manager:%s:%d", id, epoch)
}

type removalEpochWrapper struct {
	*removalEpochRecorder
	inner ProviderExecutor
}

func (r *removalEpochWrapper) Unwrap() ProviderExecutor { return r.inner }

func TestCodexDeviceFingerprintRemovalManagerDispatch(t *testing.T) {
	for _, kind := range []string{"direct", "transparent", "old-epoch-wrapper", "zero-epoch"} {
		t.Run(kind, func(t *testing.T) {
			manager := NewManager(nil, nil, nil)
			recorder := &removalAllRecorder{ProviderExecutor: &mockOAuthErrorExecutor{id: "codex"}}
			epoch := &removalEpochRecorder{&removalIDRecorder{recorder}}
			owner := &removalManagerRecorder{removalEpochRecorder: epoch}
			var exec ProviderExecutor = owner
			switch kind {
			case "transparent":
				exec = &removalUnwrapper{owner}
			case "old-epoch-wrapper":
				exec = &removalEpochWrapper{removalEpochRecorder: epoch, inner: owner}
			}
			manager.RegisterExecutor(exec)
			entry := codexFileObservation()
			entry.ID = "local"
			if kind == "zero-epoch" {
				manager.auths[entry.ID] = entry
			} else if _, err := manager.Register(t.Context(), entry); err != nil {
				t.Fatal(err)
			}
			manager.Remove(t.Context(), entry.ID)
			t.Logf("REMOVE_DISPATCH kind=%s method=%s owner_matched=%t", kind, recorder.closed, owner.manager == manager)
			if kind == "zero-epoch" {
				if owner.manager != nil || recorder.closed != "id:local" {
					t.Fatal("unversioned record did not use the legacy close method")
				}
			} else if owner.manager != manager || recorder.closed != "manager:local:1" {
				t.Fatal("removal did not pass the registration owner and epoch")
			}
		})
	}
}

func TestCodexDeviceFingerprintRemovalCloserCompatibility(t *testing.T) {
	for _, tc := range []struct{ kind, want string }{
		{"epoch", "epoch:local:1"}, {"transparent-wrapper", "epoch:local:1"},
		{"zero-epoch", "id:local"}, {"legacy-auth-closer", "id:local"},
		{"legacy-session-closer", "all:" + CloseAllExecutionSessionsID},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			manager := NewManager(nil, nil, nil)
			recorder := &removalAllRecorder{ProviderExecutor: &mockOAuthErrorExecutor{id: "codex"}}
			byID := &removalIDRecorder{recorder}
			byEpoch := &removalEpochRecorder{byID}
			var exec ProviderExecutor = byEpoch
			switch tc.kind {
			case "transparent-wrapper":
				exec = &removalUnwrapper{byEpoch}
			case "legacy-auth-closer":
				exec = byID
			case "legacy-session-closer":
				exec = recorder
			}
			manager.RegisterExecutor(exec)
			entry := &Auth{ID: "local", Provider: "codex", Status: StatusActive}
			if tc.kind == "zero-epoch" {
				// Compatibility for legacy unversioned snapshots.
				manager.auths[entry.ID] = entry
			} else if _, err := manager.Register(t.Context(), entry); err != nil {
				t.Fatal(err)
			}
			manager.Remove(t.Context(), entry.ID)
			if recorder.closed != tc.want {
				t.Fatalf("cleanup dispatch = %q, want %q", recorder.closed, tc.want)
			}
		})
	}
}

func TestRemovalHonorsWrapperLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		file, disabled bool
	}{
		{name: "codex-runtime", provider: "codex"},
		{name: "codex-file-api-key", provider: "codex"},
		{name: "claude", provider: "claude"},
		{name: "codex-file", provider: "codex", file: true},
		{name: "disabled-codex-file", provider: "codex", file: true, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			native := &mockOAuthErrorExecutor{id: tc.provider}
			recorder := func() *removalEpochRecorder {
				return &removalEpochRecorder{&removalIDRecorder{&removalAllRecorder{ProviderExecutor: native}}}
			}
			inner := &removalManagerRecorder{removalEpochRecorder: recorder()}
			middle := &removalManagerWrapper{removalManagerRecorder: &removalManagerRecorder{removalEpochRecorder: recorder()}, inner: inner}
			outer := &removalIDWrapper{removalIDRecorder: recorder().removalIDRecorder, inner: middle}
			m.RegisterExecutor(outer)
			a := &Auth{ID: "file.json", Provider: tc.provider}
			if tc.file {
				a = codexFileObservation()
			} else if tc.name == "codex-file-api-key" {
				a.Metadata = map[string]any{"type": "codex", "api_key": "key", "access_token": "token"}
				a.BindFileSnapshot(a.ID, []byte(`{"type":"codex","api_key":"key","access_token":"token"}`))
			}
			registered, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			if tc.disabled {
				_, committed, err := m.Modify(t.Context(), a.ID, registered.RegistrationEpoch, func(a *Auth) error {
					a.Disabled = true
					return nil
				})
				if err != nil || !committed {
					t.Fatalf("disable: %v, committed=%v", err, committed)
				}
			}
			m.Remove(t.Context(), a.ID)
			if tc.file {
				if middle.manager != m || middle.closed != fmt.Sprintf("manager:%s:%d", a.ID, registered.RegistrationEpoch) || outer.closed != "" || inner.closed != "" {
					t.Fatalf("file cleanup outer=%q middle=%q inner=%q", outer.closed, middle.closed, inner.closed)
				}
			} else if outer.closed != "id:"+a.ID || middle.closed != "" || inner.closed != "" {
				t.Fatalf("legacy cleanup outer=%q middle=%q inner=%q", outer.closed, middle.closed, inner.closed)
			}
		})
	}
}

type removalIDWrapper struct {
	*removalIDRecorder
	inner ProviderExecutor
}

func (r *removalIDWrapper) Unwrap() ProviderExecutor { return r.inner }

type removalManagerWrapper struct {
	*removalManagerRecorder
	inner ProviderExecutor
}

func (r *removalManagerWrapper) Unwrap() ProviderExecutor { return r.inner }

type removalCallbackSelector struct {
	Selector
	invalidate func()
}

func (s removalCallbackSelector) InvalidateAuth(string) { s.invalidate() }

func TestCodexFileRemovalUsesPublishedExecutor(t *testing.T) {
	native := &mockOAuthErrorExecutor{id: "codex"}
	owner := func() *removalManagerRecorder {
		return &removalManagerRecorder{removalEpochRecorder: &removalEpochRecorder{&removalIDRecorder{&removalAllRecorder{ProviderExecutor: native}}}}
	}
	old, replacement := owner(), owner()
	var m *Manager
	m = NewManager(nil, removalCallbackSelector{Selector: &RoundRobinSelector{}, invalidate: func() { m.RegisterExecutor(replacement) }}, nil)
	m.RegisterExecutor(old)
	a, err := m.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	m.Remove(t.Context(), a.ID)
	if old.manager != m || replacement.manager != nil {
		t.Fatalf("file cleanup called old=%v, replacement=%v", old.manager == m, replacement.manager == m)
	}
}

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
			entry := &Auth{ID: "local", Provider: "codex", Status: StatusActive}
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

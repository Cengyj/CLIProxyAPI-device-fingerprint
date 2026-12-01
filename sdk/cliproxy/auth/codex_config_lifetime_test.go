package auth

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConfigModeRevokesOnlyAffectedFileLifetimes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		attributes map[string]string
		metadata   any
		retired    bool
	}{
		{name: "inherited", retired: true},
		{name: "empty inherited", metadata: " ", retired: true},
		{name: "file override", metadata: "session"},
		{name: "attribute override", attributes: map[string]string{"codex_device_fingerprint": "off"}, metadata: "full"},
		{name: "invalid override", metadata: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			m.SetConfig(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}})
			a := codexFileObservation()
			a.Attributes = tc.attributes
			if tc.metadata != nil {
				a.Metadata["codex_device_fingerprint"] = tc.metadata
			}
			before, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			m.SetConfig(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			after, _ := m.GetByID(before.ID)
			if before.IsRetiredCodexFileCredential() != tc.retired || !after.IsActiveCodexFileCredential() {
				t.Fatal("incorrect lifetime transition")
			}
			if before.CodexFileCredentialRegistrationScope() != after.CodexFileCredentialRegistrationScope() || before.CredentialVersion != after.CredentialVersion {
				t.Fatal("mode changed registration or grant")
			}
			m.SetConfig(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: " DEVICE "}})
			if after.IsRetiredCodexFileCredential() {
				t.Fatal("equivalent mode retired lifetime")
			}
			updated := before.Clone()
			updated.Metadata["access_token"] = "rotated"
			updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(before.Metadata, updated.Metadata, true, false)
			saved, err := m.UpdateRefreshedAuth(t.Context(), before, updated)
			if err != nil || saved.Metadata["access_token"] != "rotated" {
				t.Fatalf("valid rotation lost: %v", err)
			}
			if saved.CodexFileCredentialDone() != after.CodexFileCredentialDone() {
				t.Fatal("late save revived old lifetime")
			}
		})
	}
}

func TestCodexScheduledRefreshRevalidatesAfterLock(t *testing.T) {
	for _, change := range []string{"mode", "member", "token", "no-longer-due"} {
		t.Run(change, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.Metadata["refresh_token"] = "grant"
			a.Metadata["expired"] = "2000-01-01T00:00:00Z"
			before, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			m.RegisterExecutor(&codexPartialRefreshExecutor{unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"}, refresh: func(a *Auth) (*Auth, error) { calls++; return a, nil }})
			job := m.markRefreshPending(nil, before.ID, before.RegistrationEpoch, time.Now())
			if job == nil || job.fileSnapshot == nil {
				t.Fatal("missing file snapshot")
			}
			release, err := m.lockRefreshContext(t.Context(), before.ID)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, e := m.refreshAuthForRequestAtFileVersion(context.WithValue(t.Context(), codexScheduledRefreshKey{}, job), job.id, "", job.registrationEpoch, job.fileSnapshot.CredentialVersion, job.fileSnapshot)
				done <- e
			}()
			deadline := time.Now().Add(time.Second)
			for {
				v, _ := m.refreshLocks.Load(before.ID)
				if v.(*authRefreshLock).waiters.Load() > 0 {
					break
				}
				if time.Now().After(deadline) {
					release()
					t.Fatal("worker did not wait")
				}
				runtime.Gosched()
			}
			switch change {
			case "mode":
				m.SetConfig(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}})
			case "member", "token":
				_, _, err = m.Modify(t.Context(), before.ID, before.RegistrationEpoch, func(a *Auth) error {
					if change == "member" {
						a.Metadata["chatgpt_user_id"] = "replacement"
					} else {
						a.Metadata["access_token"] = "replacement"
					}
					return nil
				})
			case "no-longer-due":
				m.mu.Lock()
				m.auths[before.ID].Metadata["expired"] = "2099-01-01T00:00:00Z"
				m.mu.Unlock()
			}
			if err != nil {
				release()
				t.Fatal(err)
			}
			release()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("worker did not exit")
			}
			m.finishRefreshJob(job, time.Time{}, false)
			if calls != 0 {
				t.Fatalf("stale job invoked refresh %d times", calls)
			}
		})
	}
}

func TestCodexConfigModeWaitHonorsServiceCancellation(t *testing.T) {
	m := NewManager(nil, nil, nil)
	before, err := m.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	if err = m.authLoadGate.Acquire(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan bool, 1)
	go func() {
		done <- m.ApplyConfigWithCooldownStateStore(ctx, &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}, nil)
	}()
	// Wait until the call has passed its initial cancellation check and owns
	// the config transaction. The held load permit prevents it from committing.
	deadline := time.Now().Add(time.Second)
	for m.configCooldownMu.TryLock() {
		m.configCooldownMu.Unlock()
		if time.Now().After(deadline) {
			cancel()
			m.authLoadGate.Release(1)
			t.Fatal("config call did not enter transaction")
		}
		runtime.Gosched()
	}
	cancel()
	select {
	case applied := <-done:
		if applied {
			t.Fatal("canceled config committed")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled config wait blocked")
	}
	m.authLoadGate.Release(1)
	if before.IsRetiredCodexFileCredential() {
		t.Fatal("canceled config revoked current lifetime")
	}
}

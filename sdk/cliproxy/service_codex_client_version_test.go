package cliproxy

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type codexVersionServiceFetch struct {
	ctx  context.Context
	auth *coreauth.Auth
}

func receiveCodexVersionServiceTest[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for service version lifecycle signal")
		var zero T
		return zero
	}
}

func codexVersionServiceAuth() *coreauth.Auth {
	return &coreauth.Auth{ID: "synthetic-version-service.json", Provider: "codex",
		Metadata: map[string]any{"access_token": "synthetic-access", "account_id": "synthetic-account", "chatgpt_user_id": "synthetic-user"}}
}

func newCodexVersionServiceTest(t *testing.T, cfg *config.Config) (*Service, <-chan codexVersionServiceFetch, <-chan context.Context, *atomic.Int32) {
	t.Helper()
	s := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, nil)}
	fetches := make(chan codexVersionServiceFetch, 16)
	settled := make(chan context.Context, 16)
	releases := &atomic.Int32{}
	s.startCodexClientVersionSource(t.Context(), helps.CodexClientVersionSourceOptions{
		FetchRelease: func(context.Context, *config.Config) (string, error) { releases.Add(1); return "0.170.0", nil },
		FetchManifest: func(ctx context.Context, _ *config.Config, auth *coreauth.Auth, _ string) ([]byte, error) {
			fetches <- codexVersionServiceFetch{ctx: ctx, auth: auth.Clone()}
			return []byte(`{"data":[{"slug":"gpt-5.5","minimal_client_version":"0.220.0"}]}`), nil
		},
		Wait: func(ctx context.Context, _ time.Duration) bool { settled <- ctx; <-ctx.Done(); return false },
	})
	t.Cleanup(s.stopCodexClientVersionSource)
	return s, fetches, settled, releases
}

func receiveCodexVersionServiceSettled(t *testing.T, settled <-chan context.Context) {
	t.Helper()
	for count := 0; count < 2; {
		if ctx := receiveCodexVersionServiceTest(t, settled); ctx.Err() == nil {
			count++
		}
	}
}

func TestCodexClientVersionServiceComponentDoesNotStartNetworkSource(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	s := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, nil)}
	s.registerExecutorForAuth(codexVersionServiceAuth(), false)
	s.codexClientVersionConfigReady(cfg)
	if s.codexClientVersionSource() != nil {
		t.Fatal("component-only Service created network worker")
	}
	exec, ok := s.coreManager.Executor("codex")
	if !ok || !exec.(*executor.CodexAutoExecutor).UsesClientVersionSource(nil) {
		t.Fatal("component executor did not retain nil source")
	}
}

func TestCodexClientVersionServiceColdCredentialOverrideAndDelete(t *testing.T) {
	s, fetches, settled, releases := newCodexVersionServiceTest(t, &config.Config{})
	r := s.codexClientVersionRuntime()
	s.codexClientVersionConfigReady(s.currentConfig())
	r.reconcile()
	if releases.Load() != 0 || r.source.Snapshot().Diagnostics().Active {
		t.Fatal("off Service fetched a release")
	}
	r.mu.Lock()
	watches := len(r.watches)
	r.mu.Unlock()
	if watches != 0 {
		t.Fatal("off Service retained per-auth watches")
	}
	a := codexVersionServiceAuth()
	a.Metadata[config.CodexConvergenceMetadataKey] = "device"
	registered, errRegister := s.coreManager.Register(t.Context(), a)
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	first := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	if first.auth.ID != a.ID || releases.Load() != 1 || r.source.Snapshot().Required("gpt-5.5") != "0.220.0" {
		t.Fatal("credential override did not cold-enable discovery")
	}
	s.coreManager.Remove(t.Context(), registered.ID)
	receiveCodexVersionServiceTest(t, first.ctx.Done())
	r.reconcile()
	r.mu.Lock()
	watches = len(r.watches)
	r.mu.Unlock()
	if watches != 0 || r.source.Snapshot().Diagnostics().Active {
		t.Fatal("deleted credential retained watch or worker")
	}
	// Re-registration at the same file ID must start from the new manager epoch.
	a.Metadata["account_id"] = "replacement-account"
	a.Metadata["access_token"] = "replacement-token"
	newAuth, errRegister := s.coreManager.Register(t.Context(), a)
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	second := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	if second.auth.RegistrationEpoch != newAuth.RegistrationEpoch || second.auth.RegistrationEpoch <= registered.RegistrationEpoch || second.auth.Metadata["account_id"] != "replacement-account" || releases.Load() != 1 {
		t.Fatal("same-ID replacement or shared release cache failed")
	}
	s.stopCodexClientVersionSource()
	receiveCodexVersionServiceTest(t, second.ctx.Done())
	if r.source.Snapshot().Diagnostics().Active {
		t.Fatal("shutdown left active source")
	}
}

func TestCodexClientVersionServiceCommitPausesBeforeRuntimeApply(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	s, fetches, settled, _ := newCodexVersionServiceTest(t, cfg)
	if _, errRegister := s.coreManager.Register(t.Context(), codexVersionServiceAuth()); errRegister != nil {
		t.Fatal(errRegister)
	}
	s.codexClientVersionConfigReady(cfg)
	first := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	off := cfg.CloneForRuntime()
	off.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
	commit := s.commitConfigUpdate(off)
	if commit.cfg == nil {
		t.Fatal("config commit failed")
	}
	receiveCodexVersionServiceTest(t, first.ctx.Done())
	s.codexClientVersionConfigReady(cfg) // A stale runtime callback must not revive it.
	s.codexClientVersionRuntime().reconcile()
	if s.codexClientVersionSource().Snapshot().Diagnostics().Active {
		t.Fatal("stale runtime restarted discovery")
	}
	if !s.applyConfigRuntime(t.Context(), commit, false) {
		t.Fatal("off runtime application failed")
	}
	s.codexClientVersionRuntime().reconcile()
	if s.codexClientVersionSource().Snapshot().Diagnostics().Active {
		t.Fatal("off runtime restarted discovery")
	}
	on := commit.cfg.CloneForRuntime()
	on.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	onCommit := s.commitConfigUpdate(on)
	if !s.applyConfigRuntime(t.Context(), onCommit, false) {
		t.Fatal("on runtime application failed")
	}
	second := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	exec, ok := s.coreManager.Executor("codex")
	if !ok || !exec.(*executor.CodexAutoExecutor).UsesClientVersionSource(s.codexClientVersionSource()) {
		t.Fatal("rebound executor lost Service-owned source")
	}
	s.stopCodexClientVersionSource()
	receiveCodexVersionServiceTest(t, second.ctx.Done())
}

func TestCodexClientVersionServiceRefreshModeAndSubjectChanges(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	s, fetches, settled, releases := newCodexVersionServiceTest(t, cfg)
	a, errRegister := s.coreManager.Register(t.Context(), codexVersionServiceAuth())
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	s.codexClientVersionConfigReady(cfg)
	first := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	rotated := a.Clone()
	rotated.Metadata["access_token"] = "rotated-synthetic-token"
	a, errUpdate := s.coreManager.UpdateRefreshedAuth(t.Context(), a, rotated)
	if errUpdate != nil {
		t.Fatal(errUpdate)
	}
	second := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	receiveCodexVersionServiceTest(t, first.ctx.Done())
	if second.auth.Metadata["access_token"] != "rotated-synthetic-token" || second.auth.CredentialVersion <= first.auth.CredentialVersion {
		t.Fatal("token refresh did not replace discovery snapshot")
	}
	changed := a.Clone()
	changed.Metadata["account_id"] = "different-account-same-auth-id"
	changed.Metadata["chatgpt_user_id"] = "different-user"
	a, errUpdate = s.coreManager.Update(t.Context(), changed)
	if errUpdate != nil {
		t.Fatal(errUpdate)
	}
	third := receiveCodexVersionServiceTest(t, fetches)
	receiveCodexVersionServiceSettled(t, settled)
	receiveCodexVersionServiceTest(t, second.ctx.Done())
	if third.auth.Metadata["account_id"] != "different-account-same-auth-id" {
		t.Fatal("new subject mixed with old snapshot")
	}
	changed = a.Clone()
	changed.Metadata[config.CodexConvergenceMetadataKey] = "off"
	if _, errUpdate = s.coreManager.Update(t.Context(), changed); errUpdate != nil {
		t.Fatal(errUpdate)
	}
	receiveCodexVersionServiceTest(t, third.ctx.Done())
	if releases.Load() != 1 {
		t.Fatal("auth changes caused duplicate fresh official release requests")
	}
}

func TestCodexClientVersionServiceGuardsAndExecutorRebinding(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	for _, tt := range []struct {
		name string
		edit func(*coreauth.Auth)
		want bool
	}{
		{name: "ordinary", want: true},
		{name: "mixed_uses_outer", edit: func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
		}, want: true},
		{name: "nested_only", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "access_token")
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
		}},
		{name: "api_key", edit: func(a *coreauth.Auth) { a.Attributes = map[string]string{"api_key": "synthetic"} }},
		{name: "disabled", edit: func(a *coreauth.Auth) { a.Disabled = true }},
		{name: "override_off", edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := codexVersionServiceAuth()
			if tt.edit != nil {
				tt.edit(a)
			}
			if got := codexVersionRuntimeEligible(cfg, a); got != tt.want {
				t.Fatalf("eligible = %v", got)
			}
		})
	}
	s := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, nil)}
	s.registerExecutorForAuth(codexVersionServiceAuth(), false)
	old, _ := s.coreManager.Executor("codex")
	s.startCodexClientVersionSource(t.Context(), helps.CodexClientVersionSourceOptions{})
	t.Cleanup(s.stopCodexClientVersionSource)
	// No auth has been reconciled, so even the production fetcher remains dormant.
	s.registerExecutorForAuth(codexVersionServiceAuth(), false)
	next, _ := s.coreManager.Executor("codex")
	if old == next || !next.(*executor.CodexAutoExecutor).UsesClientVersionSource(s.codexClientVersionSource()) {
		t.Fatal("Run-era source was not attached to previously constructed executor")
	}
	var stoppers sync.WaitGroup
	for range 8 {
		stoppers.Go(s.stopCodexClientVersionSource)
	}
	stoppers.Wait()
}

type codexVersionPublicationHook struct {
	coreauth.NoopHook
	updated chan struct{}
}

func (h *codexVersionPublicationHook) OnAuthUpdated(context.Context, *coreauth.Auth) {
	h.updated <- struct{}{}
}

func TestCodexClientVersionServicePublicationChecksBeforeNotificationDrain(t *testing.T) {
	for _, mutation := range []string{"delete", "replace"} {
		t.Run(mutation, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			hook := &codexVersionPublicationHook{updated: make(chan struct{}, 1)}
			s := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, hook)}
			auth, errRegister := s.coreManager.Register(t.Context(), codexVersionServiceAuth())
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			started := make(chan context.Context, 1)
			releaseSettled := make(chan struct{}, 1)
			allowResponse := make(chan struct{})
			var releaseResponse sync.Once
			unblockResponse := func() { releaseResponse.Do(func() { close(allowResponse) }) }
			defer unblockResponse()
			s.startCodexClientVersionSource(t.Context(), helps.CodexClientVersionSourceOptions{
				FetchRelease: func(context.Context, *config.Config) (string, error) { return "0.210.0", nil },
				FetchManifest: func(ctx context.Context, _ *config.Config, captured *coreauth.Auth, _ string) ([]byte, error) {
					if captured.Metadata["access_token"] == "synthetic-access" {
						started <- ctx
						<-allowResponse
						return []byte(`{"data":[{"slug":"gpt-stale","minimal_client_version":"9.999.0"}]}`), nil
					}
					return []byte(`{"data":[{"slug":"gpt-current"}]}`), nil
				},
				Wait: func(ctx context.Context, _ time.Duration) bool {
					select {
					case releaseSettled <- struct{}{}:
					case <-ctx.Done():
						return false
					}
					<-ctx.Done()
					return false
				},
			})
			t.Cleanup(s.stopCodexClientVersionSource)
			s.codexClientVersionConfigReady(cfg)
			oldCtx := receiveCodexVersionServiceTest(t, started)
			// Only the release loop can be waiting while the manifest response
			// is held. Let it publish before constructing the manager barrier.
			receiveCodexVersionServiceTest(t, releaseSettled)
			r := s.codexClientVersionRuntime()
			r.mu.Lock()
			locked := true
			defer func() {
				if locked {
					r.mu.Unlock()
				}
			}()
			updated := make(chan error, 1)
			if mutation == "delete" {
				s.coreManager.Remove(t.Context(), auth.ID)
			} else {
				next := auth.Clone()
				next.Metadata["access_token"] = "replacement-access"
				next.Metadata["account_id"] = "replacement-account"
				go func() { _, errUpdate := s.coreManager.Update(t.Context(), next); updated <- errUpdate }()
				// The manager's primary hook runs after the state commit and before
				// the source observer, which is deliberately blocked on r.mu.
				receiveCodexVersionServiceTest(t, hook.updated)
			}
			if oldCtx.Err() != nil {
				t.Fatal("test did not hold the notification consumption barrier")
			}
			unblockResponse()
			// A rejected publication exits the job and cancels its own context.
			// No observer or reconciler can do that while r.mu remains held.
			receiveCodexVersionServiceTest(t, oldCtx.Done())
			got := r.source.Snapshot()
			if got.Minimum("gpt-stale") != "" || len(got.Candidates()) != 0 || !got.Diagnostics().ManifestFetchedAt.IsZero() {
				t.Fatalf("old response published before notification drain: %+v", got.Diagnostics())
			}
			r.mu.Unlock()
			locked = false
			if mutation == "replace" {
				if errUpdate := receiveCodexVersionServiceTest(t, updated); errUpdate != nil {
					t.Fatal(errUpdate)
				}
			}
		})
	}
}

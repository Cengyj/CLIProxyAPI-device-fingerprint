package auth

import (
	"context"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

type codexQueuedRefreshExecutor struct {
	schedulerProviderTestExecutor
	calls   atomic.Int32
	entered chan *Auth
	release chan struct{}
	newJWT  string
}

func (e *codexQueuedRefreshExecutor) Refresh(ctx context.Context, a *Auth) (*Auth, error) {
	n := e.calls.Add(1)
	e.entered <- a.Clone()
	if n == 1 {
		select {
		case <-e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	out := a.Clone()
	out.Metadata["access_token"] = e.newJWT
	out.Metadata["refresh_token"] = "new-grant"
	out.Metadata["expired"] = "2099-02-01T00:00:00Z"
	out.CodexRefreshPatch = codex.NewCredentialRefreshPatch(a.Metadata, out.Metadata, true, false, true)
	return out, nil
}

func TestCodexQueuedBackgroundRefreshRechecksAfterConcurrentRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldJWT := makeIssue6742JWT(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
	e := &codexQueuedRefreshExecutor{
		schedulerProviderTestExecutor: schedulerProviderTestExecutor{provider: "codex"},
		entered:                       make(chan *Auth, 2), release: make(chan struct{}),
		newJWT: makeIssue6742JWT(time.Date(2099, 2, 1, 0, 0, 0, 0, time.UTC)),
	}
	m := NewManager(nil, nil, nil)
	m.RegisterExecutor(e)
	registered, err := m.Register(ctx, &Auth{ID: "pending-probe", Provider: "codex", Status: StatusActive, Metadata: map[string]any{
		"type": "codex", "codex_convergence_mode": "device", "account_id": "account", "access_token": oldJWT, "refresh_token": "old-grant", "expired": "2099-01-01T00:00:00Z", "client_id": "old-client",
	}})
	if err != nil {
		t.Fatal(err)
	}
	requestDone := make(chan error, 1)
	go func() {
		_, errRefresh := m.refreshAuthForRequest(ctx, registered.ID, oldJWT)
		requestDone <- errRefresh
	}()
	first := <-e.entered
	if _, _, need := CodexOuterNeedsRefresh(first, time.Now()); !need {
		t.Fatal("rejected old token did not require renewal")
	}
	if _, committed, errModify := m.Modify(ctx, registered.ID, registered.RegistrationEpoch, func(a *Auth) error {
		a.Metadata["client_id"] = "operator-client"
		a.Metadata["device_id"] = "operator-device"
		return nil
	}); errModify != nil || !committed {
		t.Fatalf("concurrent metadata update committed=%v err=%v", committed, errModify)
	}
	loop := newAuthAutoRefreshLoop(m, time.Minute, 1)
	loop.handleDueAuth(ctx, time.Now(), registered.ID)
	var job *authRefreshJob
	select {
	case job = <-loop.jobs:
	default:
		t.Fatal("the rejected token did not queue a background job")
	}
	backgroundDone := make(chan error, 1)
	go func() {
		release, ok := m.beginAutoRefreshJob(ctx, job)
		if !ok {
			backgroundDone <- nil
			return
		}
		defer release()
		_, errRefresh := m.refreshAuthForRequestAtEpoch(withAutoRefreshPersistDone(withBackgroundRefresh(ctx), release), job.id, "", job.registrationEpoch)
		m.finishRefreshJob(job, time.Time{}, false)
		backgroundDone <- errRefresh
	}()
	deadline := time.After(5 * time.Second)
	for {
		value, _ := m.refreshLocks.Load(registered.ID)
		if value.(*authRefreshLock).waiters.Load() == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("background job did not wait behind the active request refresh")
		default:
			runtime.Gosched()
		}
	}
	close(e.release)
	if errRefresh := <-requestDone; errRefresh != nil {
		t.Fatal(errRefresh)
	}
	if errRefresh := <-backgroundDone; errRefresh != nil {
		t.Fatal(errRefresh)
	}
	if e.calls.Load() > 1 {
		second := <-e.entered
		expiry, _ := second.OuterExpirationTime()
		_, _, need := CodexOuterNeedsRefresh(second, time.Now())
		t.Logf("second refresh received new access=%v new refresh=%v rejected=%q expiry=%s need=%v NextRefreshAfter=%s", second.Metadata["access_token"] == e.newJWT, second.Metadata["refresh_token"] == "new-grant", second.RejectedAccessToken, expiry, need, second.NextRefreshAfter)
	}
	current, _ := m.GetByID(registered.ID)
	if m.shouldRefresh(current, time.Now()) || !current.NextRefreshAfter.IsZero() {
		t.Fatal("completed stale job did not restore the fresh credential schedule")
	}
	if current.Metadata["client_id"] != "operator-client" || current.Metadata["device_id"] != "operator-device" {
		t.Fatal("concurrent metadata was lost during refresh")
	}
	if got := e.calls.Load(); got != 1 {
		t.Fatalf("executor refresh calls=%d, want 1 after queued background job observes the completed request refresh", got)
	}
}

func TestCodexQueuedBackgroundRefreshPreservesRenewalReasons(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name          string
		modify        func(*Auth)
		force         bool
		request401    bool
		withoutJob    bool
		newBackoff    bool
		wantCalls     int32
		wantErrorCode string
	}{
		{name: "stale_job_fresh_tokens", wantCalls: 0},
		{name: "pending_marker_is_not_a_real_backoff", wantCalls: 1, modify: func(a *Auth) {
			a.Metadata["access_token"] = makeIssue6742JWT(now.Add(-time.Hour))
		}},
		{name: "siwc_due_with_fresh_outer", wantCalls: 1, modify: func(a *Auth) {
			a.Metadata["siwc"] = map[string]any{"access_token": "siwc-access", "refresh_token": "siwc-grant", "client_id": "siwc-client", "expires_at": now.Add(-time.Hour).Format(time.RFC3339)}
		}},
		{name: "explicit_force", force: true, wantCalls: 1},
		{name: "request_401", request401: true, wantCalls: 1},
		{name: "unscheduled_refresh_keeps_existing_semantics", withoutJob: true, wantCalls: 1},
		{name: "new_backoff_is_preserved", newBackoff: true, wantCalls: 0, modify: func(a *Auth) {
			a.Metadata["access_token"] = makeIssue6742JWT(now.Add(-time.Hour))
		}},
		{name: "unknown_result_does_not_replay_grant", wantCalls: 0, wantErrorCode: "refresh_outcome_unknown", modify: func(a *Auth) {
			a.RejectedRefreshToken = "old-grant"
			a.RequiresSignIn = true
			a.RefreshError = &Error{Code: "refresh_outcome_unknown", HTTPStatus: http.StatusServiceUnavailable, Message: "refresh outcome unknown"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := withBackgroundRefresh(context.Background())
			if tc.force {
				ctx = WithForceRefresh(ctx)
			}
			e := &codexQueuedRefreshExecutor{schedulerProviderTestExecutor: schedulerProviderTestExecutor{provider: "codex"}, entered: make(chan *Auth, 2), release: make(chan struct{}), newJWT: makeIssue6742JWT(time.Date(2099, 2, 1, 0, 0, 0, 0, time.UTC))}
			close(e.release)
			m := NewManager(nil, nil, nil)
			m.RegisterExecutor(e)
			a := &Auth{ID: t.Name(), Provider: "codex", Status: StatusActive, Metadata: map[string]any{"type": "codex", "codex_convergence_mode": "device", "access_token": makeIssue6742JWT(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)), "refresh_token": "old-grant", "expired": "2099-01-01T00:00:00Z"}}
			if tc.modify != nil {
				tc.modify(a)
			}
			registered, err := m.Register(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			var job *authRefreshJob
			if !tc.withoutJob {
				loop := newAuthAutoRefreshLoop(m, time.Minute, 1)
				job = m.markRefreshPending(loop, registered.ID, registered.RegistrationEpoch, now)
				if job == nil || !m.beginRefreshJob(ctx, job) {
					t.Fatal("failed to prepare scheduled background job")
				}
			}
			backoff := now.Add(3 * time.Hour)
			if tc.newBackoff {
				m.mu.Lock()
				m.auths[registered.ID].NextRefreshAfter = backoff
				m.mu.Unlock()
			}
			failedAccess := ""
			if tc.request401 {
				failedAccess = a.Metadata["access_token"].(string)
			}
			_, errRefresh := m.refreshAuthForRequestAtEpoch(ctx, registered.ID, failedAccess, registered.RegistrationEpoch)
			if tc.wantErrorCode == "" && errRefresh != nil {
				t.Fatal(errRefresh)
			}
			if tc.wantErrorCode != "" {
				statusErr, ok := errRefresh.(*Error)
				if !ok || statusErr.Code != tc.wantErrorCode {
					t.Fatalf("refresh error=%v, want %s", errRefresh, tc.wantErrorCode)
				}
			}
			if job != nil {
				m.finishRefreshJob(job, time.Time{}, false)
			}
			if got := e.calls.Load(); got != tc.wantCalls {
				t.Fatalf("refresh calls=%d, want %d", got, tc.wantCalls)
			}
			if tc.newBackoff {
				current, _ := m.GetByID(registered.ID)
				if !current.NextRefreshAfter.Equal(backoff) {
					t.Fatal("a newer retry delay was cleared with the stale pending marker")
				}
			}
		})
	}
}

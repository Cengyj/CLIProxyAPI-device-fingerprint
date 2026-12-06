package helps

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type codexVersionTestWait struct {
	ctx   context.Context
	delay time.Duration
	wake  chan struct{}
}

type codexVersionTestClock struct {
	nanos atomic.Int64
	waits chan codexVersionTestWait
}

func newCodexVersionTestClock() *codexVersionTestClock {
	c := &codexVersionTestClock{waits: make(chan codexVersionTestWait, 16)}
	c.nanos.Store(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *codexVersionTestClock) now() time.Time { return time.Unix(0, c.nanos.Load()) }

func (c *codexVersionTestClock) wait(ctx context.Context, delay time.Duration) bool {
	w := codexVersionTestWait{ctx: ctx, delay: delay, wake: make(chan struct{})}
	select {
	case c.waits <- w:
	case <-ctx.Done():
		return false
	}
	select {
	case <-w.wake:
		return true
	case <-ctx.Done():
		return false
	}
}

func receiveCodexVersionTest[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for deterministic worker synchronization")
		var zero T
		return zero
	}
}

func receiveCodexVersionWaits(t *testing.T, clock *codexVersionTestClock, count int) []codexVersionTestWait {
	t.Helper()
	waits := make([]codexVersionTestWait, 0, count)
	for len(waits) < count {
		wait := receiveCodexVersionTest(t, clock.waits)
		if wait.ctx.Err() == nil {
			waits = append(waits, wait)
		}
	}
	return waits
}

func advanceCodexVersionWaits(t *testing.T, clock *codexVersionTestClock, waits []codexVersionTestWait, delay time.Duration) {
	t.Helper()
	clock.nanos.Add(int64(delay))
	for _, wait := range waits {
		if wait.delay != delay {
			t.Fatalf("discovery delay = %v, want %v", wait.delay, delay)
		}
		close(wait.wake)
	}
}

func codexVersionTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	return cfg
}

func codexVersionTestAuth() *coreauth.Auth {
	return &coreauth.Auth{ID: "synthetic.json", Provider: "codex", RegistrationEpoch: 1, CredentialVersion: 1,
		Metadata:   map[string]any{"access_token": "synthetic-outer-token", "account_id": "synthetic-account", "chatgpt_user_id": "synthetic-user"},
		Attributes: map[string]string{"base_url": "https://chatgpt.com/backend-api/codex"}}
}

func TestCodexClientVersionSourceOffAndExcludedNeverStartWork(t *testing.T) {
	var calls atomic.Int32
	source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
		FetchRelease: func(context.Context, *config.Config) (string, error) { calls.Add(1); return "", nil },
		FetchManifest: func(context.Context, *config.Config, *coreauth.Auth, string) ([]byte, error) {
			calls.Add(1)
			return nil, nil
		},
		Wait: func(context.Context, time.Duration) bool { calls.Add(1); return false },
	})
	defer source.Stop()
	tests := []struct {
		name string
		edit func(*config.Config, *coreauth.Auth)
		siwc bool
	}{
		{name: "off", edit: func(c *config.Config, _ *coreauth.Auth) {
			c.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
		}},
		{name: "unset", edit: func(c *config.Config, _ *coreauth.Auth) { c.Codex.IdentityConvergence.Mode = "" }},
		{name: "credential_off", edit: func(_ *config.Config, a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }},
		{name: "credential_invalid", edit: func(_ *config.Config, a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = true }},
		{name: "api_key", edit: func(_ *config.Config, a *coreauth.Auth) { a.Attributes["api_key"] = "synthetic-key" }},
		{name: "actual_siwc", siwc: true},
		{name: "disabled", edit: func(_ *config.Config, a *coreauth.Auth) { a.Disabled = true }},
		{name: "missing_outer", edit: func(_ *config.Config, a *coreauth.Auth) {
			delete(a.Metadata, "access_token")
			a.Metadata["siwc"] = map[string]any{"access_token": "synthetic-nested"}
		}},
		{name: "no_id", edit: func(_ *config.Config, a *coreauth.Auth) { a.ID = "" }},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, auth := codexVersionTestConfig(), codexVersionTestAuth()
			if tt.edit != nil {
				tt.edit(cfg, auth)
			}
			source.Reconcile(uint64(i+1), cfg, []CodexClientVersionInput{{Auth: auth, UseSIWC: tt.siwc}})
			if calls.Load() != 0 || source.job != nil || source.Snapshot().Diagnostics().Active {
				t.Fatal("excluded branch created discovery work")
			}
		})
	}
	if source.Snapshot().Required("unknown") != "0.159.1" || source.Snapshot().Carrier("") != "gpt-5.5" {
		t.Fatal("cold snapshot defaults changed")
	}
}

func TestCodexClientVersionSourceScheduleMonotonicAndImmutable(t *testing.T) {
	clock := newCodexVersionTestClock()
	var releases, manifests atomic.Int32
	source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
		Now: clock.now, Wait: clock.wait,
		FetchRelease: func(context.Context, *config.Config) (string, error) {
			switch releases.Add(1) {
			case 1:
				return "rust-v0.150.0", nil
			case 2:
				return "0.140.0", nil
			default:
				return "", errors.New("synthetic failure")
			}
		},
		FetchManifest: func(_ context.Context, _ *config.Config, _ *coreauth.Auth, version string) ([]byte, error) {
			if version != "0.180.0" {
				t.Errorf("manifest version = %q", version)
			}
			switch manifests.Add(1) {
			case 1:
				return []byte(`{"data":[{"slug":"gpt-next","minimal_client_version":"0.190.0"},{"slug":"GPT-5.5"}]}`), nil
			case 2:
				return []byte(`{"models":[{"slug":"gpt-next","minimal_client_version":"0.160.0"}]}`), nil
			default:
				return nil, errors.New("synthetic failure")
			}
		},
	})
	defer source.Stop()
	cfg, auth := codexVersionTestConfig(), codexVersionTestAuth()
	inputs := []CodexClientVersionInput{{Auth: auth}}
	source.Reconcile(1, cfg, inputs)
	firstWaits := receiveCodexVersionWaits(t, clock, 2)
	first := source.Snapshot()
	if first.Official() != "0.150.0" || first.Required(" GPT-NEXT ") != "0.190.0" || first.Carrier("") != "GPT-5.5" {
		t.Fatalf("first snapshot = %+v", first)
	}
	candidates := first.Candidates()
	candidates[0] = "caller-mutation"
	if source.Snapshot().Candidates()[0] != "gpt-next" {
		t.Fatal("caller mutated shared snapshot")
	}
	source.Reconcile(1, cfg, inputs)
	source.Reconcile(2, cfg, inputs)
	if releases.Load() != 1 || manifests.Load() != 1 {
		t.Fatal("identical view restarted discovery")
	}
	advanceCodexVersionWaits(t, clock, firstWaits, 30*time.Minute)
	secondWaits := receiveCodexVersionWaits(t, clock, 2)
	second := source.Snapshot()
	if second.Official() != "0.150.0" || second.Minimum("gpt-next") != "0.190.0" || second.Carrier("") != "gpt-next" || second.Diagnostics().OfficialFetchedAt != clock.now() {
		t.Fatalf("lower values replaced trusted version data: %+v", second)
	}
	if first.Carrier("") != "GPT-5.5" || len(first.Candidates()) != 2 {
		t.Fatal("old snapshot changed after publication")
	}
	advanceCodexVersionWaits(t, clock, secondWaits, 30*time.Minute)
	thirdWaits := receiveCodexVersionWaits(t, clock, 2)
	third := source.Snapshot()
	if thirdWaits[0].delay != 5*time.Minute || thirdWaits[1].delay != 5*time.Minute || third.Diagnostics().ReleaseStatus != "fetch_failed" || third.Diagnostics().ManifestStatus != "fetch_failed" || third.Diagnostics().OfficialFetchedAt != second.Diagnostics().OfficialFetchedAt || third.Official() != second.Official() || third.Carrier("") != second.Carrier("") {
		t.Fatalf("failure changed successful data or refresh clock: %+v, waits %v", third, thirdWaits)
	}
}

func TestCodexClientVersionSourceMalformedFeedsPreserveKnownVersions(t *testing.T) {
	for _, tt := range []struct{ name, release, manifest string }{
		{"dot", ".", `{"data":[{"slug":"gpt-known","minimal_client_version":"."},{"slug":"gpt-new","minimal_client_version":"."}]}`},
		{"empty_segment", "rust-v9..2", `{"data":[{"slug":"gpt-known","minimal_client_version":"9..2"},{"slug":"gpt-new","minimal_client_version":"9..2"}]}`},
		{"trailing_dot", "v9.2.", `{"data":[{"slug":"gpt-known","minimal_client_version":"9.2."},{"slug":"gpt-new","minimal_client_version":"9.2."}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock := newCodexVersionTestClock()
			var releases, manifests atomic.Int32
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
				Now: clock.now, Wait: clock.wait,
				FetchRelease: func(context.Context, *config.Config) (string, error) {
					if releases.Add(1) == 1 {
						return "rust-v0.150.0", nil
					}
					return tt.release, nil
				},
				FetchManifest: func(context.Context, *config.Config, *coreauth.Auth, string) ([]byte, error) {
					if manifests.Add(1) == 1 {
						return []byte(`{"data":[{"slug":"gpt-known","minimal_client_version":"0.190.0"}]}`), nil
					}
					return []byte(tt.manifest), nil
				},
			})
			defer source.Stop()
			source.Reconcile(1, codexVersionTestConfig(), []CodexClientVersionInput{{Auth: codexVersionTestAuth()}})
			firstWaits := receiveCodexVersionWaits(t, clock, 2)
			first := source.Snapshot()
			if first.Official() != "0.150.0" || first.Minimum("gpt-known") != "0.190.0" {
				t.Fatalf("valid initial feeds were not published: %+v", first)
			}
			advanceCodexVersionWaits(t, clock, firstWaits, 30*time.Minute)
			secondWaits := receiveCodexVersionWaits(t, clock, 2)
			got := source.Snapshot()
			if releases.Load() != 2 || manifests.Load() != 2 || got.Official() != "0.150.0" || got.Minimum("gpt-known") != "0.190.0" || got.Minimum("gpt-new") != "" {
				t.Fatalf("malformed versions replaced known data or entered new minimums: %+v", got)
			}
			if !slices.Equal(got.Candidates(), []string{"gpt-known", "gpt-new"}) || got.Required("gpt-new") != "0.150.0" {
				t.Fatalf("invalid minimum hid an otherwise usable model: %+v", got)
			}
			if got.Diagnostics().ReleaseStatus != "invalid_release" || got.Diagnostics().ManifestStatus != "ready" || got.Diagnostics().OfficialFetchedAt != first.Diagnostics().OfficialFetchedAt || got.Diagnostics().ManifestFetchedAt != clock.now() {
				t.Fatalf("malformed feed diagnostics or successful timestamps changed: %+v", got.Diagnostics())
			}
			delays := []time.Duration{secondWaits[0].delay, secondWaits[1].delay}
			slices.Sort(delays)
			if !slices.Equal(delays, []time.Duration{5 * time.Minute, 30 * time.Minute}) {
				t.Fatalf("invalid release and valid model list schedules = %v", delays)
			}
			if first.Official() != "0.150.0" || len(first.Candidates()) != 1 {
				t.Fatal("later malformed feeds mutated the request's retained snapshot")
			}
		})
	}
}

func TestCodexClientVersionSourceColdMalformedFeedsUseEmergencyFloor(t *testing.T) {
	clock := newCodexVersionTestClock()
	source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
		Now: clock.now, Wait: clock.wait,
		FetchRelease: func(context.Context, *config.Config) (string, error) { return "rust-v1..2", nil },
		FetchManifest: func(context.Context, *config.Config, *coreauth.Auth, string) ([]byte, error) {
			return []byte(`{"data":[{"slug":"gpt-dot","minimal_client_version":"."},{"slug":"gpt-empty-segment","minimal_client_version":"9..2"},{"slug":"gpt-trailing-dot","minimal_client_version":"9.2."}]}`), nil
		},
	})
	defer source.Stop()
	source.Reconcile(1, codexVersionTestConfig(), []CodexClientVersionInput{{Auth: codexVersionTestAuth()}})
	receiveCodexVersionWaits(t, clock, 2)
	got := source.Snapshot()
	wantModels := []string{"gpt-dot", "gpt-empty-segment", "gpt-trailing-dot"}
	if got.Official() != "" || !slices.Equal(got.Candidates(), wantModels) || got.Diagnostics().ReleaseStatus != "invalid_release" || got.Diagnostics().ManifestStatus != "ready" || !got.Diagnostics().OfficialFetchedAt.IsZero() {
		t.Fatalf("cold malformed feeds yielded an invalid snapshot: %+v", got)
	}
	for _, model := range append(wantModels, "unknown") {
		if got.Minimum(model) != "" || got.Required(model) != "0.159.1" {
			t.Fatalf("cold requirement for %s = %q, minimum %q", model, got.Required(model), got.Minimum(model))
		}
	}
}

func TestCodexClientVersionSourceCancelAndGenerationFence(t *testing.T) {
	for _, phase := range []string{"release", "manifest"} {
		t.Run(phase, func(t *testing.T) {
			clock := newCodexVersionTestClock()
			started := make(chan context.Context, 1)
			allowOld := make(chan struct{})
			var releases, manifests atomic.Int32
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
				Now: clock.now, Wait: clock.wait,
				FetchRelease: func(ctx context.Context, _ *config.Config) (string, error) {
					if releases.Add(1) == 1 && phase == "release" {
						started <- ctx
						<-allowOld // Deliberately simulate a fetcher ignoring cancellation.
						return "9.999.0", nil
					}
					return "0.200.0", nil
				},
				FetchManifest: func(ctx context.Context, _ *config.Config, _ *coreauth.Auth, _ string) ([]byte, error) {
					if manifests.Add(1) == 1 && phase == "manifest" {
						started <- ctx
						<-allowOld
						return []byte(`{"data":[{"id":"gpt-stale","minimal_client_version":"9.999.0"}]}`), nil
					}
					return []byte(`{"data":[{"id":"gpt-current","minimal_client_version":"0.210.0"}]}`), nil
				},
			})
			cfg, auth := codexVersionTestConfig(), codexVersionTestAuth()
			cfg.CodexHeaderDefaults.Version = "0.220.0"
			source.Reconcile(1, cfg, []CodexClientVersionInput{{Auth: auth}})
			oldCtx := receiveCodexVersionTest(t, started)
			source.Invalidate(2)
			receiveCodexVersionTest(t, oldCtx.Done())
			if source.Snapshot().Diagnostics().Active {
				t.Fatal("invalidated worker remains active")
			}
			source.Reconcile(1, cfg, []CodexClientVersionInput{{Auth: auth}})
			if source.Snapshot().Diagnostics().Active {
				t.Fatal("old generation revived work")
			}
			auth.Metadata["account_id"] = "new-subject-same-id"
			auth.Metadata["access_token"] = "new-synthetic-token"
			source.Reconcile(2, cfg, []CodexClientVersionInput{{Auth: auth}})
			receiveCodexVersionWaits(t, clock, 2)
			source.Reconcile(3, cfg, nil) // Removal cancels the current worker immediately.
			close(allowOld)
			source.Stop()
			got := source.Snapshot()
			if got.Official() != "0.200.0" || got.Minimum("gpt-stale") != "" || got.Minimum("gpt-current") != "0.210.0" || got.Carrier("") != "gpt-current" || got.Diagnostics().Active {
				t.Fatalf("stale canceled result escaped the fence: %+v", got)
			}
			source.Reconcile(100, cfg, []CodexClientVersionInput{{Auth: auth}})
			if source.Snapshot().Diagnostics().Active {
				t.Fatal("stopped source restarted")
			}
		})
	}
}

func TestCodexClientVersionSourceColdEnableClonesAndCandidateFallback(t *testing.T) {
	clock := newCodexVersionTestClock()
	allowRelease := make(chan struct{})
	var attempted []string
	source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
		Now: clock.now, Wait: clock.wait,
		FetchRelease: func(ctx context.Context, cfg *config.Config) (string, error) {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-allowRelease:
			}
			if cfg.CodexHeaderDefaults.UserAgent != "codex_cli_rs/0.220.0" {
				t.Errorf("config snapshot mutated: %q", cfg.CodexHeaderDefaults.UserAgent)
			}
			return "0.200.0", nil
		},
		FetchManifest: func(_ context.Context, _ *config.Config, auth *coreauth.Auth, version string) ([]byte, error) {
			attempted = append(attempted, auth.ID)
			if version != "0.220.0" || codexVersionMetadata(auth, "access_token") != "synthetic-outer-token" {
				t.Error("manifest observed mutable caller input")
			}
			if auth.ID == "a.json" {
				return nil, errors.New("synthetic rejection")
			}
			return []byte(`[{"slug":"gpt-new"}]`), nil
		},
	})
	defer source.Stop()
	source.Reconcile(1, &config.Config{}, nil)
	cfg, a, b := codexVersionTestConfig(), codexVersionTestAuth(), codexVersionTestAuth()
	cfg.CodexHeaderDefaults.UserAgent = "codex_cli_rs/0.220.0"
	a.ID, b.ID = "a.json", "b.json"
	b.Metadata["use_siwc"] = true
	b.Metadata["siwc"] = map[string]any{"access_token": "nested-token-not-used"}
	source.Reconcile(2, cfg, []CodexClientVersionInput{{Auth: b}, {Auth: a}})
	cfg.CodexHeaderDefaults.UserAgent = "mutated-after-reconcile"
	a.Metadata["access_token"], b.Metadata["access_token"] = "mutated", "mutated"
	close(allowRelease)
	receiveCodexVersionWaits(t, clock, 2)
	if !slices.Equal(attempted, []string{"a.json", "b.json"}) || source.Snapshot().Diagnostics().ManifestAuthID != "b.json" || source.Snapshot().Carrier(" user-override ") != "user-override" {
		t.Fatalf("candidate fallback or explicit override changed: %v %+v", attempted, source.Snapshot())
	}
}

func TestCodexClientVersionSourceCandidatesUseReferenceHealthOrderAndBudget(t *testing.T) {
	for _, tt := range []struct {
		name     string
		healthy  []string
		degraded []string
		want     []string
	}{
		{name: "healthy_before_earlier_ids", healthy: []string{"f.json", "c.json"}, degraded: []string{"b.json", "a.json"}, want: []string{"c.json", "f.json", "a.json"}},
		{name: "only_first_three_healthy", healthy: []string{"f.json", "c.json", "d.json", "e.json"}, degraded: []string{"a.json"}, want: []string{"c.json", "d.json", "e.json"}},
		{name: "degraded_pool_remains_eligible", degraded: []string{"d.json", "b.json", "c.json", "a.json"}, want: []string{"a.json", "b.json", "c.json"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock := newCodexVersionTestClock()
			var attempts []string
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
				Now: clock.now, Wait: clock.wait,
				FetchRelease: func(context.Context, *config.Config) (string, error) { return "0.170.0", nil },
				FetchManifest: func(_ context.Context, _ *config.Config, auth *coreauth.Auth, _ string) ([]byte, error) {
					attempts = append(attempts, auth.ID)
					return nil, errors.New("synthetic manifest failure")
				},
			})
			defer source.Stop()
			var inputs []CodexClientVersionInput
			for _, id := range tt.healthy {
				auth := codexVersionTestAuth()
				auth.ID = id
				inputs = append(inputs, CodexClientVersionInput{Auth: auth})
			}
			for _, id := range tt.degraded {
				auth := codexVersionTestAuth()
				auth.ID, auth.Unavailable = id, true
				inputs = append(inputs, CodexClientVersionInput{Auth: auth})
			}
			source.Reconcile(1, codexVersionTestConfig(), inputs)
			receiveCodexVersionWaits(t, clock, 2)
			if !slices.Equal(attempts, tt.want) || source.Snapshot().Diagnostics().ManifestStatus != "fetch_failed" {
				t.Fatalf("candidate attempts = %v, want %v", attempts, tt.want)
			}
		})
	}
}

func TestCodexClientVersionSourceConcurrentReadsAndParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	clock := newCodexVersionTestClock()
	source := NewCodexClientVersionSource(ctx, CodexClientVersionSourceOptions{
		Now: clock.now, Wait: clock.wait,
		FetchRelease: func(context.Context, *config.Config) (string, error) { return "0.200.0", nil },
		FetchManifest: func(context.Context, *config.Config, *coreauth.Auth, string) ([]byte, error) {
			return []byte(`{"items":[{"id":"gpt-5.5","minimal_client_version":"0.210.0"}]}`), nil
		},
	})
	cfg, auth := codexVersionTestConfig(), codexVersionTestAuth()
	cfg.CodexHeaderDefaults.Version = "0.220.0"
	source.Reconcile(1, cfg, []CodexClientVersionInput{{Auth: auth}})
	waits := receiveCodexVersionWaits(t, clock, 2)
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for range 2000 {
				snapshot := source.Snapshot()
				_ = snapshot.Required("gpt-5.5")
				_ = snapshot.Carrier("")
				_ = snapshot.Candidates()
				_ = snapshot.Diagnostics()
			}
		})
	}
	advanceCodexVersionWaits(t, clock, waits, 30*time.Minute)
	receiveCodexVersionWaits(t, clock, 2)
	readers.Wait()
	cancel()
	source.Stop()
	if source.Snapshot().Diagnostics().Active {
		t.Fatal("parent cancellation did not stop worker")
	}
}

func TestCodexClientVersionSourceStalledBodyDoesNotBlockOtherFeed(t *testing.T) {
	for _, stalled := range []string{"release", "manifest"} {
		t.Run(stalled, func(t *testing.T) {
			clock := newCodexVersionTestClock()
			started, finished := make(chan struct{}), make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"incomplete":`)
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(finished)
			}))
			defer server.Close()
			readStalled := func(ctx context.Context) ([]byte, error) {
				if _, deadline := ctx.Deadline(); deadline {
					t.Error("discovery added a whole-request deadline")
				}
				req, errNew := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
				if errNew != nil {
					return nil, errNew
				}
				return readCodexVersionResponse(server.Client(), req)
			}
			var releases, manifests atomic.Int32
			source := NewCodexClientVersionSource(context.Background(), CodexClientVersionSourceOptions{
				Now: clock.now, Wait: clock.wait,
				FetchRelease: func(ctx context.Context, _ *config.Config) (string, error) {
					releases.Add(1)
					if stalled == "release" {
						_, errRead := readStalled(ctx)
						return "", errRead
					}
					return "0.200.0", nil
				},
				FetchManifest: func(ctx context.Context, _ *config.Config, _ *coreauth.Auth, _ string) ([]byte, error) {
					manifests.Add(1)
					if stalled == "manifest" {
						return readStalled(ctx)
					}
					return []byte(`{"data":[{"slug":"gpt-current","minimal_client_version":"0.210.0"}]}`), nil
				},
			})
			defer source.Stop()
			source.Reconcile(1, codexVersionTestConfig(), []CodexClientVersionInput{{Auth: codexVersionTestAuth()}})
			receiveCodexVersionTest(t, started)
			waits := receiveCodexVersionWaits(t, clock, 1)
			advanceCodexVersionWaits(t, clock, waits, 30*time.Minute)
			receiveCodexVersionWaits(t, clock, 1)
			got := source.Snapshot()
			if stalled == "release" && (releases.Load() != 1 || manifests.Load() != 2 || got.Required("gpt-current") != "0.210.0" || got.Official() != "") {
				t.Fatalf("stalled release blocked manifest refresh: %+v, release %d manifest %d", got, releases.Load(), manifests.Load())
			}
			if stalled == "manifest" && (releases.Load() != 2 || manifests.Load() != 1 || got.Official() != "0.200.0" || len(got.Candidates()) != 0) {
				t.Fatalf("stalled manifest blocked official refresh: %+v, release %d manifest %d", got, releases.Load(), manifests.Load())
			}
			stopped := make(chan struct{})
			go func() { source.Stop(); close(stopped) }()
			receiveCodexVersionTest(t, stopped)
			receiveCodexVersionTest(t, finished)
			if source.Snapshot().Diagnostics().Active {
				t.Fatal("stalled body or timer survived Stop")
			}
		})
	}
}

func TestCodexClientVersionSourceReleaseWakeCoalescesManifestChanges(t *testing.T) {
	clock := newCodexVersionTestClock()
	releaseResults := make(chan string, 1)
	manifestQueries := make(chan string, 8)
	allowFirstManifest := make(chan struct{})
	var manifests, inFlight atomic.Int32
	source := NewCodexClientVersionSource(context.Background(), CodexClientVersionSourceOptions{
		Now: clock.now, Wait: clock.wait,
		FetchRelease: func(ctx context.Context, _ *config.Config) (string, error) {
			select {
			case version := <-releaseResults:
				return version, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
		FetchManifest: func(ctx context.Context, _ *config.Config, _ *coreauth.Auth, version string) ([]byte, error) {
			if inFlight.Add(1) != 1 {
				t.Error("manifest fetches overlapped")
			}
			defer inFlight.Add(-1)
			attempt := manifests.Add(1)
			manifestQueries <- version
			if attempt == 1 {
				select {
				case <-allowFirstManifest:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return []byte(`{"data":[{"slug":"gpt-current"}]}`), nil
		},
	})
	defer source.Stop()
	source.Reconcile(1, codexVersionTestConfig(), []CodexClientVersionInput{{Auth: codexVersionTestAuth()}})
	if version := receiveCodexVersionTest(t, manifestQueries); version != "0.180.0" {
		t.Fatalf("cold manifest waited for official feed: %q", version)
	}
	var releaseWaits []codexVersionTestWait
	for _, version := range []string{"0.200.0", "0.210.0", "0.220.0"} {
		if len(releaseWaits) != 0 {
			advanceCodexVersionWaits(t, clock, releaseWaits, 30*time.Minute)
		}
		releaseResults <- version
		releaseWaits = receiveCodexVersionWaits(t, clock, 1)
		if source.Snapshot().Official() != version || manifests.Load() != 1 || inFlight.Load() != 1 {
			t.Fatal("release refresh disturbed the in-flight manifest")
		}
	}
	close(allowFirstManifest)
	if version := receiveCodexVersionTest(t, manifestQueries); version != "0.220.0" {
		t.Fatalf("queued changes did not coalesce to the newest query: %q", version)
	}
	manifestWaits := receiveCodexVersionWaits(t, clock, 1)
	if manifests.Load() != 2 || inFlight.Load() != 0 {
		t.Fatal("pending version updates created excess or overlapping queries")
	}
	advanceCodexVersionWaits(t, clock, releaseWaits, 30*time.Minute)
	releaseResults <- "0.230.0"
	if version := receiveCodexVersionTest(t, manifestQueries); version != "0.230.0" {
		t.Fatalf("sleeping manifest did not wake for a release change: %q", version)
	}
	receiveCodexVersionWaits(t, clock, 2)
	if manifests.Load() != 3 || manifestWaits[0].ctx.Err() == nil {
		t.Fatal("release change did not replace the scheduled manifest wait exactly once")
	}
}

func TestCodexClientVersionManifestTypedRules(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		models     []string
		minimum    string
		bad        bool
	}{
		{name: "slug_priority_and_first_duplicate", body: `{"data":[{"id":"opaque","slug":" GPT-New ","name":"label","minimal_client_version":"v0.190.0"},{"id":"gpt-new","minimal_client_version":"9.0"}]}`, models: []string{"GPT-New"}, minimum: "0.190.0"},
		{name: "array_name_fallback", body: `[{"name":"gpt-new","minimal_client_version":"0.170.0"}]`, models: []string{"gpt-new"}, minimum: "0.170.0"},
		{name: "items_after_empty_lists", body: `{"data":[],"models":[],"items":[{"id":"gpt-new"}]}`, models: []string{"gpt-new"}},
		{name: "first_list_wins", body: `{"data":[{"id":"gpt-new"}],"models":[{"id":"other"}]}`, models: []string{"gpt-new"}},
		{name: "invalid_minimum_ignored", body: `{"models":[{"id":"gpt-new","minimal_client_version":"0.2rc1"}]}`, models: []string{"gpt-new"}},
		{name: "minimum_wrong_type", body: `{"models":[{"id":"gpt-new","minimal_client_version":7}]}`, bad: true},
		{name: "known_field_wrong_type", body: `{"data":[{"id":"gpt-new","created":"yesterday"}]}`, bad: true},
		{name: "raw_fields_do_not_break_typed", body: `{"data":[{"id":"gpt-new","supported_reasoning_levels":7,"context_window":true}]}`, models: []string{"gpt-new"}},
		{name: "loose_is_not_live_discovery", body: `{"arbitrary":{"id":"gpt-new","minimal_client_version":"9.0"}}`, bad: true},
		{name: "empty", body: `{"data":[]}`, bad: true},
		{name: "no_valid_id", body: `{"data":[{}],"models":[{"id":"gpt-new"}]}`, bad: true},
		{name: "malformed", body: `{`, bad: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			models, minimums, errParse := parseCodexVersionManifest([]byte(tt.body))
			if (errParse != nil) != tt.bad || !slices.Equal(models, tt.models) || minimums["gpt-new"] != tt.minimum {
				t.Fatalf("parse = %v %v %v", models, minimums, errParse)
			}
		})
	}
	if got := codexVersionCarrierCandidates([]string{"gpt-spark", "AUTO-REVIEW", " gpt-next ", "gpt-5.5"}); !slices.Equal(got, []string{"gpt-next", "gpt-5.5"}) {
		t.Fatalf("candidates = %v", got)
	}
}

func TestCodexClientVersionManifestQueryVersionPrecedence(t *testing.T) {
	// Literal expected values cover selected-profile Version -> UA -> official
	// maximum -> manifest floor. Invalid bundles cannot supply a discovery version.
	for _, tt := range []struct {
		name, version, userAgent, official, want string
		nilConfig                                bool
	}{
		{name: "nil_config_cold", nilConfig: true, want: "0.180.0"},
		{name: "nil_config_official", nilConfig: true, official: "0.210.0", want: "0.210.0"},
		{name: "empty_config_cold", want: "0.180.0"},
		{name: "explicit_version", version: "0.210.0", want: "0.210.0"},
		{name: "version_trim", version: "  0.210.0  ", want: "0.210.0"},
		{name: "version_precedes_newer_ua", version: "0.210.0", userAgent: "codex_cli_rs/0.900.0", want: "0.210.0"},
		{name: "low_version_blocks_newer_ua", version: "0.170.0", userAgent: "codex_cli_rs/0.900.0", want: "0.180.0"},
		{name: "empty_version_uses_ua", userAgent: "codex_cli_rs/0.240.0", want: "0.240.0"},
		{name: "whitespace_version_uses_ua", version: " \t\n ", userAgent: "codex_cli_rs/0.240.0", want: "0.240.0"},
		{name: "unknown_ua_uses_floor", userAgent: "custom/0.900.0", want: "0.180.0"},
		{name: "old_ua_prefix_ignored", userAgent: "codex_cli_rs/0.1180.9", want: "0.180.0"},
		{name: "explicit_old_prefix_not_ignored", version: "0.1180.9", userAgent: "codex_cli_rs/0.900.0", want: "0.1180.9"},
		{name: "official_above_static", version: "0.210.0", official: "0.240.0", want: "0.240.0"},
		{name: "static_above_official", version: "0.240.0", official: "0.210.0", want: "0.240.0"},
		{name: "official_above_ua", userAgent: "codex-tui/0.210.0", official: "0.240.0", want: "0.240.0"},
		{name: "ua_above_official", userAgent: "codex-tui/0.240.0", official: "0.210.0", want: "0.240.0"},
		{name: "official_below_floor", official: "0.150.0", want: "0.180.0"},
		{name: "invalid_static_blocks_ua", version: "garbage", userAgent: "codex_cli_rs/0.900.0", want: "0.180.0"},
		{name: "invalid_static_official_recovers", version: "garbage", userAgent: "codex_cli_rs/0.900.0", official: "0.210.0", want: "0.210.0"},
		{name: "static_prerelease_is_not_feed_normalized", version: "0.210rc1", want: "0.210rc1"},
		{name: "same_numeric_official_keeps_static", version: "0.210rc1", official: "0.210.0", want: "0.210rc1"},
		{name: "newer_official_replaces_static_suffix", version: "0.210rc1", official: "0.210.1", want: "0.210.1"},
		{name: "static_v_tag_is_not_stripped", version: "v0.210.0", want: "v0.210.0"},
		{name: "static_invalid_minor_leading_digit", version: "1.invalid", want: "1.invalid"},
		{name: "static_empty_segments_preserved", version: "0..200", want: "0.180.0"},
		{name: "static_at_floor_preserves_shape", version: "0.180", want: "0.180"},
		{name: "static_overflow_segment_compares_zero", version: "0.99999999999999999999999999999999999999.0", userAgent: "codex_cli_rs/0.900.0", want: "0.180.0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cfg *config.Config
			if !tt.nilConfig {
				cfg = &config.Config{}
				cfg.CodexHeaderDefaults.Version = tt.version
				cfg.CodexHeaderDefaults.UserAgent = tt.userAgent
			}
			if got := codexVersionManifestClient(cfg, tt.official); got != tt.want {
				t.Fatalf("manifest client_version = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCodexClientVersionSourceManifestUsesSelectedProfile(t *testing.T) {
	for _, tt := range []struct {
		name     string
		defaults config.CodexHeaderDefaults
		want     string
	}{
		{"exec_ua_only", config.CodexHeaderDefaults{UserAgent: "codex_exec/0.300.0 (Linux) review"}, "0.300.0"},
		{"exec_origin_only", config.CodexHeaderDefaults{Originator: "codex_exec", Version: "0.300.0"}, "0.300.0"},
		{"explicit_version_precedes_exec_ua", config.CodexHeaderDefaults{UserAgent: "codex_exec/9.8.7 review", Version: "0.210.0"}, "0.210.0"},
		{"version_only", config.CodexHeaderDefaults{Version: "0.300.0"}, "0.300.0"},
		{"conflicting_product_and_version", config.CodexHeaderDefaults{UserAgent: "codex_exec/9.8.7 review", Originator: "codex_vscode", Version: "9.9.0"}, "0.180.0"},
		{"unknown_origin", config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/9.8.7 review", Originator: "codex_future"}, "0.180.0"},
		{"unknown_origin_version_only", config.CodexHeaderDefaults{Originator: "codex_future", Version: "9.8.7"}, "0.180.0"},
		{"browser_version_is_not_codex", config.CodexHeaderDefaults{UserAgent: "Mozilla/5.0 Chrome/131.0.0.0 (Codex Desktop; 26.0)"}, "0.180.0"},
		{"desktop_explicit_version", config.CodexHeaderDefaults{UserAgent: "Mozilla/5.0 Chrome/131.0.0.0 (Codex Desktop; 26.0)", Version: "0.300.0"}, "0.300.0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock := newCodexVersionTestClock()
			requests := make(chan *http.Request, 2)
			rt := codexVersionTestTransport(func(req *http.Request) (*http.Response, error) {
				requests <- req.Clone(req.Context())
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"slug":"gpt-current"}]}`))}, nil
			})
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
				Now: clock.now, Wait: clock.wait,
				FetchRelease: func(context.Context, *config.Config) (string, error) { return "0.170.0", nil },
				WithAuthTransport: func(ctx context.Context, _ *coreauth.Auth) context.Context {
					return context.WithValue(ctx, "cliproxy.roundtripper", http.RoundTripper(rt))
				},
			})
			defer source.Stop()
			cfg := codexVersionTestConfig()
			cfg.CodexHeaderDefaults = tt.defaults
			source.Reconcile(1, cfg, []CodexClientVersionInput{{Auth: codexVersionTestAuth()}})
			receiveCodexVersionWaits(t, clock, 2)
			req := receiveCodexVersionTest(t, requests)
			if req.URL.Query().Get("client_version") != tt.want || req.Header.Get("Version") != tt.want || req.Header.Get("User-Agent") != "codex_cli_rs/"+tt.want || req.Header.Get("Originator") != "codex_cli_rs" {
				t.Fatalf("manifest used the discarded or wrong product version: url=%s headers=%v, want %q", req.URL, req.Header, tt.want)
			}
			if len(requests) != 0 || source.Snapshot().Diagnostics().ManifestStatus != "ready" || !slices.Equal(source.Snapshot().Candidates(), []string{"gpt-current"}) {
				t.Fatal("selected-profile discovery did not finish once with its model candidates")
			}
		})
	}
}

type codexVersionTestTransport func(*http.Request) (*http.Response, error)

func (f codexVersionTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCodexClientVersionSourceHTTPRequestsUseExistingTransport(t *testing.T) {
	var requests []*http.Request
	rt := codexVersionTestTransport(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.Clone(req.Context()))
		if _, deadline := req.Context().Deadline(); deadline {
			t.Error("source introduced a whole-request deadline")
		}
		body := `{"tag_name":"rust-v0.210.0","prerelease":false}`
		if req.URL.Host == "chatgpt.com" {
			body = `{"data":[{"slug":"gpt-new"}]}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", http.RoundTripper(rt))
	version, errFetch := fetchCodexOfficialRelease(ctx, &config.Config{})
	if errFetch != nil || version != "rust-v0.210.0" {
		t.Fatalf("release = %q %v", version, errFetch)
	}
	var withTransport atomic.Int32
	source := NewCodexClientVersionSource(context.Background(), CodexClientVersionSourceOptions{WithAuthTransport: func(ctx context.Context, _ *coreauth.Auth) context.Context {
		withTransport.Add(1)
		return context.WithValue(ctx, "cliproxy.roundtripper", http.RoundTripper(rt))
	}})
	defer source.Stop()
	body, errFetch := source.fetchManifest(context.Background(), &config.Config{}, codexVersionTestAuth(), "0.210.0")
	if errFetch != nil || len(body) == 0 || withTransport.Load() != 1 || len(requests) != 2 {
		t.Fatalf("manifest = %s %v, requests %d", body, errFetch, len(requests))
	}
	release, manifest := requests[0], requests[1]
	if release.URL.String() != codexOfficialReleaseURL || release.Header.Get("Authorization") != "" || release.Header.Get("Accept") != "application/vnd.github+json" || release.Header.Get("User-Agent") != "clirelay" {
		t.Fatal("release request contains incorrect credentials or headers")
	}
	if manifest.URL.String() != "https://chatgpt.com/backend-api/codex/models?client_version=0.210.0" || manifest.Header.Get("Authorization") != "Bearer synthetic-outer-token" || manifest.Header.Get("Chatgpt-Account-Id") != "synthetic-account" || manifest.Header.Get("Version") != "0.210.0" || manifest.Header.Get("User-Agent") != "codex_cli_rs/0.210.0" || manifest.Header.Get("Originator") != "codex_cli_rs" {
		t.Fatal("manifest headers or endpoint do not match the reference probe")
	}
}

func TestCodexClientVersionSourceManifestUsesTrustedAccountAliases(t *testing.T) {
	for _, tt := range []struct {
		name     string
		metadata map[string]any
		fallback string
		want     string
	}{
		{name: "canonical", metadata: map[string]any{"account_id": " account-A "}, want: "account-A"},
		{name: "canonical_precedes_aliases", metadata: map[string]any{"account_id": "account-A", "accountId": "account-B", "chatgpt_account_id": "account-C"}, fallback: "account-D", want: "account-A"},
		{name: "camel_alias", metadata: map[string]any{"accountId": " account-B "}, want: "account-B"},
		{name: "chatgpt_alias", metadata: map[string]any{"chatgpt_account_id": " account-C "}, want: "account-C"},
		{name: "alias_precedes_stale_attribute", metadata: map[string]any{"accountId": "account-B", "chatgpt_account_id": "account-C"}, fallback: "account-A", want: "account-B"},
		{name: "empty_values_fall_through", metadata: map[string]any{"account_id": " \t", "accountId": "", "chatgpt_account_id": "account-C"}, fallback: "account-A", want: "account-C"},
		{name: "non_strings_fall_through", metadata: map[string]any{"account_id": nil, "accountId": 7, "chatgpt_account_id": "account-C"}, fallback: "account-A", want: "account-C"},
		{name: "existing_attribute_fallback", metadata: map[string]any{"account_id": "", "accountId": nil}, fallback: " account-D ", want: "account-D"},
		{name: "no_account", metadata: map[string]any{}, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests := make(chan *http.Request, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Clone(r.Context())
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"data":[{"slug":"gpt-current","minimal_client_version":"0.210.0"}]}`)
			}))
			defer server.Close()
			auth := codexVersionTestAuth()
			auth.Metadata = tt.metadata
			auth.Metadata["access_token"] = "synthetic-outer-token"
			auth.Attributes["base_url"] = server.URL + "/backend-api/codex"
			auth.Attributes["account_id"] = tt.fallback
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{})
			defer source.Stop()
			body, errFetch := source.fetchManifest(t.Context(), codexVersionTestConfig(), auth, "0.210.0")
			if errFetch != nil || len(body) == 0 {
				t.Fatalf("manifest did not complete: %v, body=%s", errFetch, body)
			}
			req := receiveCodexVersionTest(t, requests)
			t.Logf("actual manifest method=%s uri=%s account=%q want=%q", req.Method, req.RequestURI, req.Header.Get("Chatgpt-Account-Id"), tt.want)
			if req.Header.Get("Chatgpt-Account-Id") != tt.want {
				t.Errorf("manifest account=%q, want trusted metadata account %q", req.Header.Get("Chatgpt-Account-Id"), tt.want)
			}
			if req.Method != http.MethodGet || req.URL.Path != "/backend-api/codex/models" || req.URL.Query().Get("client_version") != "0.210.0" || req.Header.Get("Authorization") != "Bearer synthetic-outer-token" || req.Header.Get("Version") != "0.210.0" || len(requests) != 0 {
				t.Error("manifest endpoint, selected credential, version or send count changed")
			}
		})
	}
}

func TestCodexClientVersionSourceAliasChangesFenceStaleManifest(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(*coreauth.Auth)
	}{
		{name: "account_alias", edit: func(a *coreauth.Auth) { a.Metadata["accountId"] = "account-B" }},
		{name: "chatgpt_account_alias", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "accountId")
			a.Metadata["chatgpt_account_id"] = "account-B"
		}},
		{name: "user_alias", edit: func(a *coreauth.Auth) { a.Metadata["chatgptUserId"] = "user-B" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			auth := codexVersionTestAuth()
			delete(auth.Metadata, "account_id")
			delete(auth.Metadata, "chatgpt_user_id")
			auth.Metadata["accountId"], auth.Metadata["chatgptUserId"] = "account-A", "user-A"
			var current atomic.Pointer[coreauth.Auth]
			current.Store(auth)
			started := make(chan context.Context, 1)
			allowOld := make(chan struct{})
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
				CurrentAuth: func(id string) (*coreauth.Auth, bool) { return current.Load().Clone(), id == auth.ID },
				FetchRelease: func(ctx context.Context, _ *config.Config) (string, error) {
					<-ctx.Done()
					return "", ctx.Err()
				},
				FetchManifest: func(ctx context.Context, _ *config.Config, _ *coreauth.Auth, _ string) ([]byte, error) {
					started <- ctx
					<-allowOld // Simulate a fetcher that returns success after cancellation.
					return []byte(`{"data":[{"slug":"gpt-stale","minimal_client_version":"9.999.0"}]}`), nil
				},
				Wait: func(context.Context, time.Duration) bool { return false },
			})
			defer source.Stop()
			cfg := codexVersionTestConfig()
			source.Reconcile(1, cfg, []CodexClientVersionInput{{Auth: auth}})
			oldCtx := receiveCodexVersionTest(t, started)
			next := auth.Clone()
			tt.edit(next)
			// Hold numeric versions constant to exercise the subject guard itself.
			current.Store(next)
			source.InvalidateAuth(2, auth.ID)
			if oldCtx.Err() == nil {
				t.Error("changed trusted alias did not cancel the previous subject's manifest")
			}
			close(allowOld)
			source.wg.Wait()
			if snapshot := source.Snapshot(); snapshot.Minimum("gpt-stale") != "" || len(snapshot.Candidates()) != 0 {
				t.Errorf("previous subject's manifest was published: %+v", snapshot)
			}
		})
	}
}

func TestCodexClientVersionSourceEquivalentSubjectsKeepIdentity(t *testing.T) {
	cfg, canonical := codexVersionTestConfig(), codexVersionTestAuth()
	for _, tt := range []struct {
		name string
		edit func(*coreauth.Auth)
	}{
		{name: "equivalent_aliases", edit: func(a *coreauth.Auth) {
			a.Metadata["accountId"], a.Metadata["chatgptUserId"] = " synthetic-account ", " synthetic-user "
			delete(a.Metadata, "account_id")
			delete(a.Metadata, "chatgpt_user_id")
		}},
		{name: "ignored_lower_priority", edit: func(a *coreauth.Auth) {
			a.Metadata["accountId"], a.Metadata["chatgptUserId"] = "other-account", "other-user"
			a.Attributes["account_id"] = "other-account"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock := newCodexVersionTestClock()
			var releases, manifests atomic.Int32
			var current atomic.Pointer[coreauth.Auth]
			current.Store(canonical)
			source := NewCodexClientVersionSource(t.Context(), CodexClientVersionSourceOptions{
				Now: clock.now, Wait: clock.wait,
				CurrentAuth: func(id string) (*coreauth.Auth, bool) { return current.Load().Clone(), id == canonical.ID },
				FetchRelease: func(context.Context, *config.Config) (string, error) {
					releases.Add(1)
					return "0.170.0", nil
				},
				FetchManifest: func(context.Context, *config.Config, *coreauth.Auth, string) ([]byte, error) {
					manifests.Add(1)
					return []byte(`{"data":[{"slug":"gpt-current","minimal_client_version":"0.210.0"}]}`), nil
				},
			})
			defer source.Stop()
			source.Reconcile(1, cfg, []CodexClientVersionInput{{Auth: canonical}})
			receiveCodexVersionWaits(t, clock, 2)
			source.mu.Lock()
			previousJob := source.job
			source.mu.Unlock()
			next := canonical.Clone()
			tt.edit(next)
			current.Store(next)
			source.InvalidateAuth(2, canonical.ID)
			source.Reconcile(2, cfg, []CodexClientVersionInput{{Auth: next}})
			source.mu.Lock()
			sameJob := source.job == previousJob
			source.mu.Unlock()
			if !sameJob || previousJob.ctx.Err() != nil || releases.Load() != 1 || manifests.Load() != 1 {
				t.Error("equivalent trusted subject restarted discovery")
			}
			if snapshot := source.Snapshot(); snapshot.Minimum("gpt-current") != "0.210.0" || snapshot.Diagnostics().Generation != 2 {
				t.Error("equivalent subject changed the known snapshot or failed to advance lifecycle generation")
			}
		})
	}
}

func TestCodexClientVersionSourceResponseLimitsAndReleaseShapes(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		status     int
		bad        bool
		want       string
	}{
		{name: "stable", body: `{"tag_name":"v0.200.0"}`, status: 200, want: "v0.200.0"},
		{name: "prerelease", body: `{"tag_name":"v0.200.0","prerelease":true}`, status: 200},
		{name: "invalid_type", body: `{"tag_name":200}`, status: 200, bad: true},
		{name: "non_success", body: `{}`, status: 429, bad: true},
		{name: "oversized", body: strings.Repeat("x", codexVersionBodyLimit+1), status: 200, bad: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			closed := false
			rt := codexVersionTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, Body: &codexVersionTestBody{Reader: strings.NewReader(tt.body), closed: &closed}}, nil
			})
			ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", http.RoundTripper(rt))
			got, errFetch := fetchCodexOfficialRelease(ctx, nil)
			if got != tt.want || (errFetch != nil) != tt.bad || !closed {
				t.Fatalf("release = %q %v, closed %v", got, errFetch, closed)
			}
		})
	}
}

type codexVersionTestBody struct {
	io.Reader
	closed *bool
}

func (b *codexVersionTestBody) Close() error { *b.closed = true; return nil }

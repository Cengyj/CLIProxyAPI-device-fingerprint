package cliproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const reloadMemberBID = "fd5de10e-f853-4dd0-92f4-ece041b115a9"

func reloadMemberAuth(member string) *ojson.Doc {
	if member == "A" {
		return ojson.NewDocString(`{"type":"codex","access_token":"audit-a","account_id":"acc-team-1","chatgpt_user_id":"user-aaa","plan_type":"team"}`)
	}
	return ojson.NewDocString(`{"type":"codex","access_token":"audit-b","account_id":"acc-team-1","chatgpt_user_id":"user-bbb","plan_type":"team"}`)
}

const reloadRequest = `{"input":[],"prompt_cache_key":"reload-context","client_metadata":{"x-codex-installation-id":"client-device"}}`

func checkReloadWire(t *testing.T, stage string, capture serviceDeviceCapture, wantAlias, wantDevice string) {
	t.Helper()
	alias := map[string]string{"Bearer audit-a": "A", "Bearer audit-b": "B"}[capture.headers.Get("Authorization")]
	got := map[string]string{
		"stage": stage, "credential": alias, "account": capture.headers.Get("Chatgpt-Account-Id"),
		"installation":      ojson.GetBytes(capture.body, "client_metadata.x-codex-installation-id").String(),
		"turn_installation": ojson.Get(capture.headers.Get("X-Codex-Turn-Metadata"), "installation_id").String(),
		"prompt_cache_key":  ojson.GetBytes(capture.body, "prompt_cache_key").String(),
	}
	line, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("RELOAD_WIRE %s", line)
	if alias != wantAlias || got["account"] != "acc-team-1" || got["installation"] != wantDevice ||
		got["turn_installation"] != wantDevice || got["prompt_cache_key"] != "reload-context" {
		t.Errorf("%s: expected credential %s and installation %q in both carriers", stage, wantAlias, wantDevice)
	}
}

func TestCodexDeviceFingerprintReloadKeepsPublishedCredentialHints(t *testing.T) {
	h := newServiceDeviceHarness(t, false, "off")
	h.loadAuth(reloadMemberAuth("A"))
	checkReloadWire(t, "before", h.run(t.Context(), reloadRequest), "A", "client-device")

	// An auth-file event may finish after the new config is committed but before
	// the watcher finishes updating clients and registering provider executors.
	entered, release := make(chan struct{}), make(chan struct{})
	h.service.updateServerClientsContextFn = func(ctx context.Context, _ *config.Config) bool {
		close(entered)
		select {
		case <-release:
			return true
		case <-ctx.Done():
			return false
		}
	}
	updated := h.service.currentConfig().CloneForRuntime()
	updated.Codex.DeviceFingerprintMode = "device"
	if err := internalconfig.SaveConfigPreserveComments(h.configPath, updated, true); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.watcher.ReloadConfigIfChanged()
	}()
	finish := sync.OnceFunc(func() { close(release) })
	defer func() { finish(); <-done }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not reach runtime client update")
	}

	b := reloadMemberAuth("B")
	h.loadAuth(b)
	manager := h.service.coreManager
	published := manager.ExecutorRevision("codex")
	checkReloadWire(t, "new-member", h.run(t.Context(), reloadRequest), "B", reloadMemberBID)
	if err := b.Delete("plan_type"); err != nil {
		t.Fatal(err)
	}
	h.loadAuth(b)
	checkReloadWire(t, "missing-plan-during-reload", h.run(t.Context(), reloadRequest), "B", reloadMemberBID)
	finish()
	<-done
	checkReloadWire(t, "same-missing-plan-after-reload", h.run(t.Context(), reloadRequest), "B", reloadMemberBID)
	if got := manager.ExecutorRevision("codex"); got != published {
		t.Errorf("the same committed configuration published Codex twice, revision %d -> %d", published, got)
	}
}

func TestCodexDeviceFingerprintInvalidConfigAndInflightSelection(t *testing.T) {
	h := newServiceDeviceHarness(t, false, "device")
	h.loadAuth(reloadMemberAuth("A"))
	origin := h.service.currentConfig()
	originalExecutor := h.service.coreManager.ExecutorRevision("codex")
	configBytes, err := os.ReadFile(h.configPath)
	if err != nil {
		t.Fatal(err)
	}

	// Pause an ordinary Manager request after it has selected its auth and
	// provider executor but before either has prepared the outbound request.
	selected, resume := make(chan string, 1), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	opts := h.options()
	opts.Metadata[coreexecutor.SelectedAuthCallbackMetadataKey] = func(id string) {
		select {
		case selected <- id:
		case <-ctx.Done():
		}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}
	go func() {
		result, errStream := h.service.coreManager.ExecuteStream(ctx, []string{"codex"}, coreexecutor.Request{
			Model: serviceDeviceModel, Payload: []byte(reloadRequest),
		}, opts)
		if errStream == nil {
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					errStream = chunk.Err
				}
			}
		}
		done <- errStream
	}()
	defer cancel()
	select {
	case got := <-selected:
		if got != h.authID {
			t.Fatalf("selected %q, want %q", got, h.authID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request did not reach credential selection")
	}

	for _, change := range []struct{ label, text string }{
		{"missing-file", ""}, {"empty", ""}, {"whitespace", " \t\n"},
		{"comments-only", "# incomplete document\n"}, {"truncated", "oauth: [\n"},
	} {
		if change.label == "missing-file" {
			err = os.Remove(h.configPath)
		} else {
			err = os.WriteFile(h.configPath, []byte(change.text), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		h.watcher.ReloadConfigIfChanged()
		if h.service.currentConfig() != origin || h.service.coreManager.ExecutorRevision("codex") != originalExecutor {
			t.Fatalf("%s replaced the last valid configuration or executor", change.label)
		}
		checkReloadWire(t, change.label, h.run(t.Context(), reloadRequest), "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")
	}

	h.loadAuth(reloadMemberAuth("B"))
	checkReloadWire(t, "member-published-during-invalid-config", h.run(t.Context(), reloadRequest), "B", reloadMemberBID)
	// Restore a valid document whose provider no longer contains the mode.
	cfg := origin.CloneForRuntime()
	cfg.Codex.DeviceFingerprintMode = ""
	configDir := filepath.Dir(h.configPath)
	next := filepath.Join(configDir, "next.yaml")
	if err = os.WriteFile(next, configBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = internalconfig.SaveConfigPreserveComments(next, cfg, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(next)
	if err != nil || strings.Contains(string(raw), "device-fingerprint-mode") {
		t.Fatal("fixture did not remove the mode from the restored document", err)
	}
	if err = os.Rename(next, h.configPath); err != nil {
		t.Fatal(err)
	}
	h.watcher.ReloadConfigIfChanged()
	checkReloadWire(t, "valid-restored-mode-removed", h.run(t.Context(), reloadRequest), "B", "client-device")

	close(resume)
	select {
	case execErr := <-done:
		var status interface{ StatusCode() int }
		if !errors.As(execErr, &status) || status.StatusCode() != http.StatusConflict {
			t.Fatalf("retired selection did not produce a request conflict: %v", execErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not complete")
	}
	select {
	case <-h.captures:
		t.Fatal("retired member reached the upstream")
	default:
	}
	checkReloadWire(t, "after-inflight-completion", h.run(t.Context(), reloadRequest), "B", "client-device")
}

// Manager calls selector invalidation after deleting the old record and releasing
// its mutation gate. Pause there until a new registration has actually sent on WS.
type reloadRemovalSelector struct {
	coreauth.RoundRobinSelector
	reached chan struct{}
	resume  chan struct{}
}

func (s *reloadRemovalSelector) InvalidateAuth(string) {
	close(s.reached)
	<-s.resume
}

type reloadRegistrationRemoval struct {
	id      string
	epoch   uint64
	manager *coreauth.Manager
}

type reloadScopedWrapper struct {
	*issue7568Wrapper
	removals chan<- reloadRegistrationRemoval
}

func (w *reloadScopedWrapper) CloseAuthExecutionSessionsForManager(id string, epoch uint64, manager *coreauth.Manager) {
	w.removals <- reloadRegistrationRemoval{id, epoch, manager}
	w.inner.(coreauth.AuthExecutionSessionManagerCloser).CloseAuthExecutionSessionsForManager(id, epoch, manager)
}

func TestCodexDeviceFingerprintRemovalAfterReregistration(t *testing.T) {
	for _, via := range []string{"manager", "service", "wrapped-manager", "wrapped-after-api-key-update"} {
		t.Run(via, func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "device")
			removals := make(chan reloadRegistrationRemoval, 2)
			if strings.HasPrefix(via, "wrapped-") {
				h.service.executorWrapper = func(_ string, inner coreauth.ProviderExecutor) coreauth.ProviderExecutor {
					// The legacy outer wrapper would forward an ID-only close.
					// The middle layer owns additional registration resources.
					middle := &reloadScopedWrapper{&issue7568Wrapper{inner: inner}, removals}
					return &issue7568Wrapper{inner: middle}
				}
			}
			old := reloadMemberAuth("A")
			if err := old.Set("websockets", true); err != nil {
				t.Fatal(err)
			}
			h.loadAuth(old)
			manager := h.service.coreManager
			before, ok := manager.GetByID(h.authID)
			if !ok {
				t.Fatal("first registration missing")
			}
			ctx := coreexecutor.WithDownstreamWebsocket(t.Context())
			oldSession := h.sessionID + "-old"
			h.sessionID = oldSession
			defer manager.CloseExecutionSession(oldSession)
			a := h.run(ctx, reloadRequest)
			checkReloadWire(t, "old-registration", a, "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")
			exec, _ := manager.Executor("codex")
			connections := exec.(interface{ UpstreamDisconnectChan(string) <-chan error })
			oldSignal := connections.UpstreamDisconnectChan(oldSession)

			if via == "wrapped-after-api-key-update" {
				current, err := manager.Update(coreauth.WithSkipPersist(t.Context()), &coreauth.Auth{
					ID: before.ID, Provider: "codex", Metadata: map[string]any{"type": "codex", "api_key": "fixture-key"},
				})
				if err != nil || current.RegistrationEpoch != before.RegistrationEpoch || current.IsActiveCodexFileCredential() || current.CodexFileCredentialDone() != nil || !before.IsRetiredCodexFileCredential() {
					t.Fatalf("API key did not replace the file while preserving the registration epoch: %v", err)
				}
				if connections.UpstreamDisconnectChan(oldSession) != oldSignal {
					t.Fatal("unexpected physical socket retirement before removal")
				}
			}

			gate := &reloadRemovalSelector{reached: make(chan struct{}), resume: make(chan struct{})}
			manager.SetSelector(gate)
			id := h.authID
			done := make(chan struct{})
			go func() {
				defer close(done)
				if via == "service" {
					h.service.applyCoreAuthRemoval(t.Context(), id)
				} else {
					manager.Remove(t.Context(), id)
				}
			}()
			release := sync.OnceFunc(func() { close(gate.resume) })
			defer func() { release(); <-done }()
			select {
			case <-gate.reached:
			case <-time.After(5 * time.Second):
				t.Fatal("old removal did not reach the post-mutation callback")
			}
			b := reloadMemberAuth("B")
			if err := b.Set("websockets", true); err != nil {
				t.Fatal(err)
			}
			h.loadAuth(b)
			newAuth, ok := manager.GetByID(id)
			if !ok || newAuth.RegistrationEpoch <= before.RegistrationEpoch {
				t.Fatal("second registration did not advance the epoch")
			}
			h.sessionID = oldSession + "-new"
			second := h.run(ctx, reloadRequest)
			checkReloadWire(t, "new-registration-before-cleanup", second, "B", reloadMemberBID)
			if second.connection == a.connection {
				t.Fatal("new registration borrowed the old physical connection")
			}
			newSignal := connections.UpstreamDisconnectChan(h.sessionID)
			release()
			<-done
			if strings.HasPrefix(via, "wrapped-") {
				select {
				case removed := <-removals:
					if removed != (reloadRegistrationRemoval{id, before.RegistrationEpoch, manager}) || len(removals) != 0 {
						t.Fatal("wrapper cleanup targeted the wrong or multiple registrations")
					}
				default:
					t.Error("the SDK wrapper did not release its retired registration")
				}
			}
			// The executor swaps out a retired session's disconnect channel.
			// A fresh lookup for the new registration must return the same channel.
			if connections.UpstreamDisconnectChan(oldSession) == oldSignal {
				t.Error("old registration retained its session after removal")
			}
			fresh := connections.UpstreamDisconnectChan(h.sessionID) == newSignal
			t.Logf("RELOAD_CLOSE path=%s old_epoch=%d new_epoch=%d old_socket=%d new_socket=%d survives=%t",
				via, before.RegistrationEpoch, newAuth.RegistrationEpoch, a.connection, second.connection, fresh)
			if !fresh {
				t.Error("late callback for old registration retired the new physical session")
			}
			if via == "service" && !GlobalModelRegistry().ClientSupportsModel(id, serviceDeviceModel) {
				t.Error("late service removal unregistered the new credential's model")
			}
			last := h.run(ctx, reloadRequest)
			checkReloadWire(t, "new-registration-after-cleanup", last, "B", reloadMemberBID)
			if last.connection != second.connection {
				t.Errorf("new connection replaced after old cleanup: %d -> %d", second.connection, last.connection)
			}
		})
	}
}

func TestCodexDeviceFingerprintReloadRebindsExternalExecutor(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("external=%t", replaced), func(t *testing.T) {
			h := newServiceDeviceHarness(t, false, "off")
			// This wrapper intentionally exposes neither the config nor Unwrap.
			h.service.executorWrapper = func(_ string, inner coreauth.ProviderExecutor) coreauth.ProviderExecutor {
				return &issue7568NoUnwrapWrapper{inner: inner}
			}
			h.loadAuth(reloadMemberAuth("A"))
			h.service.updateServerClientsContextFn = func(_ context.Context, cfg *config.Config) bool {
				h.service.ensureExecutorsForAuth(&coreauth.Auth{Provider: "codex"})
				if replaced {
					h.service.coreManager.RegisterExecutor(executor.NewCodexAutoExecutor(cfg))
				}
				return true
			}
			cfg := h.service.currentConfig().CloneForRuntime()
			cfg.Codex.DeviceFingerprintMode = "device"
			if err := internalconfig.SaveConfigPreserveComments(h.configPath, cfg, true); err != nil {
				t.Fatal(err)
			}
			before := h.service.coreManager.ExecutorRevision("codex")
			h.watcher.ReloadConfigIfChanged()
			after := h.service.coreManager.ExecutorRevision("codex")
			expected := before + 1
			if replaced {
				// Service binding, external overwrite, restoration of the Service wrapper.
				expected = before + 3
			}
			if after != expected {
				t.Errorf("publication revision = %d, want %d", after, expected)
			}
			published, _ := h.service.coreManager.Executor("codex")
			if _, ok := published.(*issue7568NoUnwrapWrapper); !ok {
				t.Fatalf("published executor %T lost the Service wrapper", published)
			}
			checkReloadWire(t, "wrapped-binding", h.run(t.Context(), reloadRequest), "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")
		})
	}
}

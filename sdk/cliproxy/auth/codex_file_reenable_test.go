package auth

import (
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFileCredentialReenableAfterModelRemoval(t *testing.T) {
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			exec := &unauthorizedRefreshExecutor{id: "codex"}
			m.RegisterExecutor(exec)
			a := codexFileObservation()
			a.ID = t.Name()
			a.Metadata["codex_device_fingerprint"] = mode
			a, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			const model = "gpt-6-luna"
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: model}})
			t.Cleanup(func() { reg.UnregisterClient(a.ID) })
			m.RefreshSchedulerEntry(a.ID)
			execute := func() error {
				_, err := m.Execute(t.Context(), []string{"codex"}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{})
				return err
			}
			if err := execute(); err != nil {
				t.Fatalf("initial actual dispatch: %v", err)
			}
			disabled, _, err := m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
				current.Disabled, current.Status = true, StatusDisabled
				return nil
			})
			if err != nil || disabled == nil || !disabled.Unavailable {
				t.Fatalf("disable did not establish unavailable state: auth=%+v err=%v", disabled, err)
			}
			reg.UnregisterClient(a.ID)
			m.ReconcileRegistryModelStates(t.Context(), a.ID)
			pruned, _ := m.GetByID(a.ID)
			if len(pruned.ModelStates) != 0 {
				t.Fatal("disabled registration must remove the previous model state")
			}
			if err := execute(); err == nil || len(exec.ExecuteCalls()) != 1 {
				t.Fatal("disabled credential dispatched")
			}
			var saved *Auth
			m.SetStore(&callbackAuthStore{save: func(snapshot *Auth) error {
				saved = snapshot.Clone()
				return nil
			}})
			enabled, _, err := m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
				current.Disabled, current.Status = false, StatusActive
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if saved == nil || saved.Unavailable || saved.Disabled {
				t.Fatal("restored file persisted stale disabled availability")
			}
			reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: model}})
			m.ReconcileRegistryModelStates(t.Context(), a.ID)
			m.RefreshSchedulerEntry(a.ID)
			if err := execute(); err != nil || len(exec.ExecuteCalls()) != 2 {
				t.Fatalf("restored file did not dispatch: unavailable=%t err=%v sends=%d", enabled.Unavailable, err, len(exec.ExecuteCalls()))
			}
		})
	}
}

func TestCodexFileCredentialReenableScope(t *testing.T) {
	for _, source := range []string{"memory", "config", "api-key", "claude"} {
		t.Run(source, func(t *testing.T) {
			a := codexFileObservation()
			switch source {
			case "memory":
				a.Attributes = map[string]string{"runtime_only": "true"}
			case "config":
				a.Attributes = map[string]string{"source": "config:codex[0]"}
			case "api-key":
				a.Metadata["api_key"] = "key"
			case "claude":
				a.Provider, a.Metadata["type"] = "claude", "claude"
			}
			a.Disabled, a.Status, a.Unavailable = true, StatusDisabled, true
			m := NewManager(nil, nil, nil)
			a, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			updated, _, err := m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
				current.Disabled, current.Status = false, StatusActive
				return nil
			})
			if err != nil || updated == nil || !updated.Unavailable || updated.IsActiveCodexFileCredential() {
				t.Fatalf("file-only recovery changed ineligible source %s: auth=%+v err=%v", source, updated, err)
			}
		})
	}
}

func TestCodexFileCredentialReenableRetainsBlockingEvidence(t *testing.T) {
	for _, reason := range []string{"rejected-token", "terminal-unauthorized", "model-cooldown", "model-disabled"} {
		t.Run(reason, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.Disabled, a.Status, a.Unavailable = true, StatusDisabled, true
			if reason == "rejected-token" {
				a.RejectedAccessToken = authAccessToken(a)
			}
			a, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			until := time.Now().Add(time.Hour)
			enabled, _, err := m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
				current.Disabled, current.Status = false, StatusActive
				switch reason {
				case "rejected-token":
				case "terminal-unauthorized":
					current.Status = StatusError
					current.LastError = &Error{HTTPStatus: http.StatusUnauthorized, Message: "invalid token"}
				case "model-cooldown":
					current.ModelStates = map[string]*ModelState{"model": {Status: StatusError, Unavailable: true, NextRetryAfter: until}}
				case "model-disabled":
					current.ModelStates = map[string]*ModelState{"model": {Status: StatusDisabled, Unavailable: true}}
				}
				return nil
			})
			if err != nil || enabled == nil {
				t.Fatalf("reenable failed: %v", err)
			}
			if reason == "rejected-token" {
				if enabled.RejectedAccessToken == "" || enabled.RejectedAccessToken != authAccessToken(enabled) {
					t.Fatal("reenable erased the rejected bearer")
				}
			} else if !enabled.Unavailable {
				t.Fatalf("reenable discarded %s: auth=%+v err=%v", reason, enabled, err)
			}
			exec := &unauthorizedRefreshExecutor{id: "codex"}
			m.RegisterExecutor(exec)
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: "model"}})
			t.Cleanup(func() { reg.UnregisterClient(a.ID) })
			m.RefreshSchedulerEntry(a.ID)
			_, err = m.Execute(t.Context(), []string{"codex"}, cliproxyexecutor.Request{Model: "model"}, cliproxyexecutor.Options{})
			if err == nil || len(exec.ExecuteCalls()) != 0 {
				t.Fatalf("reenable dispatched blocked credential: reason=%s err=%v sends=%d", reason, err, len(exec.ExecuteCalls()))
			}
		})
	}
}

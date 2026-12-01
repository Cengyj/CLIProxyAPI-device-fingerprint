package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

func TestCodexFileCredentialBackgroundRefreshLifetime(t *testing.T) {
	for _, trigger := range []string{"scheduled", "force"} {
		for _, change := range []string{"member", "mode", "disable"} {
			for _, outcome := range []string{"success", "error", "cancel"} {
				t.Run(fmt.Sprintf("%s/%s/%s", trigger, change, outcome), func(t *testing.T) {
					m := NewManager(nil, nil, nil)
					a := codexFileObservation()
					a.Metadata["refresh_token"] = "before-refresh"
					a, err := m.Register(t.Context(), a)
					if err != nil {
						t.Fatal(err)
					}
					var afterEdit *Auth
					m.RegisterExecutor(&codexPartialRefreshExecutor{
						unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"},
						refresh: func(selected *Auth) (*Auth, error) {
							var errEdit error
							var committed bool
							afterEdit, committed, errEdit = m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
								switch change {
								case "member":
									current.Metadata["chatgpt_user_id"] = "different-member"
								case "mode":
									current.Metadata["codex_device_fingerprint"] = "full"
								case "disable":
									current.Disabled, current.Status = true, StatusDisabled
								}
								return nil
							})
							if errEdit != nil || !committed {
								t.Fatalf("edit failed: committed=%t err=%v", committed, errEdit)
							}
							switch outcome {
							case "error":
								return nil, errors.New("refresh failed")
							case "cancel":
								return nil, context.Canceled
							}
							selected.Metadata["access_token"], selected.Metadata["refresh_token"] = "rotated-access", "rotated-refresh"
							return selected, nil
						},
					})
					if trigger == "force" {
						_, err = m.ForceRefreshAuth(t.Context(), a.ID)
					} else {
						_, err = m.refreshAuthForRequestAtEpoch(t.Context(), a.ID, "", a.RegistrationEpoch)
					}
					after, _ := m.GetByID(a.ID)
					if outcome == "success" && change != "member" {
						if err != nil || after.Metadata["access_token"] != "rotated-access" || after.Metadata["refresh_token"] != "rotated-refresh" ||
							after.CodexFileCredentialScope() != afterEdit.CodexFileCredentialScope() || after.Disabled != afterEdit.Disabled ||
							after.Metadata["codex_device_fingerprint"] != afterEdit.Metadata["codex_device_fingerprint"] {
							t.Fatalf("lost compatible background rotation: %v", err)
						}
					} else if afterEdit == nil || !reflect.DeepEqual(afterEdit, after) {
						t.Fatalf("background %s mutated withdrawn lifetime: err=%v refreshFailures=%d", outcome, err, after.RefreshFailures)
					}
				})
			}
		}
	}
}

func TestCodexFileCredentialBackgroundRefreshScope(t *testing.T) {
	for _, source := range []string{"memory", "config", "api-key", "claude"} {
		t.Run(source, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.Metadata["refresh_token"] = "refresh"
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
			a, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			var afterEdit *Auth
			m.RegisterExecutor(&codexPartialRefreshExecutor{
				unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: a.Provider},
				refresh: func(_ *Auth) (*Auth, error) {
					afterEdit, _, err = m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
						current.Metadata["chatgpt_user_id"] = "replacement"
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					return nil, errors.New("refresh failed")
				},
			})
			_, err = m.ForceRefreshAuth(t.Context(), a.ID)
			after, _ := m.GetByID(a.ID)
			if err == nil || afterEdit == nil || after.CodexFileCredentialDone() != nil || reflect.DeepEqual(after, afterEdit) {
				t.Fatalf("ineligible %s unexpectedly used file outcome isolation: err=%v", source, err)
			}
		})
	}
}

func TestCodexFileCredentialDirectCommitRejectsChangedMember(t *testing.T) {
	for _, operation := range []string{"prepared", "refreshed", "prepared-without-base", "refreshed-without-base"} {
		t.Run(operation, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			base, err := m.Register(t.Context(), codexFileObservation())
			if err != nil {
				t.Fatal(err)
			}
			current, _, err := m.Modify(t.Context(), base.ID, base.RegistrationEpoch, func(a *Auth) error {
				a.Metadata["chatgpt_user_id"] = "new-member"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			updated := base.Clone()
			updated.Metadata["access_token"] = "old-members-rotated-token"
			commitBase := base
			if strings.HasSuffix(operation, "-without-base") {
				commitBase = nil
			}
			if strings.HasPrefix(operation, "prepared") {
				_, err = m.UpdatePreparedAuth(t.Context(), commitBase, updated)
			} else {
				_, err = m.UpdateRefreshedAuth(t.Context(), commitBase, updated)
			}
			after, _ := m.GetByID(base.ID)
			if err == nil || !reflect.DeepEqual(current, after) {
				t.Fatalf("direct %s committed previous member's token: err=%v token=%v", operation, err, after.Metadata["access_token"])
			}
		})
	}
}

func TestCodexFileCredentialDirectPartitionRefresh(t *testing.T) {
	for _, name := range []string{"outer-replaced", "siwc-replaced", "siwc-only-new-member", "same-bearer-new-member", "partial-error", "without-base", "reregistered"} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.Metadata["refresh_token"] = "old-outer-refresh"
			a.Metadata["siwc"] = map[string]any{"access_token": "old-siwc", "refresh_token": "old-siwc-refresh", "device_id": "old-device", "client_id": "old-client"}
			base, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			updated := base.Clone()
			updated.Metadata["access_token"], updated.Metadata["refresh_token"] = "refreshed-outer", "refreshed-outer-refresh"
			updated.Metadata["siwc"].(map[string]any)["access_token"] = "refreshed-siwc"
			updated.Metadata["siwc"].(map[string]any)["refresh_token"] = "refreshed-siwc-refresh"
			updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(base.Metadata, updated.Metadata, name != "siwc-only-new-member", true)
			current, _, err := m.Modify(t.Context(), base.ID, base.RegistrationEpoch, func(a *Auth) error {
				if name == "siwc-replaced" {
					a.Metadata["siwc"].(map[string]any)["access_token"] = "admin-siwc"
				} else {
					a.Metadata["chatgpt_user_id"] = "new-member"
					if name != "same-bearer-new-member" && name != "siwc-only-new-member" {
						a.Metadata["access_token"], a.Metadata["refresh_token"] = "admin-outer", "admin-outer-refresh"
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if name == "partial-error" {
				updated.CodexRefreshPatch.SetPartitionErrors(errors.New("old outer failed"), nil)
			}
			if name == "same-bearer-new-member" {
				updated.Disabled, updated.Status = true, StatusDisabled
				updated.Runtime = "old-member-runtime"
				updated.ModelStates = map[string]*ModelState{"old-member-model": {Status: StatusDisabled}}
			}
			if name == "reregistered" {
				current, err = m.Register(t.Context(), current)
				if err != nil {
					t.Fatal(err)
				}
			}
			commitBase := base
			if name == "without-base" {
				commitBase = nil
			}
			_, err = m.UpdateRefreshedAuth(t.Context(), commitBase, updated)
			after, _ := m.GetByID(base.ID)
			switch name {
			case "outer-replaced", "siwc-only-new-member", "same-bearer-new-member", "partial-error":
				if err != nil || after.Metadata["access_token"] != current.Metadata["access_token"] || after.Metadata["chatgpt_user_id"] != "new-member" || after.Metadata["siwc"].(map[string]any)["access_token"] != "refreshed-siwc" {
					t.Fatalf("matching SIWC partition lost or replaced outer identity: %v", err)
				}
				if after.Disabled != current.Disabled || after.Runtime != current.Runtime || !reflect.DeepEqual(after.ModelStates, current.ModelStates) || after.RequiresSignIn {
					t.Fatal("old refresh side effects crossed into the replacement identity")
				}
			case "siwc-replaced":
				if err != nil || after.Metadata["access_token"] != "refreshed-outer" || after.Metadata["siwc"].(map[string]any)["access_token"] != "admin-siwc" {
					t.Fatalf("matching outer partition lost or replaced SIWC: %v", err)
				}
			default:
				if err == nil || !reflect.DeepEqual(current, after) {
					t.Fatalf("unverifiable stale refresh changed current identity: %v", err)
				}
			}
		})
	}
}

func TestCodexFileCredentialPreparedAndRefreshOwner(t *testing.T) {
	for _, mode := range []string{"prepared", "refreshed"} {
		t.Run(mode, func(t *testing.T) {
			owner := NewManager(nil, nil, nil)
			other := NewManager(nil, nil, nil)
			current, err := owner.Register(t.Context(), codexFileObservation())
			if err != nil {
				t.Fatal(err)
			}
			foreign, err := other.Register(t.Context(), codexFileObservation())
			if err != nil {
				t.Fatal(err)
			}
			if foreign.RegistrationEpoch != current.RegistrationEpoch || foreign.ID != current.ID {
				t.Fatal("fixture requires equal IDs and local epochs")
			}
			updated := foreign.Clone()
			updated.Metadata["access_token"] = "foreign-result"
			saves := 0
			owner.SetStore(&callbackAuthStore{save: func(*Auth) error { saves++; return nil }})
			if mode == "prepared" {
				_, err = owner.UpdatePreparedAuth(t.Context(), foreign, updated)
			} else {
				_, err = owner.UpdateRefreshedAuth(t.Context(), foreign, updated)
			}
			got, _ := owner.GetByID(current.ID)
			if err == nil || saves != 0 || got.Generation != current.Generation || got.Metadata["access_token"] != current.Metadata["access_token"] {
				t.Fatalf("foreign %s committed: err=%v saves=%d generation=%d token=%v", mode, err, saves, got.Generation, got.Metadata["access_token"])
			}
			if !foreign.IsActiveCodexFileCredential() || !got.IsActiveCodexFileCredential() {
				t.Fatal("rejection must preserve both registrations")
			}
		})
	}
}

func TestCodexFileCredentialUnauthorizedRejectsForeignManager(t *testing.T) {
	m := NewManager(nil, nil, nil)
	exec := &unauthorizedRefreshExecutor{id: "codex"}
	m.RegisterExecutor(exec)
	current, err := m.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	other := NewManager(nil, nil, nil)
	foreign := codexFileObservation()
	foreign.Metadata["refresh_token"] = "foreign-refresh"
	foreign, err = other.Register(t.Context(), foreign)
	if err != nil {
		t.Fatal(err)
	}
	_, retry := m.RefreshAfterUnauthorized(t.Context(), foreign, &Error{HTTPStatus: http.StatusUnauthorized}, false)
	after, _ := m.GetByID(current.ID)
	if retry || exec.RefreshCalls() != 0 || !reflect.DeepEqual(current, after) {
		t.Fatal("foreign file rejection changed the local manager or refreshed its credential")
	}
}

func TestCodexFileCredentialVerificationAndInlineRefreshLifetime(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		m := NewManager(nil, nil, nil)
		m.RegisterExecutor(&unauthorizedRefreshExecutor{id: "codex"})
		original, err := m.Register(t.Context(), codexFileObservation())
		if err != nil {
			t.Fatal(err)
		}
		if foreign {
			other := NewManager(nil, nil, nil)
			original, err = other.Register(t.Context(), codexFileObservation())
		} else {
			_, _, err = m.Modify(t.Context(), original.ID, original.RegistrationEpoch, func(a *Auth) error {
				a.Metadata["chatgpt_user_id"] = "replacement"
				return nil
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		current, _ := m.GetByID(original.ID)
		for _, tried := range []bool{false, true} {
			_, retry, errVerify := m.tryRefreshVerifyAuthAfterUnauthorized(t.Context(), original, &Error{HTTPStatus: http.StatusUnauthorized}, tried, nil, original.CredentialVersion, original.RegistrationEpoch)
			var verification *Error
			if retry || !errors.As(errVerify, &verification) || verification.Code != "credential_superseded" {
				t.Fatalf("verification adopted another file lifetime: foreign=%t tried=%t err=%v", foreign, tried, errVerify)
			}
		}
		calls := 0
		ctx := m.withExecutionAuthRefresh(t.Context(), executionAuthRefreshOptions{})
		_, errInline := RefreshExecutionAuth(ctx, original, func(_ context.Context, a *Auth) (*Auth, error) {
			calls++
			return a, nil
		})
		after, _ := m.GetByID(original.ID)
		if !errors.Is(errInline, errVerifyCredentialSuperseded) || calls != 0 || !reflect.DeepEqual(current, after) {
			t.Fatalf("inline refresh adopted another file lifetime: foreign=%t calls=%d err=%v", foreign, calls, errInline)
		}
	}
}

func TestCodexFileCredentialUnauthorizedRefreshRetiredBeforeCommit(t *testing.T) {
	for _, outcome := range []string{"success", "error", "canceled"} {
		t.Run(outcome, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.Metadata["refresh_token"] = "refresh"
			original, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			var replacement *Auth
			m.RegisterExecutor(&codexPartialRefreshExecutor{
				unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"},
				refresh: func(selected *Auth) (*Auth, error) {
					var errReplace error
					replacement, _, errReplace = m.Modify(t.Context(), original.ID, original.RegistrationEpoch, func(a *Auth) error {
						a.Metadata["chatgpt_user_id"] = "replacement-member"
						return nil
					})
					if errReplace != nil {
						t.Fatal(errReplace)
					}
					switch outcome {
					case "error":
						return nil, errors.New("refresh rejected")
					case "canceled":
						return nil, context.Canceled
					default:
						selected.Metadata["access_token"] = "retired-refresh-result"
						return selected, nil
					}
				},
			})
			_, retry := m.RefreshAfterUnauthorized(t.Context(), original, &Error{HTTPStatus: http.StatusUnauthorized}, false)
			after, _ := m.GetByID(original.ID)
			if replacement == nil || retry || !reflect.DeepEqual(replacement, after) {
				t.Fatal("retired request refresh changed or retried the replacement")
			}
		})
	}
}

func TestCodexFileCredentialUnauthorizedRotationSurvivesSettingsChange(t *testing.T) {
	for _, change := range []string{"mode", "disable"} {
		t.Run(change, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.Metadata["refresh_token"] = "before-rotation"
			original, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			var settings *Auth
			m.RegisterExecutor(&codexPartialRefreshExecutor{
				unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"},
				refresh: func(selected *Auth) (*Auth, error) {
					var errEdit error
					settings, _, errEdit = m.Modify(t.Context(), original.ID, original.RegistrationEpoch, func(a *Auth) error {
						if change == "disable" {
							a.Disabled, a.Status = true, StatusDisabled
						} else {
							a.Metadata["codex_device_fingerprint"] = "full"
						}
						return nil
					})
					if errEdit != nil {
						t.Fatal(errEdit)
					}
					selected.Metadata["access_token"] = "rotated-access"
					selected.Metadata["refresh_token"] = "rotated-refresh"
					return selected, nil
				},
			})
			_, retry := m.RefreshAfterUnauthorized(t.Context(), original, &Error{HTTPStatus: http.StatusUnauthorized}, false)
			after, _ := m.GetByID(original.ID)
			if settings == nil || retry || after.Metadata["access_token"] != "rotated-access" || after.Metadata["refresh_token"] != "rotated-refresh" ||
				after.Disabled != settings.Disabled || after.Metadata["codex_device_fingerprint"] != settings.Metadata["codex_device_fingerprint"] ||
				after.CodexFileCredentialScope() != settings.CodexFileCredentialScope() {
				t.Fatalf("compatible rotated grant lost or retired attempt retried: change=%s retry=%t access=%v", change, retry, after.Metadata["access_token"])
			}
		})
	}
}

func TestCodexFileCredentialScopeLifecycle(t *testing.T) {
	m := NewManager(nil, nil, nil)
	a, err := m.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	firstScope := a.CodexFileCredentialScope()
	if firstScope == "" || a.Clone().CodexFileCredentialScope() != firstScope || a.CodexFileCredentialRegistrationScope() != firstScope {
		t.Fatal("published file and clone must have one scope")
	}
	raw, err := json.Marshal(a)
	if err != nil || strings.Contains(string(raw), firstScope) {
		t.Fatalf("private scope serialized: err=%v", err)
	}
	var decoded Auth
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.CodexFileCredentialScope() != "" {
		t.Fatalf("serialized auth acquired scope: %v", err)
	}
	other := NewManager(nil, nil, nil)
	independent, err := other.Register(t.Context(), a.Clone())
	if err != nil || independent.CodexFileCredentialScope() == firstScope {
		t.Fatalf("another manager reused scope: %v", err)
	}
	refreshed := a.Clone()
	refreshed.Metadata["access_token"] = "rotated"
	refreshed, err = m.UpdateRefreshedAuth(t.Context(), a, refreshed)
	if err != nil || refreshed.CodexFileCredentialScope() != firstScope {
		t.Fatalf("ordinary refresh changed scope: %v", err)
	}
	for _, change := range []string{"mode", "member", "disable", "enable"} {
		previous := refreshed
		refreshed, _, err = m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(a *Auth) error {
			switch change {
			case "mode":
				a.Metadata["codex_device_fingerprint"] = "session"
			case "member":
				a.Metadata["chatgpt_user_id"] = "other-member"
			case "disable":
				a.Disabled = true
				a.Status = StatusDisabled
			case "enable":
				a.Disabled = false
				a.Status = StatusActive
			}
			return nil
		})
		if err != nil || refreshed.CodexFileCredentialScope() == "" || refreshed.CodexFileCredentialScope() == previous.CodexFileCredentialScope() {
			t.Fatalf("%s did not replace scope: %v", change, err)
		}
		if !previous.IsRetiredCodexFileCredential() || previous.codexFileRegistration != refreshed.codexFileRegistration {
			t.Fatalf("%s did not preserve registration and retire dispatch lifetime", change)
		}
		if refreshed.CodexFileCredentialRegistrationScope() != firstScope {
			t.Fatalf("%s changed the registration's installation recovery scope", change)
		}
	}
	m.Remove(t.Context(), a.ID)
	recreated, err := m.Register(t.Context(), codexFileObservation())
	if err != nil || recreated.CodexFileCredentialScope() == refreshed.CodexFileCredentialScope() || recreated.codexFileRegistration == refreshed.codexFileRegistration {
		t.Fatalf("recreated file reused lifetime or registration: %v", err)
	}
	for _, ineligible := range []*Auth{
		{ID: "memory", Provider: "codex", Metadata: map[string]any{"type": "codex", "access_token": "memory"}},
		{ID: "key", Provider: "codex", Metadata: map[string]any{"type": "codex", "api_key": "key"}},
		{ID: "claude", Provider: "claude", Metadata: map[string]any{"type": "claude", "access_token": "token"}},
	} {
		registered, err := m.Register(t.Context(), ineligible)
		if err != nil || registered.CodexFileCredentialScope() != "" || registered.codexFileRegistration != nil {
			t.Fatalf("ineligible %s acquired scope: %v", ineligible.ID, err)
		}
	}
}

func TestCodexFileCredentialRefreshAfterSettingsChange(t *testing.T) {
	for _, change := range []string{"mode", "disable"} {
		t.Run(change, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			base, err := m.Register(t.Context(), codexFileObservation())
			if err != nil {
				t.Fatal(err)
			}
			current, _, err := m.Modify(t.Context(), base.ID, base.RegistrationEpoch, func(a *Auth) error {
				if change == "disable" {
					a.Disabled = true
					a.Status = StatusDisabled
				} else {
					a.Metadata["codex_device_fingerprint"] = "full"
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			updated := base.Clone()
			updated.Metadata["access_token"] = "valid-inflight-rotation"
			got, err := m.UpdateRefreshedAuth(t.Context(), base, updated)
			if err != nil || got.Metadata["access_token"] != "valid-inflight-rotation" || got.Disabled != current.Disabled ||
				got.Metadata["codex_device_fingerprint"] != current.Metadata["codex_device_fingerprint"] || got.CodexFileCredentialScope() != current.CodexFileCredentialScope() {
				t.Fatalf("valid same-registration refresh lost settings or scope: %v", err)
			}
		})
	}
}

func TestCodexFileCredentialInlineRotationSurvivesModeChange(t *testing.T) {
	m := NewManager(nil, nil, nil)
	original, err := m.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	ctx := m.withExecutionAuthRefresh(t.Context(), executionAuthRefreshOptions{})
	_, err = RefreshExecutionAuth(ctx, original, func(_ context.Context, a *Auth) (*Auth, error) {
		if _, _, err := m.Modify(t.Context(), original.ID, original.RegistrationEpoch, func(current *Auth) error {
			current.Metadata["codex_device_fingerprint"] = "full"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		a.Metadata["access_token"] = "rotated-inline-access"
		return a, nil
	})
	after, _ := m.GetByID(original.ID)
	if !errors.Is(err, errVerifyCredentialSuperseded) || after.Metadata["access_token"] != "rotated-inline-access" || after.Metadata["codex_device_fingerprint"] != "full" {
		t.Fatalf("inline rotation must persist without adopting the replacement lifetime: err=%v", err)
	}
}

func TestCodexFileCredentialReloadRenewsScopes(t *testing.T) {
	m := NewManager(nil, nil, nil)
	original, err := m.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	store := &reloadAuthStore{records: map[string]*Auth{original.ID: codexFileObservation()}, listEntered: make(chan struct{})}
	m.SetStore(store)
	if err := m.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := m.GetByID(original.ID)
	if !reloaded.IsActiveCodexFileCredential() || !original.IsRetiredCodexFileCredential() || reloaded.CodexFileCredentialScope() == original.CodexFileCredentialScope() || reloaded.CodexFileCredentialRegistrationScope() == original.CodexFileCredentialRegistrationScope() {
		t.Fatal("whole-store load reused an obsolete file registration")
	}
}

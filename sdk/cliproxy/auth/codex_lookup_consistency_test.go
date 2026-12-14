package auth

import (
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexOAuthLookupPublication(t *testing.T) {
	for _, change := range []string{"member", "roundtrip", "mode", "masked", "headers", "proxy", "rotate", "remove", "register", "disabled", "denied"} {
		t.Run(change, func(t *testing.T) {
			ctx := WithSkipPersist(t.Context())
			m := NewManager(nil, nil, nil)
			cfg := &config.Config{}
			m.SetConfig(cfg)
			input := &Auth{ID: "local", Provider: "codex", Status: StatusActive, Metadata: map[string]any{"access_token": "synthetic", "account_id": "org", "chatgpt_user_id": "one"}}
			if change == "masked" {
				input.Metadata["codex_convergence_mode"] = "off"
			}
			selected, err := m.Register(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			update := func(a *Auth) {
				t.Helper()
				if _, errUpdate := m.Update(ctx, a); errUpdate != nil {
					t.Fatal(errUpdate)
				}
			}
			calls := 0
			ctx = m.WithCodexWebsocketLookup(ctx, func(id string) (*Auth, bool) {
				calls++
				seen, ok := m.GetByID(id)
				if !ok {
					t.Fatal("missing initial auth")
				}
				next := seen.Clone()
				changed := *cfg
				switch change {
				case "member", "roundtrip":
					next.Metadata["chatgpt_user_id"] = "two"
					update(next)
					if change == "roundtrip" {
						update(seen.Clone())
					}
					changed.ProxyURL = "http://127.0.0.1:1"
					m.SetConfig(&changed)
				case "rotate":
					next.Metadata["access_token"] = "rotated"
					update(next)
				case "disabled":
					next.Disabled = true
					next.Status = StatusDisabled
					update(next)
				case "remove", "register":
					m.Remove(ctx, id)
					if change == "register" {
						next.RegistrationEpoch = 0
						if _, errRegister := m.Register(ctx, next); errRegister != nil {
							t.Fatal(errRegister)
						}
					}
				case "denied":
					return seen, false
				default:
					switch change {
					case "mode", "masked":
						changed.Codex.IdentityConvergence.Mode = "device"
					case "headers":
						changed.Codex.DisableCodexCloaking = true
					case "proxy":
						changed.ProxyURL = "http://127.0.0.1:1"
					}
					m.SetConfig(&changed)
					m.SetConfig(cfg)
				}
				return seen, true
			})
			actual, live, ok := CodexWebsocketLookup(ctx, selected.ID)
			if !ok || calls != 1 || live == nil {
				t.Fatal("lookup contract changed")
			}
			expected, _ := m.GetByID(selected.ID)
			if change == "denied" || change == "remove" {
				if actual != nil {
					t.Fatal("unavailable credential returned")
				}
				return
			}
			if actual == nil || actual.RegistrationEpoch != expected.RegistrationEpoch || actual.Generation != expected.Generation || actual.CodexContinuityGeneration() != expected.CodexContinuityGeneration() || actual.Disabled != expected.Disabled || actual.Metadata["access_token"] != expected.Metadata["access_token"] {
				t.Fatal("lookup mixed publication generations")
			}
			if (change == "member" || change == "roundtrip") && live.ProxyURL == "" {
				t.Fatal("configuration snapshot lost")
			}
			if (change == "proxy" || change == "masked" || change == "rotate") && actual.CodexContinuityGeneration() != selected.CodexContinuityGeneration() {
				t.Fatal("unrelated publication broke continuity")
			}
		})
	}
}

func TestCodexOAuthInvalidGlobalPublication(t *testing.T) {
	m := NewManager(nil, nil, nil)
	valid := &config.Config{}
	valid.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	m.SetConfig(valid)
	invalid := *valid
	invalid.Codex.IdentityConvergence.Mode = " invalid "
	m.SetConfig(&invalid)
	ctx := m.WithCodexWebsocketLookup(t.Context(), func(string) (*Auth, bool) {
		return &Auth{ID: "fixture", Provider: "codex", Status: StatusActive, Metadata: map[string]any{"access_token": "synthetic", "account_id": "org", "chatgpt_user_id": "one"}}, true
	})
	_, current, ok := CodexWebsocketLookup(ctx, "fixture")
	if !ok || current == nil || current.Codex.IdentityConvergence.Mode != config.CodexConvergenceDevice {
		t.Fatal("invalid global update replaced the last valid configuration")
	}
}

func TestCodexOAuthInvalidCombinedPublication(t *testing.T) {
	m := NewManager(nil, nil, nil)
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	m.SetConfig(cfg)
	update := *cfg
	update.Codex.IdentityConvergence.Mode = "bad"
	if m.ApplyConfigWithCooldownStateStore(t.Context(), &update, nil) {
		t.Error("invalid mode reported as an accepted combined update")
	}
	if got := m.runtimeConfig.Load().(*config.Config); got.Codex.IdentityConvergence.Mode != config.CodexConvergenceDevice {
		t.Error("invalid combined update displaced the last configuration")
	}
	if !m.ApplyConfigWithCooldownStateStore(t.Context(), cfg, nil) {
		t.Error("valid combined update rejected")
	}
}

func TestCodexOAuthLateExternalRejection(t *testing.T) {
	for _, status := range []int{200, 401, 429} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ctx := WithSkipPersist(t.Context())
			m := NewManager(nil, nil, nil)
			selected, err := m.Register(ctx, &Auth{ID: "local", Provider: "codex", Status: StatusActive, Metadata: map[string]any{"access_token": "fixture", "account_id": "org"}})
			if err != nil {
				t.Fatal(err)
			}
			m.markRejectedAccessToken(selected.ID, "fixture")
			before, ok := m.GetByID(selected.ID)
			if !ok || !CodexOAuthRevoked(before) {
				t.Fatal("revocation not observed")
			}
			r := Result{AuthID: selected.ID, Provider: "codex", Model: "gpt-5.5", Success: status == 200, AccessToken: "fixture", RegistrationEpoch: selected.RegistrationEpoch, CredentialVersion: selected.CredentialVersion}
			if !r.Success {
				r.Error = &Error{HTTPStatus: status, Message: "synthetic"}
			}
			m.recordExecutionResult(ctx, r, selected, false)
			got, _ := m.GetByID(selected.ID)
			if got.Generation != before.Generation || got.Failed != before.Failed || got.Success != before.Success || got.Status != before.Status || !CodexOAuthRevoked(got) {
				t.Error("late result altered a previously revoked grant")
			}
		})
	}
}

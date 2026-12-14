package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// A Home selection has two readers. The next turn uses the retained selection,
// while an in-progress writer consults the active execution session.
func TestCodexOAuthHomeContinuity(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, change := range []string{"mode", "masked", "headers", "installation", "proxy", "member", "claim", "refresh", "combined"} {
			t.Run(string(mode)+"/"+change, func(t *testing.T) {
				manager := NewManager(nil, nil, nil)
				cfg := &config.Config{}
				cfg.Home.Enabled = true
				cfg.Codex.IdentityConvergence.Mode = mode
				manager.SetConfig(cfg)
				current := &Auth{ID: "ordinary", Provider: "codex", Status: StatusActive,
					Attributes: map[string]string{"websockets": "true"},
					Metadata:   map[string]any{"access_token": "test", "account_id": "org", "chatgpt_user_id": "one"}}
				if change == "masked" {
					current.Metadata[config.CodexConvergenceMetadataKey] = string(mode)
				}
				selected := &HomeDispatchSelection{Auth: current.Clone()}
				manager.rememberHomeSelectionRuntimeAuth("session", selected)
				t.Cleanup(func() { manager.forgetHomeRuntimeAuth("session", current.ID, selected) })
				read := func() *Auth {
					t.Helper()
					session, found := manager.GetExecutionSessionAuthByID("session", current.ID)
					if !found || session == nil {
						t.Fatal("lost session grant")
					}
					next := selected.CloneAuthForRoute("gpt-5.5")
					if next == nil || session.CodexContinuityGeneration() != next.CodexContinuityGeneration() ||
						codexSubjectChanged(session, next) || session.Metadata["access_token"] != next.Metadata["access_token"] {
						t.Fatal("session lookup and next selection disagree")
					}
					return session
				}
				changeConfig := func() {
					changed := *cfg
					switch change {
					case "installation":
						changed.Codex.IdentityConvergence.InstallationID = "fixed"
					case "headers":
						changed.Codex.DisableCodexCloaking = true
					case "proxy":
						changed.ProxyURL = "http://127.0.0.1:1"
					default:
						changed.Codex.IdentityConvergence.Mode = "off"
						if mode == "off" {
							changed.Codex.IdentityConvergence.Mode = "device"
						}
					}
					manager.SetConfig(&changed)
					read()
					manager.SetConfig(cfg)
				}
				initial := read()
				if change == "member" || change == "claim" || change == "refresh" || change == "combined" {
					if change == "combined" {
						changeConfig()
					}
					rotated := current.Clone()
					rotated.Metadata["access_token"] = "new"
					if change == "member" {
						rotated.Metadata["chatgpt_user_id"] = "two"
					}
					if change == "claim" {
						rotated.Metadata["id_token"] = convergenceTestJWT("two", "id")
					}
					manager.replaceHomeSelectionAuth(selected, rotated)
					read()
					manager.replaceHomeSelectionAuth(selected, current)
				} else {
					changeConfig()
				}
				latest := read()
				interrupted := initial.CodexContinuityGeneration() != latest.CodexContinuityGeneration()
				want := change != "proxy" && change != "masked" && change != "refresh" && (change != "installation" || mode == "device")
				if interrupted != want || codexSubjectChanged(initial, latest) {
					t.Fatalf("continuity interrupted = %t, want %t with restored subject", interrupted, want)
				}
			})
		}
	}
}

func TestCodexOAuthHomeSessionPartition(t *testing.T) {
	m := NewManager(nil, nil, nil)
	cfg := &config.Config{}
	cfg.Home.Enabled = true
	m.SetConfig(cfg)
	grant := &Auth{ID: "same", Provider: "codex", Status: StatusActive, Attributes: map[string]string{"websockets": "true"},
		Metadata: map[string]any{"access_token": "opaque", "account_id": "group", "chatgpt_user_id": "first"}}
	local, err := m.Register(WithSkipPersist(t.Context()), grant.Clone())
	if err != nil {
		t.Fatal(err)
	}
	a := &HomeDispatchSelection{Auth: grant.Clone()}
	b := &HomeDispatchSelection{Auth: grant.Clone()}
	b.Auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
	b.Auth.Metadata["chatgpt_user_id"] = "second"
	m.rememberHomeSelectionRuntimeAuth("first", a)
	m.rememberHomeSelectionRuntimeAuth("second", b)
	beforeA, beforeB := a.CloneAuth(), b.CloneAuth()
	next := *cfg
	next.Codex.IdentityConvergence.Mode = "device"
	m.SetConfig(&next)
	m.SetConfig(cfg)
	afterA, okA := m.GetExecutionSessionAuthByID("first", grant.ID)
	afterB, okB := m.GetExecutionSessionAuthByID("second", grant.ID)
	afterLocal, okLocal := m.GetByID(local.ID)
	if !okA || !okB || !okLocal || afterA.codexContinuity == beforeA.codexContinuity ||
		afterLocal.codexContinuity == local.codexContinuity || afterB.codexContinuity != beforeB.codexContinuity ||
		afterA.codexContinuity != a.CloneAuth().codexContinuity || afterB.codexContinuity != b.CloneAuth().codexContinuity ||
		codexSubjectChanged(afterA, beforeA) || codexSubjectChanged(afterB, beforeB) {
		t.Fatal("configuration publication confused same-ID sessions and local registration")
	}
	m.forgetHomeRuntimeAuth("first", grant.ID, a)
	if _, ok := m.GetExecutionSessionAuthByID("first", grant.ID); ok {
		t.Fatal("stale first execution session")
	}
	if remaining, ok := m.GetExecutionSessionAuthByID("second", grant.ID); !ok || codexSubjectChanged(remaining, beforeB) {
		t.Fatal("removing a sibling discarded a retained grant")
	}
}

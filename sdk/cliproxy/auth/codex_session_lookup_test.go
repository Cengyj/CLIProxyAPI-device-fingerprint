package auth

import (
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexOAuthSessionLookup(t *testing.T) {
	for _, name := range []string{"local", "home", "fallback", "unknown", "removed", "disabled", "rejected", "terminal", "custom", "mixed", "rotated", "changed"} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			ctx := WithSkipPersist(t.Context())
			grant := &Auth{ID: "fixture", Provider: "codex", Status: StatusActive, Attributes: map[string]string{"websockets": "true"}, Metadata: map[string]any{"access_token": "fixture", "account_id": "org", "chatgpt_user_id": "local", "nested": map[string]any{"v": "original"}}}
			if name == "mixed" {
				grant.Metadata["use_siwc"] = true
				grant.Metadata["siwc"] = map[string]any{"access_token": "synthetic"}
			}
			cfg := &config.Config{}
			cfg.Home.Enabled = name == "home"
			m.SetConfig(cfg)
			initial, err := m.Register(ctx, grant)
			if err != nil {
				t.Fatal(err)
			}
			if name == "fallback" {
				m.Remove(ctx, initial.ID)
			}
			if name == "home" || name == "fallback" || name == "local" || name == "removed" {
				session := initial.Clone()
				session.Metadata["chatgpt_user_id"] = "session"
				m.mu.Lock()
				m.homeRuntimeAuths = map[string]map[string]*Auth{"only": {initial.ID: session}}
				m.mu.Unlock()
			}
			calls := 0
			if name == "custom" {
				ctx = m.WithCodexWebsocketLookup(ctx, func(string) (*Auth, bool) { calls++; return nil, false })
			}
			ctx = m.WithCodexWebsocketSession(ctx, " only ")
			id := initial.ID
			switch name {
			case "removed":
				m.Remove(ctx, id)
			case "unknown":
				id = "other"
			case "rejected":
				m.markRejectedAccessToken(id, "fixture")
			case "disabled", "terminal", "rotated", "changed":
				update := initial.Clone()
				if name == "disabled" {
					update.Disabled = true
					update.Status = StatusDisabled
				}
				if name == "terminal" {
					update.Unavailable = true
					update.Status = StatusError
					update.LastError = &Error{HTTPStatus: http.StatusUnauthorized}
				}
				if name == "rotated" {
					update.Metadata["access_token"] = "rotated"
				}
				if name == "changed" {
					update.Metadata["chatgpt_user_id"] = "next"
				}
				if _, errUpdate := m.Update(ctx, update); errUpdate != nil {
					t.Fatal(errUpdate)
				}
			}
			var scratch Auth
			actual, live, ok := LookupCodexWebsocketAuth(ctx, id, &scratch)
			if !ok || live == nil || live.Home.Enabled != cfg.Home.Enabled {
				t.Fatal("missing published view")
			}
			if name == "custom" || name == "unknown" || name == "removed" {
				if actual != nil || name == "custom" && calls != 1 {
					t.Fatal("unavailable grant restored")
				}
				return
			}
			full, _, _ := CodexWebsocketLookup(ctx, id)
			if actual == nil || actual != &scratch || full == nil || actual.Generation != full.Generation || actual.RegistrationEpoch != full.RegistrationEpoch ||
				actual.codexContinuity != full.codexContinuity || actual.Metadata["access_token"] != full.Metadata["access_token"] ||
				CodexOAuthRevoked(actual) != CodexOAuthRevoked(full) || IsCodexUseSIWC(actual) != IsCodexUseSIWC(full) {
				t.Fatal("live checks diverged from full record")
			}
			if (name == "rejected" || name == "terminal") != CodexOAuthRevoked(actual) || (name == "disabled") != actual.Disabled {
				t.Fatal("grant status not observed")
			}
			want := "local"
			if name == "home" || name == "fallback" {
				want = "session"
			}
			if name == "changed" {
				want = "next"
			}
			if actual.Metadata["chatgpt_user_id"] != want {
				t.Fatal("wrong session owner")
			}
			if (name == "changed") != (initial.codexContinuity != actual.codexContinuity) {
				t.Fatal("unexpected continuity change")
			}
			actual.Attributes["websockets"] = "false"
			actual.Metadata["nested"].(map[string]any)["v"] = "mutated"
			again, _, _ := CodexWebsocketLookup(ctx, id)
			if again.Attributes["websockets"] != "true" || again.Metadata["nested"].(map[string]any)["v"] != "original" {
				t.Fatal("snapshot aliased manager storage")
			}
		})
	}
}

// The SDK snapshot remains complete. The write path must make the same
// decision without copying unrelated extensions on every frame.
func TestCodexOAuthWriteLookupMatchesRegistration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"oauth", map[string]any{"access_token": "synthetic", "account_id": "a", "chatgpt_user_id": "u"}},
		{"aliases", map[string]any{"accountId": "a", "chatgptUserId": "u", "refresh_token": "refresh"}},
		{"claims", map[string]any{"chatgpt_account_id": "a", "id_token": convergenceTestJWT("user", "id"), "access_token": convergenceTestJWT("other", "access")}},
		{"key", map[string]any{"auth_kind": "api_key", "api_key": "synthetic"}},
		{"conflict", map[string]any{"auth_kind": "oauth", "api-key": "fixture", "use_siwc": true}},
		{"mixed", map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "nested"}, "access_token": "outer", "codex_convergence_mode": " oFf "}},
		{"token", map[string]any{"token": map[string]any{"value": "v"}}},
		{"invalid", map[string]any{"auth_kind": false, "access_token": "synthetic"}},
		{"invalid-mode", map[string]any{"codex_convergence_mode": true, "access_token": "synthetic"}},
		{"revoked", map[string]any{"accessToken": "denied", "token_type": "bearer"}},
		{"unknown", map[string]any{"account_id": "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = "device"
			m.SetConfig(cfg)
			ctx := WithSkipPersist(t.Context())
			tc.fields["extension"] = map[string]any{"large": []any{1, 2, 3}}
			a, err := m.Register(ctx, &Auth{ID: "local", Provider: "codex", Status: StatusActive, Attributes: map[string]string{"websockets": "true"}, Metadata: tc.fields})
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "revoked" {
				m.markRejectedAccessToken(a.ID, "denied")
			}
			ctx = m.WithCodexWebsocketSession(ctx, "session")
			full, _, _ := CodexWebsocketLookup(ctx, a.ID)
			var scratch Auth
			gate, live, ok := LookupCodexWebsocketForWrite(ctx, a.ID, &scratch)
			if !ok || full == nil || gate != &scratch || live == nil || gate.Metadata["extension"] != nil || full.Metadata["extension"] == nil {
				t.Fatal("unexpected check snapshot")
			}
			if gate.AuthKind() != full.AuthKind() || IsCodexUseSIWC(gate) != IsCodexUseSIWC(full) || CodexOAuthRevoked(gate) != CodexOAuthRevoked(full) || gate.CodexClaimOwners() != full.CodexClaimOwners() {
				t.Fatal("changed authorization")
			}
			account, member := CodexMetadataSubject(full)
			if ga, gm := CodexMetadataSubject(gate); ga != account || gm != member {
				t.Fatal("changed subject")
			}
			for _, siwc := range []bool{false, true} {
				wantOAuth, wantDevice := CodexResponsesIdentity(cfg, full, siwc)
				if ordinary, device := CodexResponsesIdentity(live, gate, siwc); ordinary != wantOAuth || device != wantDevice {
					t.Fatal("changed eligibility or mode")
				}
			}
			gate.Attributes["websockets"] = "false"
			if inner, okInner := gate.Metadata["siwc"].(map[string]any); okInner {
				inner["access_token"] = "modified"
			}
			after, _, _ := CodexWebsocketLookup(ctx, a.ID)
			if after.Attributes["websockets"] != "true" || tc.name == "mixed" && after.Metadata["siwc"].(map[string]any)["access_token"] != "nested" {
				t.Fatal("write check aliased live registration")
			}
		})
	}
}

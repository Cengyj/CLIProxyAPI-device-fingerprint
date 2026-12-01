package auth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func codexFileObservation() *Auth {
	a := &Auth{ID: "file.json", Provider: "codex", Metadata: map[string]any{"type": "codex", "access_token": "file-bearer"}}
	a.BindFileSnapshot(a.ID, []byte(`{"type":"codex","access_token":"file-bearer"}`))
	return a
}

func TestCodexFileCredentialScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Auth)
		want bool
	}{
		{"loaded", func(*Auth) {}, true},
		{"clone after commit", func(a *Auth) { a.ClearFileSnapshot() }, true},
		{"memory", func(a *Auth) { a.Attributes = map[string]string{"runtime_only": "true"} }, false},
		{"config", func(a *Auth) { a.Attributes = map[string]string{"source": "config:codex[1]"} }, false},
		{"conflicting source attributes", func(a *Auth) { a.Attributes = map[string]string{"source_backend": "file", "source": "config:codex[1]"} }, false},
		{"foreign provider", func(a *Auth) { a.Provider = "claude" }, false},
		{"unknown provider", func(a *Auth) { a.Provider = "" }, false},
		{"file type conflicts", func(a *Auth) { a.Metadata["type"] = "claude" }, false},
		{"disabled", func(a *Auth) { a.Status = StatusDisabled }, false},
		{"disabled file", func(a *Auth) { a.Metadata["disabled"] = true }, false},
		{"JSON API key", func(a *Auth) { a.Metadata["api_key"] = "standalone" }, false},
		{"legacy JSON API key", func(a *Auth) { a.Metadata["api-key"] = "standalone" }, false},
		{"API key attribute", func(a *Auth) { a.Attributes = map[string]string{"api_key": "standalone"} }, false},
		{"SIWC conflicting kind", func(a *Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
			a.Metadata["auth_kind"] = "apikey"
		}, false},
		{"no grant", func(a *Auth) { delete(a.Metadata, "access_token"); a.Metadata["email"] = "member@example.invalid" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := codexFileObservation().Clone()
			tc.edit(a)
			if got := a.IsActiveCodexFileCredential(); got != tc.want {
				t.Fatalf("eligibility = %t, want %t", got, tc.want)
			}
		})
	}
	a := codexFileObservation()
	a.FileName = a.ID
	a.Attributes = map[string]string{"source_backend": "file", "path": a.ID}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var injected Auth
	if err := json.Unmarshal(b, &injected); err != nil {
		t.Fatal(err)
	}
	injected.FileName = a.FileName
	if injected.IsActiveCodexFileCredential() {
		t.Fatal("a serialized Home/SDK auth retained file provenance")
	}
	injected.BindCodexFileSource(a.ID, []byte(`{"type":"claude"}`))
	if injected.IsActiveCodexFileCredential() {
		t.Fatal("foreign source file established Codex origin")
	}
	for _, data := range []string{
		`{"type":"codex"}`,
		`{"type":"codex","auth_kind":"api_key","access_token":"token"}`,
		`{"type":"codex","api_key":"key","access_token":"token"}`,
		`{"type":"codex","api_key":"","api_k\u0065y":"key","api_key":"","access_token":"token"}`,
		`{"typ\u0065":"claude","type":"codex","access_token":"token"}`,
		`{"type":"codex","siwc":{"access_token":"first","access_tok\u0065n":"second"}}`,
	} {
		injected.BindCodexFileSource(a.ID, []byte(data))
		if injected.IsActiveCodexFileCredential() {
			t.Fatal("incompatible file granted origin to the reshaped credential")
		}
	}
}

func TestCodexFileCredentialLateWatcherAddition(t *testing.T) {
	for _, current := range []string{"", `{"type":"codex","access_token":"file-bearer","disabled":true}`} {
		path := filepath.Join(t.TempDir(), "observed.json")
		a := codexFileObservation()
		a.Attributes = map[string]string{AttributeSourceBackend: AuthSourceFile, AttributePath: path}
		a.BindFileSnapshot(path, []byte(`{"type":"codex","access_token":"file-bearer"}`))
		if current != "" {
			if err := os.WriteFile(path, []byte(current), 0600); err != nil {
				t.Fatal(err)
			}
		}
		m := NewManager(nil, nil, nil)
		out, err := m.Register(t.Context(), a)
		if err != nil || out.IsActiveCodexFileCredential() {
			t.Fatalf("stale first watcher addition regained eligibility: %v", err)
		}
	}
}

func TestCodexFileCredentialRegistrationLifecycle(t *testing.T) {
	ctx := t.Context()
	m := NewManager(nil, nil, nil)
	other := NewManager(nil, nil, nil)
	original, err := m.Register(ctx, codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	independent, err := other.Register(ctx, original.Clone())
	if err != nil {
		t.Fatal(err)
	}
	if original.CodexFileCredentialDone() == independent.CodexFileCredentialDone() {
		t.Fatal("registrations share a revocation channel")
	}
	refreshed := original.Clone()
	refreshed.Metadata["access_token"] = "rotated"
	refreshed, err = m.UpdateRefreshedAuth(ctx, original, refreshed)
	if err != nil || !refreshed.IsActiveCodexFileCredential() || refreshed.CodexFileCredentialDone() != original.CodexFileCredentialDone() {
		t.Fatalf("ordinary same-file token rotation lost lifetime: %v", err)
	}
	disabled, _, err := m.Modify(ctx, original.ID, original.RegistrationEpoch, func(a *Auth) error { a.Disabled = true; a.Status = StatusDisabled; return nil })
	if err != nil || disabled.IsActiveCodexFileCredential() || !refreshed.IsRetiredCodexFileCredential() {
		t.Fatalf("disable: %v", err)
	}
	if !independent.IsActiveCodexFileCredential() {
		t.Fatal("disabled a different manager's registration")
	}
	foreign := refreshed.Clone()
	foreign.Provider = "claude"
	if foreign.IsRetiredCodexFileCredential() {
		t.Fatal("Codex retirement leaked into a foreign path")
	}
	foreign.Provider = "codex"
	foreign.Metadata["api_key"] = "key"
	if foreign.IsRetiredCodexFileCredential() {
		t.Fatal("Codex retirement leaked into an API key path")
	}
	enabled, _, err := m.Modify(ctx, original.ID, original.RegistrationEpoch, func(a *Auth) error { a.Disabled = false; a.Status = StatusActive; return nil })
	if err != nil || !enabled.IsActiveCodexFileCredential() || refreshed.IsActiveCodexFileCredential() {
		t.Fatalf("re-enable: %v", err)
	}
	m.Remove(ctx, original.ID)
	if !enabled.IsRetiredCodexFileCredential() || !independent.IsActiveCodexFileCredential() {
		t.Fatal("remove did not retire the selected manager registration")
	}
	readded, err := m.Register(ctx, codexFileObservation())
	if err != nil || !readded.IsActiveCodexFileCredential() || enabled.IsActiveCodexFileCredential() {
		t.Fatalf("re-add: %v", err)
	}
	replaced, err := m.Register(ctx, enabled.Clone())
	if err != nil || !replaced.IsRetiredCodexFileCredential() || !readded.IsRetiredCodexFileCredential() {
		t.Fatalf("registration restored a retired input's fingerprint eligibility: %v", err)
	}
}

func TestCodexFileCredentialSettingsReplacement(t *testing.T) {
	for _, field := range []string{"codex_device_fingerprint", "codex_installation_id", "chatgpt_user_id", "use_siwc"} {
		t.Run(field, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a, err := m.Register(t.Context(), codexFileObservation())
			if err != nil {
				t.Fatal(err)
			}
			next := a.Clone()
			next.Metadata[field] = true
			current, err := m.Update(t.Context(), next)
			if err != nil || !current.IsActiveCodexFileCredential() || !a.IsRetiredCodexFileCredential() {
				t.Fatalf("stale %s snapshot survived replacement: %v", field, err)
			}
		})
	}
}

func TestCodexFileCredentialUpdateRejectsWrongLifetime(t *testing.T) {
	for _, scenario := range []string{"member-replaced", "disabled", "replaced-by-api-key", "other-manager"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			m := NewManager(nil, nil, nil)
			selected, err := m.Register(ctx, codexFileObservation())
			if err != nil {
				t.Fatal(err)
			}
			old := selected.Clone()
			switch scenario {
			case "member-replaced":
				next := selected.Clone()
				next.Metadata["chatgpt_user_id"] = "new-member"
				_, err = m.Update(ctx, next)
			case "disabled":
				_, _, err = m.Modify(ctx, selected.ID, selected.RegistrationEpoch, func(a *Auth) error {
					a.Disabled = true
					return nil
				})
			case "replaced-by-api-key":
				_, err = m.Update(ctx, &Auth{ID: selected.ID, Provider: "codex", Metadata: map[string]any{"api_key": "test-key"}})
			case "other-manager":
				other := NewManager(nil, nil, nil)
				old, err = other.Register(ctx, codexFileObservation())
			}
			if err != nil {
				t.Fatal(err)
			}
			want, ok := m.GetByID(selected.ID)
			if !ok || old.RegistrationEpoch != want.RegistrationEpoch {
				t.Fatal("fixture requires distinct file registrations with equal epochs")
			}
			saves := 0
			m.SetStore(&callbackAuthStore{save: func(*Auth) error { saves++; return nil }})
			old.Label = "late SDK update"
			_, err = m.Update(ctx, old)
			got, ok := m.GetByID(selected.ID)
			if err == nil || saves != 0 || !ok || got.Generation != want.Generation || got.Label != want.Label ||
				got.IsActiveCodexFileCredential() != want.IsActiveCodexFileCredential() || got.CodexFileCredentialDone() != want.CodexFileCredentialDone() {
				t.Fatalf("obsolete update: err=%v saves=%d generation=%d (want %d) label=%q lifetime-preserved=%v",
					err, saves, got.Generation, want.Generation, got.Label, got.CodexFileCredentialDone() == want.CodexFileCredentialDone())
			}
			if scenario == "other-manager" && !old.IsActiveCodexFileCredential() {
				t.Fatal("rejecting the update retired the independent manager's file")
			}
		})
	}
}

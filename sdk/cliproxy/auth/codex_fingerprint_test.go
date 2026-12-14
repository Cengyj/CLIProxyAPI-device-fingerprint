package auth

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

const codexFingerprintSDKSeed = "12345678-1234-4234-9234-123456789abc"

func codexFingerprintSDKAuth(path string) *Auth {
	return &Auth{
		ID: "synthetic-oauth", Provider: "codex", FileName: path,
		Attributes: map[string]string{AttributeSourceBackend: AuthSourceFile, AttributePath: path},
		Metadata:   map[string]any{"type": "codex", "access_token": "synthetic-access", "refresh_token": "synthetic-refresh"},
	}
}

func TestCodexFingerprintOffAndEligibilityHaveNoIdentitySideEffects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfgMode config.CodexFingerprintMode
		edit    func(*Auth)
	}{
		{"default", "", nil},
		{"explicit_off", config.CodexFingerprintOff, nil},
		{"credential_off", config.CodexFingerprintFull, func(a *Auth) {
			a.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "off", "seed": "invalid dormant seed"}
		}},
		{"api_key", config.CodexFingerprintFull, func(a *Auth) {
			a.Attributes[AttributeAPIKey] = "synthetic-key"
			a.Attributes[AttributeAuthKind] = AuthKindAPIKey
		}},
		{"other_provider", config.CodexFingerprintFull, func(a *Auth) { a.Provider = "claude" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "never-created.json")
			a := codexFingerprintSDKAuth(path)
			if tc.edit != nil {
				tc.edit(a)
			}
			cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: tc.cfgMode}}}
			before, _ := json.Marshal(a)
			got, errEnsure := EnsureCodexFingerprintAuth(t.Context(), cfg, a)
			if errEnsure != nil || got != a {
				t.Fatalf("off/negative control touched auth: %v", errEnsure)
			}
			settings, errResolve := ResolveCodexFingerprint(cfg, a)
			if errResolve != nil || settings.Mode != config.CodexFingerprintOff || settings.Seed != uuid.Nil {
				t.Fatalf("off resolved identity: mode=%s error=%v", settings.Mode, errResolve)
			}
			after, _ := json.Marshal(a)
			if string(before) != string(after) {
				t.Fatal("off mutated shared auth")
			}
			entries, errRead := os.ReadDir(dir)
			if errRead != nil || len(entries) != 0 {
				t.Fatalf("off created files or lockfiles: %v", errRead)
			}
		})
	}
}

func TestCodexFingerprintManagerPublishesOnlyCommittedSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	a := codexFingerprintSDKAuth(path)
	doc := ojson.NewDocString(`{"type":"codex","access_token":"synthetic-access","refresh_token":"synthetic-refresh"}`)
	if errWrite := os.WriteFile(path, doc.Bytes(), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	m := NewManager(nil, nil, nil)
	m.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}})
	registered, errRegister := m.Register(WithSkipPersist(t.Context()), a)
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	if _, has := registered.Metadata[codex.FingerprintMetadataKey]; has {
		t.Fatal("registration initialized seed before an applicable execution")
	}
	countCtx := context.WithValue(t.Context(), countRequestContextKey{}, true)
	countAuth, errCount := m.prepareCodexFingerprintAuth(countCtx, registered)
	if errCount != nil || countAuth != registered {
		t.Fatal("local token counting created identity")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	seeds := make(chan uuid.UUID, 16)
	errorsFound := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			prepared, errPrepare := m.prepareCodexFingerprintAuth(t.Context(), registered)
			if errPrepare != nil {
				errorsFound <- errPrepare
				return
			}
			settings, errResolve := ResolveCodexFingerprint(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}}, prepared)
			if errResolve != nil {
				errorsFound <- errResolve
				return
			}
			seeds <- settings.Seed
		}()
	}
	close(start)
	wg.Wait()
	close(errorsFound)
	close(seeds)
	for errFound := range errorsFound {
		t.Error(errFound)
	}
	var winner uuid.UUID
	for seed := range seeds {
		if winner == uuid.Nil {
			winner = seed
		}
		if seed != winner {
			t.Fatal("manager published multiple identities")
		}
	}
	raw, errRead := os.ReadFile(path)
	if errRead != nil || !strings.Contains(string(raw), winner.String()) {
		t.Fatalf("winner not committed before publication: %v", errRead)
	}
	current, _ := m.GetByID(registered.ID)
	settings, errResolve := ResolveCodexFingerprint(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}}, current)
	if errResolve != nil || settings.Seed != winner {
		t.Fatal("manager state does not reflect committed seed")
	}
}

func TestCodexFingerprintRemoteStoresRequirePreprovisioningAndSIWCIsOAuth(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintFull}}}
	for _, backend := range []string{AuthSourcePostgres, AuthSourceObjectStore, AuthSourceGit, AuthSourceMemory} {
		t.Run(backend, func(t *testing.T) {
			a := codexFingerprintSDKAuth(filepath.Join(t.TempDir(), "not-created.json"))
			a.Attributes[AttributeSourceBackend] = backend
			if _, errEnsure := EnsureCodexFingerprintAuth(t.Context(), cfg, a); errEnsure == nil || !strings.Contains(errEnsure.Error(), "not distributed CAS") {
				t.Fatalf("unsafe backend initialization accepted: %v", errEnsure)
			}
			a.Metadata[codex.FingerprintMetadataKey] = map[string]any{"seed": codexFingerprintSDKSeed, "algorithm_version": 1}
			if got, errEnsure := EnsureCodexFingerprintAuth(t.Context(), cfg, a); errEnsure != nil || got != a {
				t.Fatalf("preprovisioned remote credential unusable: %v", errEnsure)
			}
		})
	}
	siwc := &Auth{Provider: "codex", Metadata: map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "synthetic-siwc"}, codex.FingerprintMetadataKey: map[string]any{"seed": codexFingerprintSDKSeed, "algorithm_version": 1}}}
	if !IsCodexFingerprintOAuth(siwc) {
		t.Fatal("SIWC excluded from OAuth")
	}
	if settings, errResolve := ResolveCodexFingerprint(cfg, siwc); errResolve != nil || settings.Mode != config.CodexFingerprintFull {
		t.Fatalf("SIWC identity resolution: %v", errResolve)
	}
}

func TestCodexFingerprintInvalidHotUpdatesRetainLastValidSnapshots(t *testing.T) {
	m := NewManager(nil, nil, nil)
	valid := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}}
	m.SetConfig(valid)
	m.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: "invalid"}}})
	stored, _ := m.runtimeConfig.Load().(*config.Config)
	if stored.Codex.Fingerprint.Mode != config.CodexFingerprintSession {
		t.Fatal("invalid hot config replaced last valid snapshot")
	}
	a := codexFingerprintSDKAuth("")
	a.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "session", "seed": codexFingerprintSDKSeed, "algorithm_version": 1}
	registered, errRegister := m.Register(WithSkipPersist(t.Context()), a)
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	invalid := registered.Clone()
	invalid.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "full", "seed": "broken"}
	if _, errUpdate := m.Update(WithSkipPersist(t.Context()), invalid); errUpdate == nil {
		t.Fatal("invalid credential hot update was accepted")
	}
	current, _ := m.GetByID(a.ID)
	settings, errResolve := ResolveCodexFingerprint(valid, current)
	if errResolve != nil || settings.Mode != config.CodexFingerprintSession {
		t.Fatal("invalid hot credential update displaced last valid snapshot")
	}
	for _, raw := range []any{"broken", 123, nil, uuid.Nil.String()} {
		invalid.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "off", "seed": raw}
		if errValidate := ValidateCodexFingerprintMetadata(invalid); errValidate == nil {
			t.Fatal("explicit write accepted invalid dormant seed")
		}
	}
}

func TestCodexFingerprintHomeMetadataRoundTrip(t *testing.T) {
	original := codexFingerprintSDKAuth("")
	original.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "session", "seed": codexFingerprintSDKSeed, "algorithm_version": 1, "installation_id": "synthetic-installation"}
	raw, errMarshal := json.Marshal(homeAuthDispatchResponse{Auth: *original})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	var dispatched homeAuthDispatchResponse
	if errDecode := json.Unmarshal(raw, &dispatched); errDecode != nil {
		t.Fatal(errDecode)
	}
	settings, errResolve := ResolveCodexFingerprint(nil, &dispatched.Auth)
	if errResolve != nil || settings.Seed.String() != codexFingerprintSDKSeed || settings.InstallationID != "synthetic-installation" || settings.Mode != config.CodexFingerprintSession {
		t.Fatalf("Home auth metadata failed to preserve fingerprint config: %v", errResolve)
	}
}

func TestCodexFingerprintPersistProtectsResetFromStaleSaveAndRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential.json")
	doc := ojson.NewDocString(`{"type":"codex","access_token":"synthetic-access","refresh_token":"synthetic-refresh","codex_fingerprint":{"mode":"session","seed":"12345678-1234-4234-9234-123456789abc","algorithm_version":1}}`)
	if errWrite := os.WriteFile(path, doc.Bytes(), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	stale := codexFingerprintSDKAuth(path)
	if errDecode := json.Unmarshal(doc.Bytes(), &stale.Metadata); errDecode != nil {
		t.Fatal(errDecode)
	}
	identity, errRead := codex.ReadFingerprintFileIdentity(path)
	if errRead != nil {
		t.Fatal(errRead)
	}
	if errReset := codex.ResetFingerprintFileIfGeneration(t.Context(), path, identity.Generation); errReset != nil {
		t.Fatal(errReset)
	}
	reset, errRead := codex.ReadFingerprintFileIdentity(path)
	if errRead != nil || reset.Generation == identity.Generation {
		t.Fatal("failed to establish reset fixture")
	}
	for _, snapshot := range []*Auth{stale.Clone(), codexFingerprintSDKAuth(path)} {
		if handled, errSave := PersistCodexAuthFile(t.Context(), path, snapshot); errSave != nil || !handled {
			t.Fatalf("stale save failed: handled=%t error=%v", handled, errSave)
		}
		observed, errRead := codex.ReadFingerprintFileIdentity(path)
		if errRead != nil || observed.Generation != reset.Generation || observed.Mode != config.CodexFingerprintSession {
			t.Fatal("stale save deleted or rolled back committed seed/mode")
		}
	}
	refreshed := stale.Clone()
	refreshed.Metadata["access_token"] = "synthetic-refreshed"
	refreshed.CodexRefreshPatch = codex.NewCredentialRefreshPatch(stale.Metadata, refreshed.Metadata, true, false)
	if handled, errSave := PersistCodexAuthFile(t.Context(), path, refreshed); errSave != nil || !handled {
		t.Fatalf("refresh persistence failed: %v", errSave)
	}
	observed, errRead := codex.ReadFingerprintFileIdentity(path)
	if errRead != nil || observed.Generation != reset.Generation {
		t.Fatal("token refresh rolled back identity reset")
	}
	raw, errRead := os.ReadFile(path)
	if errRead != nil || ojson.GetBytes(raw, "access_token").String() != "synthetic-refreshed" {
		t.Fatalf("scoped token refresh was not applied: %v", errRead)
	}
	explicitInheritance := refreshed.Clone()
	explicitInheritance.Metadata[codex.FingerprintMetadataKey] = nil
	if _, errSave := PersistCodexAuthFile(t.Context(), path, explicitInheritance); errSave != nil {
		t.Fatal(errSave)
	}
	observed, errRead = codex.ReadFingerprintFileIdentity(path)
	if errRead != nil || observed.Generation != reset.Generation || observed.Mode != config.CodexFingerprintOff {
		t.Fatal("explicit null did not preserve seed while resetting mode to inheritance")
	}
}

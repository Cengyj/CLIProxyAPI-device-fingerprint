package auth

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

type fingerprintMirrorStore struct {
	source      string
	sourceCalls int
	saves       int
}

func (s *fingerprintMirrorStore) CodexFingerprintSourceKind() string {
	s.sourceCalls++
	return s.source
}
func (*fingerprintMirrorStore) List(context.Context) ([]*Auth, error) { return nil, nil }
func (s *fingerprintMirrorStore) Save(context.Context, *Auth) (string, error) {
	s.saves++
	return "", nil
}
func (*fingerprintMirrorStore) Delete(context.Context, string) error { return nil }

type fingerprintUnknownStore struct{ Store }

func TestCodexFingerprintAuthoritativeStoreRejectsMirrorInitialization(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, source := range []string{AuthSourcePostgres, AuthSourceGit, AuthSourceObjectStore, "unknown"} {
			t.Run(string(mode)+"/"+source, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "mirror.json")
				original := []byte(`{"type":"codex","access_token":"synthetic-access","refresh_token":"synthetic-refresh"}`)
				if errWrite := os.WriteFile(path, original, 0o600); errWrite != nil {
					t.Fatal(errWrite)
				}
				backend := &fingerprintMirrorStore{source: source}
				var configuredStore Store = backend
				if source == "unknown" {
					configuredStore = &fingerprintUnknownStore{Store: backend}
				}
				manager := NewManager(nil, nil, nil)
				manager.SetStore(configuredStore)
				manager.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: mode}}})
				registered, errRegister := manager.Register(WithSkipPersist(t.Context()), codexFingerprintSDKAuth(path))
				if errRegister != nil {
					t.Fatal(errRegister)
				}
				if _, errPrepare := manager.prepareCodexFingerprintAuth(t.Context(), registered); errPrepare == nil || !strings.Contains(errPrepare.Error(), "preprovision") || !strings.Contains(errPrepare.Error(), "not distributed CAS") {
					t.Fatalf("mirror with remote/unknown authoritative store was initialized: %v", errPrepare)
				}
				persisted, errRead := os.ReadFile(path)
				if errRead != nil || string(persisted) != string(original) {
					t.Fatalf("readiness failure changed the local mirror: %v", errRead)
				}
				entries, errEntries := os.ReadDir(filepath.Dir(path))
				if errEntries != nil || len(entries) != 1 || backend.saves != 0 {
					t.Fatalf("readiness failure created a lock or performed a save: entries=%d saves=%d error=%v", len(entries), backend.saves, errEntries)
				}
				current, _ := manager.GetByID(registered.ID)
				if _, present := current.Metadata[codex.FingerprintMetadataKey]; present {
					t.Fatal("uncommitted mirror identity was published")
				}
			})
		}
	}
}

func TestCodexFingerprintAuthoritativeStoreHonorsReadyAndIneligibleGates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  config.CodexFingerprintMode
		edit  func(*Auth)
		count bool
	}{
		{name: "preseeded", mode: config.CodexFingerprintFull, edit: func(a *Auth) {
			a.Metadata[codex.FingerprintMetadataKey] = map[string]any{"seed": codexFingerprintSDKSeed, "algorithm_version": 1}
		}},
		{name: "default"},
		{name: "off", mode: config.CodexFingerprintOff},
		{name: "credential_off", mode: config.CodexFingerprintFull, edit: func(a *Auth) {
			a.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "off"}
		}},
		{name: "api_key", mode: config.CodexFingerprintFull, edit: func(a *Auth) { a.Attributes[AttributeAPIKey] = "synthetic-key" }},
		{name: "other_provider", mode: config.CodexFingerprintFull, edit: func(a *Auth) { a.Provider = "claude" }},
		{name: "local_token_count", mode: config.CodexFingerprintFull, count: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			selected := codexFingerprintSDKAuth(filepath.Join(dir, "never-created.json"))
			if tc.edit != nil {
				tc.edit(selected)
			}
			backend := &fingerprintMirrorStore{source: AuthSourcePostgres}
			manager := NewManager(backend, nil, nil)
			manager.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: tc.mode}}})
			ctx := t.Context()
			if tc.count {
				ctx = context.WithValue(ctx, countRequestContextKey{}, true)
			}
			prepared, errPrepare := manager.prepareCodexFingerprintAuth(ctx, selected)
			if errPrepare != nil || prepared != selected || backend.sourceCalls != 0 || backend.saves != 0 {
				t.Fatalf("ready/ineligible credential performed a backend operation: source_calls=%d saves=%d error=%v", backend.sourceCalls, backend.saves, errPrepare)
			}
			entries, errEntries := os.ReadDir(dir)
			if errEntries != nil || len(entries) != 0 {
				t.Fatalf("ready/ineligible credential created identity files: %v", errEntries)
			}
		})
	}
}

func TestCodexFingerprintAuthoritativeFileStoreInitializesOnlyFileCredentials(t *testing.T) {
	for _, source := range []string{AuthSourceFile, AuthSourceMemory} {
		t.Run(source, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "credential.json")
			if errWrite := os.WriteFile(path, []byte(`{"type":"codex","access_token":"synthetic-access"}`), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			selected := codexFingerprintSDKAuth(path)
			selected.Attributes[AttributeSourceBackend] = source
			backend := &fingerprintMirrorStore{source: AuthSourceFile}
			manager := NewManager(backend, nil, nil)
			manager.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintDevice}}})
			registered, errRegister := manager.Register(WithSkipPersist(t.Context()), selected)
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			prepared, errPrepare := manager.prepareCodexFingerprintAuth(t.Context(), registered)
			if source != AuthSourceFile {
				if errPrepare == nil {
					t.Fatal("file backend initialized a runtime-only credential")
				}
				return
			}
			if errPrepare != nil || prepared == registered {
				t.Fatalf("authoritative file backend could not initialize identity: %v", errPrepare)
			}
			cfg, _ := manager.runtimeConfig.Load().(*config.Config)
			if _, errReady := ResolveCodexFingerprint(cfg, prepared); errReady != nil {
				t.Fatalf("committed file identity is not ready: %v", errReady)
			}
			if _, present := registered.Metadata[codex.FingerprintMetadataKey]; present {
				t.Fatal("initialization mutated the selected snapshot")
			}
		})
	}
}

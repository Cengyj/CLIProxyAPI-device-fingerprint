package auth

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexConvergenceFilePolicyRefreshReloginAndReload(t *testing.T) {
	for _, tc := range []struct {
		value  string
		mode   config.CodexConvergenceMode
		source string
	}{
		{"off", config.CodexConvergenceOff, "credential"},
		{"device", config.CodexConvergenceDevice, "credential"},
		{" SeSsIoN ", config.CodexConvergenceOff, "invalid_credential_policy"},
		{"full", config.CodexConvergenceOff, "invalid_credential_policy"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "fixture.json")
			doc := ojson.NewDocString(`{"type":"codex","account_id":"account-a","chatgpt_user_id":"user-a","client_id":"kept-client","priority":7,"weight":3,"access_token":"old-access","refresh_token":"old-refresh","id_token":"old-id"}`)
			if err := doc.Set(config.CodexConvergenceMetadataKey, tc.value); err != nil {
				t.Fatal(err)
			}
			original := bytes.Clone(doc.Bytes())
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			store := NewFileTokenStore()
			store.SetBaseDir(dir)
			read := func() *coreauth.Auth {
				t.Helper()
				loaded, err := store.List(t.Context())
				if err != nil || len(loaded) != 1 {
					t.Fatalf("load result count=%d error=%v", len(loaded), err)
				}
				if mode, source := coreauth.CodexConvergencePolicy(nil, loaded[0], false); mode != tc.mode || source != tc.source {
					t.Fatalf("load policy %s/%s", mode, source)
				}
				return loaded[0]
			}
			loaded := read()
			before, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(original, before) {
				t.Fatalf("read-only loading rewrote the file: %v", err)
			}
			assertDisk := func(wantToken string) {
				t.Helper()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				value := ojson.ParseBytes(raw)
				if value.Get(config.CodexConvergenceMetadataKey).String() != tc.value || value.Get("access_token").String() != wantToken {
					t.Fatal("save changed the configured mode or lost token rotation")
				}
				for _, key := range []string{"account_id", "chatgpt_user_id", "client_id", "priority", "weight"} {
					if value.Get(key).Raw != doc.Get(key).Raw {
						t.Errorf("save changed subject or scheduling metadata %s", key)
					}
				}
			}
			if _, err := store.Save(t.Context(), loaded); err != nil {
				t.Fatal(err)
			}
			assertDisk("old-access")
			after := loaded.Clone()
			after.Metadata["access_token"] = "refreshed-access"
			after.Metadata["refresh_token"] = "refreshed-refresh"
			after.CodexRefreshPatch = codex.NewCredentialRefreshPatchWithDiskBaseline(loaded.Metadata, loaded.Metadata, after.Metadata, true, false, true)
			// Persistence must merge fresh tokens without rewriting unrelated policy.
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Save(t.Context(), after); err != nil {
				t.Fatal(err)
			}
			assertDisk("refreshed-access")
			read()
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			relogin := &coreauth.Auth{ID: loaded.ID, FileName: loaded.FileName, Provider: "codex", Storage: &codex.CodexTokenStorage{AccessToken: "relogin-access", RefreshToken: "relogin-refresh", IDToken: "relogin-id", AccountID: "account-a"}}
			if _, err := store.Save(coreauth.WithAuthCreationIntent(t.Context()), relogin); err != nil {
				t.Fatal(err)
			}
			assertDisk("relogin-access")
			reloaded := read()
			if reloaded.ID != loaded.ID || reloaded.Metadata[config.CodexConvergenceMetadataKey] != tc.value {
				t.Fatal("relogin/reload changed the configured policy or internal owner")
			}
		})
	}
}

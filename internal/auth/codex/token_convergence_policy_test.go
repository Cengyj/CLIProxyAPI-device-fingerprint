package codex

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexTokenStorageRefreshPatchPreservesPolicy(t *testing.T) {
	for _, mode := range []string{"off", "device", "session", " FULL "} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "credential.json")
			before := map[string]any{"type": "codex", "account_id": "account-a", "chatgpt_user_id": "user-a", "access_token": "old-access", "refresh_token": "old-refresh", config.CodexConvergenceMetadataKey: mode}
			if err := WriteJSONFileAtomic(path, before); err != nil {
				t.Fatal(err)
			}
			after := cloneStringAnyMap(before)
			after["access_token"], after["refresh_token"] = "fresh-access", "fresh-refresh"
			storage := &CodexTokenStorage{RefreshPatch: NewCredentialRefreshPatchWithDiskBaseline(before, before, after, true, false, true)}
			if err := storage.SaveTokenToFile(path); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got := ojson.ParseBytes(raw)
			if got.Get(config.CodexConvergenceMetadataKey).String() != mode || got.Get("access_token").String() != "fresh-access" || got.Get("account_id").String() != "account-a" || got.Get("chatgpt_user_id").String() != "user-a" {
				t.Fatal("direct token storage changed the policy or lost the subject or refreshed token")
			}
		})
	}
}

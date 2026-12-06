package codex

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexImageBridgeRefreshPersistencePreservesUnifiedPolicy(t *testing.T) {
	for _, operation := range []string{"preserve", "replace", "null", "delete_mode", "delete_model", "delete_both", "add", "delete_legacy"} {
		t.Run(operation, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "credential.json")
			before := map[string]any{
				"type": "codex", "access_token": "old-access", "refresh_token": "old-refresh", "id_token": "old-id",
				"account_id": "account", "chatgpt_user_id": "user", "client_id": "client", "priority": float64(3), "weight": float64(2),
				config.CodexConvergenceMetadataKey: "device", config.CodexImageBridgeMetadataKey: true, config.CodexImageModelMetadataKey: "gpt-image-2",
			}
			if operation == "add" {
				delete(before, config.CodexConvergenceMetadataKey)
				delete(before, config.CodexImageModelMetadataKey)
			}
			if errWrite := WriteJSONFileAtomic(path, before); errWrite != nil {
				t.Fatal(errWrite)
			}
			after := cloneStringAnyMap(before)
			after["access_token"], after["refresh_token"], after["id_token"] = "new-access", "new-refresh", "new-id"
			patch := NewCredentialRefreshPatchWithDiskBaseline(before, before, after, true, false, true)

			// Order the edit after refresh captured its grant and before its result is saved.
			latest := cloneStringAnyMap(before)
			switch operation {
			case "replace", "add":
				latest[config.CodexConvergenceMetadataKey] = "off"
				latest[config.CodexImageModelMetadataKey] = "gpt-image-2.5"
			case "null":
				latest[config.CodexConvergenceMetadataKey] = nil
				latest[config.CodexImageModelMetadataKey] = nil
			case "delete_mode":
				delete(latest, config.CodexConvergenceMetadataKey)
			case "delete_legacy":
				delete(latest, config.CodexImageBridgeMetadataKey)
			case "delete_model":
				delete(latest, config.CodexImageModelMetadataKey)
			case "delete_both":
				delete(latest, config.CodexConvergenceMetadataKey)
				delete(latest, config.CodexImageModelMetadataKey)
			}
			if errEdit := WithFileLock(path, func() error { return WriteJSONFileAtomic(path, latest) }); errEdit != nil {
				t.Fatal(errEdit)
			}
			storage := &CodexTokenStorage{AccessToken: "new-access", RefreshToken: "new-refresh", IDToken: "new-id", AccountID: "account", Metadata: after, RefreshPatch: patch}
			if errSave := storage.SaveTokenToFile(path); errSave != nil {
				t.Fatal(errSave)
			}
			want := cloneStringAnyMap(latest)
			want["access_token"], want["refresh_token"], want["id_token"] = "new-access", "new-refresh", "new-id"
			assertDisk := func() []byte {
				t.Helper()
				raw, errRead := os.ReadFile(path)
				if errRead != nil {
					t.Fatal(errRead)
				}
				var saved map[string]any
				if errDecode := json.Unmarshal(raw, &saved); errDecode != nil {
					t.Fatal(errDecode)
				}
				if !reflect.DeepEqual(saved, want) {
					t.Fatalf("refresh lost operator policy, restored a deletion, or failed to rotate: got=%#v want=%#v", saved, want)
				}
				return raw
			}
			assertDisk()
			// Reapplying the same result must not resurrect either deleted setting.
			if errSave := storage.SaveTokenToFile(path); errSave != nil {
				t.Fatal(errSave)
			}
			assertDisk()
			if before["access_token"] != "old-access" || after["access_token"] != "new-access" {
				t.Fatal("persistence mutated the captured refresh snapshots")
			}
		})
	}
}

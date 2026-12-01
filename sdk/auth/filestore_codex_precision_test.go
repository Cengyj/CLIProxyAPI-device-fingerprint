package auth

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestFileTokenStoreCodexPrecisionAcrossLifecycle(t *testing.T) {
	const original = `{"type":"codex","access_token":"synthetic-old","refresh_token":"synthetic-refresh","expired":"2099-01-01T00:00:00Z","priority":1e0,"weight":2.0,"request_retry":1.0,"unknown":{"sequence":9007199254740993,"decimal":0.12345678901234567890123456789},"siwc":{"access_token":"synthetic-siwc","refresh_token":"synthetic-siwc-refresh","unknown":[9007199254740993]}}`
	for _, route := range []string{"refresh", "storage", "load-save", "watch-save", "manager-result-refresh"} {
		t.Run(route, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "credential.json")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			store := NewFileTokenStore()
			store.SetBaseDir(dir)
			ctx := context.Background()
			var a *coreauth.Auth
			switch route {
			case "load-save", "manager-result-refresh":
				list, err := store.List(ctx)
				if err != nil || len(list) != 1 {
					t.Fatalf("load: %v count=%d", err, len(list))
				}
				a = list[0]
			case "watch-save":
				list, err := synthesizer.SynthesizeAuthFile(&synthesizer.SynthesisContext{AuthDir: dir}, path, []byte(original))
				if err != nil || len(list) != 1 {
					t.Fatalf("watch: %v count=%d", err, len(list))
				}
				a = list[0]
			default:
				var metadata map[string]any
				if err := json.Unmarshal([]byte(original), &metadata); err != nil {
					t.Fatal(err)
				}
				a = &coreauth.Auth{ID: "credential.json", Provider: "codex", Metadata: metadata}
				if route == "refresh" {
					before := a.Clone()
					a.Metadata["access_token"] = "synthetic-new"
					a.CodexRefreshPatch = codex.NewCredentialRefreshPatch(before.Metadata, a.Metadata, true, false)
				} else {
					a.Storage = &codex.CodexTokenStorage{AccessToken: "synthetic-old", RefreshToken: "synthetic-refresh"}
				}
			}
			if got, ok := a.RequestRetryOverride(); !ok || got != 1 {
				t.Fatalf("legacy numeric request_retry: %d, %v", got, ok)
			}
			if route == "watch-save" && a.Attributes["priority"] != "1" {
				t.Fatalf("legacy numeric priority: %q", a.Attributes["priority"])
			}
			if route == "manager-result-refresh" {
				manager := coreauth.NewManager(store, nil, nil)
				registered, err := manager.Register(ctx, a.Clone())
				if err != nil {
					t.Fatal(err)
				}
				manager.SetResultPolicy(coreauth.ResultPolicyFunc(func(_ context.Context, result coreauth.Result) coreauth.Result {
					return coreauth.Result{AuthID: result.AuthID, Provider: result.Provider, Success: result.Success}
				}))
				manager.MarkResult(ctx, coreauth.Result{AuthID: registered.ID, Provider: "codex", Success: true})
				base, _ := manager.GetByID(registered.ID)
				updated := base.Clone()
				updated.Metadata["access_token"] = "synthetic-rotated"
				updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(base.Metadata, updated.Metadata, true, false)
				if _, _, err := manager.Modify(ctx, base.ID, base.RegistrationEpoch, func(current *coreauth.Auth) error {
					current.Metadata["codex_device_fingerprint"] = "session"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				a, err = manager.UpdateRefreshedAuth(ctx, base, updated)
				if err != nil || a.Metadata["access_token"] != "synthetic-rotated" || a.Metadata["codex_device_fingerprint"] != "session" {
					t.Fatalf("refresh merge lost rotation or settings: %v", err)
				}
				clone := a.Clone()
				encoded, err := json.Marshal(clone.Metadata)
				if err != nil || bytes.Count(encoded, []byte("9007199254740993")) != 2 || !bytes.Contains(encoded, []byte("0.12345678901234567890123456789")) {
					t.Fatalf("manager or clone lost numeric values: %s, %v", encoded, err)
				}
			}
			if route == "storage" {
				if err := a.Storage.SaveTokenToFile(path); err != nil {
					t.Fatal(err)
				}
			} else if _, err := store.Save(ctx, a); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(raw, []byte("9007199254740993")) != 2 || !bytes.Contains(raw, []byte("0.12345678901234567890123456789")) {
				t.Fatalf("credential roundtrip lost unknown numeric values: %s", raw)
			}
		})
	}
}

package auth

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexDeviceFingerprintLoginPlanProvenance(t *testing.T) {
	for _, plan := range []string{"", "free", "team", "business", "enterprise", "edu"} {
		t.Run("plan="+plan, func(t *testing.T) {
			claims := ojson.NewDocString(`{"email":"synthetic@example.test","https://api.openai.com/auth":{"chatgpt_account_id":"account","chatgpt_user_id":"member"}}`)
			if plan != "" {
				if errSet := claims.Set("https://api\\.openai\\.com/auth.chatgpt_plan_type", plan); errSet != nil {
					t.Fatal(errSet)
				}
			}
			bundle := &codex.CodexAuthBundle{TokenData: codex.CodexTokenData{
				IDToken:     "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(claims.Bytes()) + ".sig",
				AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", Email: "synthetic@example.test",
			}}
			auth, errBuild := NewCodexAuthenticator().buildAuthRecord(codex.NewCodexAuth(nil), bundle)
			if errBuild != nil {
				t.Fatal(errBuild)
			}
			wantPlan := plan
			if wantPlan == "" {
				wantPlan = "free"
			}
			if auth.Attributes["plan_type"] != wantPlan || auth.Metadata["plan_type"] != wantPlan {
				t.Fatal("login changed the general default-free behavior")
			}
			if auth.Attributes["plan_type_defaulted"] != strconv.FormatBool(plan == "") || auth.Metadata["plan_type_defaulted"] != (plan == "") {
				t.Fatal("login record lost explicit/default plan distinction")
			}
			storage := auth.Storage.(*codex.CodexTokenStorage)
			storage.SetMetadata(auth.Metadata)
			path := filepath.Join(t.TempDir(), "auth.json")
			if errSave := storage.SaveTokenToFile(path); errSave != nil {
				t.Fatal(errSave)
			}
			raw, errRead := os.ReadFile(path)
			if errRead != nil {
				t.Fatal(errRead)
			}
			if ojson.GetBytes(raw, "plan_type_defaulted").Bool() != (plan == "") || ojson.GetBytes(raw, "plan_type").String() != wantPlan {
				t.Fatal("initial login save lost plan provenance")
			}
		})
	}
}

func TestCodexDeviceFingerprintAccessOnlyReplacementOwnsIdentity(t *testing.T) {
	const fileName = "replacement.json"
	const target = "http://localhost/responses"
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
	claims := ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acc-team-1","chatgpt_user_id":"user-aaa","chatgpt_plan_type":"team"}}`)
	oldToken := "e30." + base64.RawURLEncoding.EncodeToString(claims.Bytes()) + ".sig"
	if err := claims.Set("https://api\\.openai\\.com/auth.chatgpt_user_id", "user-bbb"); err != nil {
		t.Fatal(err)
	}
	newToken := "e30." + base64.RawURLEncoding.EncodeToString(claims.Bytes()) + ".sig"
	stored := ojson.NewDocString(`{"type":"codex","access_token":"old","account_id":"acc-team-1","chatgpt_user_id":"user-aaa","plan_type":"free","plan_type_defaulted":true,"siwc":{"access_token":"independent"}}`)
	if err := stored.Set("id_token", oldToken); err != nil {
		t.Fatal(err)
	}
	const recordID = "c276b0c3-fb08-4c4f-abaa-ec20b7551804"
	for _, tc := range []struct {
		name       string
		fields     map[string]any
		wantAccess string
		wantID     string
	}{
		{"settings-only", map[string]any{}, "old", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"explicit-free", map[string]any{"plan_type": "free"}, "old", "c2a63432-aabe-4908-8fe6-ec89af8327c9"},
		{"explicit-claim-plan-free", map[string]any{"chatgpt_plan_type": "free"}, "old", "c2a63432-aabe-4908-8fe6-ec89af8327c9"},
		{"new-member-in-token", map[string]any{"access_token": "new", "id_token": newToken}, "new", "fd5de10e-f853-4dd0-92f4-ece041b115a9"},
		{"new-bearer-repeats-displaced-token", map[string]any{"access_token": newToken, "id_token": oldToken}, newToken, recordID},
		{"new-bearer-explicit-member", map[string]any{"access_token": newToken, "id_token": oldToken, "account_id": "acc-team-1", "chatgpt_user_id": "user-aaa", "plan_type": "team"}, newToken, "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"new-bearer-same-token-subject", map[string]any{"access_token": oldToken + "2", "id_token": oldToken}, oldToken + "2", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"new-workspace-without-member", map[string]any{"access_token": "new", "account_id": "workspace-b", "plan_type": "team"}, "new", recordID},
		{"new-bearer-without-hints", map[string]any{"access_token": "new"}, "new", recordID},
		{"new-bearer-without-member", map[string]any{"access_token": "new", "account_id": "acc-team-1", "plan_type": "team"}, "new", recordID},
		{"same-bearer-new-token", map[string]any{"access_token": "old", "id_token": newToken}, "old", "fd5de10e-f853-4dd0-92f4-ece041b115a9"},
		{"same-bearer-new-token-without-member", map[string]any{"id_token": makeTestCodexJWT("business", "acc-team-1")}, "old", recordID},
		{"same-bearer-new-workspace", map[string]any{"account_id": "workspace-b", "plan_type": "team"}, "old", recordID},
		{"clear-member", map[string]any{"chatgpt_user_id": ""}, "old", recordID},
		{"clear-account", map[string]any{"account_id": nil}, "old", recordID},
		{"clear-account-repeated-token", map[string]any{"account_id": "", "id_token": oldToken}, "old", recordID},
		{"clear-account-and-token", map[string]any{"account_id": "", "id_token": nil}, "old", recordID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, fileName)
			if err := os.WriteFile(path, stored.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			metadata := map[string]any{"type": "codex", "codex_device_fingerprint": "device"}
			for key, value := range tc.fields {
				metadata[key] = value
			}
			store := NewFileTokenStore()
			store.SetBaseDir(dir)
			var warm helps.CodexDeviceResolver
			before, err := store.List(t.Context())
			if err != nil || len(before) != 1 {
				t.Fatalf("initial auth count = %d: %v", len(before), err)
			}
			if got := warm.Resolve(cfg, before[0], false, target).ID; got != "2d1c341a-5607-4894-ae5e-6cf59c2e7dde" {
				t.Fatalf("initial installation ID = %q", got)
			}
			record := before[0].Clone()
			record.Metadata = metadata
			if _, err := store.Save(t.Context(), record); err != nil {
				t.Fatal(err)
			}
			reloaded, err := store.List(t.Context())
			if err != nil || len(reloaded) != 1 {
				t.Fatalf("reloaded %d records: %v", len(reloaded), err)
			}
			for _, snapshot := range []*coreauth.Auth{record, reloaded[0]} {
				if snapshot.Metadata["access_token"] != tc.wantAccess {
					t.Fatal("selected outer bearer changed during persistence")
				}
				var cold helps.CodexDeviceResolver
				for _, resolver := range []*helps.CodexDeviceResolver{&cold, &warm} {
					if got := resolver.Resolve(cfg, snapshot, false, target).ID; got != tc.wantID {
						t.Errorf("saved installation ID = %q, want %q", got, tc.wantID)
					}
				}
				siwc, _ := snapshot.Metadata["siwc"].(map[string]any)
				if siwc["access_token"] != "independent" || snapshot.Metadata["codex_device_fingerprint"] != "device" {
					t.Fatal("saving the outer credential lost independent SIWC or operator settings")
				}
			}
		})
	}
}

func TestCodexDeviceFingerprintLoginIgnoresForeignAccountClaims(t *testing.T) {
	bundle := &codex.CodexAuthBundle{TokenData: codex.CodexTokenData{
		IDToken: makeTestCodexJWT("team", "acc-team-1"), AccountID: "acc-test-2",
		AccessToken: "new-access", RefreshToken: "new-refresh", Email: "synthetic@example.test", PlanType: "free",
	}}
	record, errBuild := NewCodexAuthenticator().buildAuthRecord(codex.NewCodexAuth(nil), bundle)
	if errBuild != nil {
		t.Fatal(errBuild)
	}
	if record.Metadata["account_id"] != "acc-test-2" || record.Metadata["plan_type"] != "free" {
		t.Fatal("login mixed a foreign JWT plan with the adopted account")
	}
	if _, exists := record.Metadata["chatgpt_plan_type"]; exists {
		t.Fatal("login retained a foreign account plan hint")
	}
	var resolver helps.CodexDeviceResolver
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
	if resolver.Resolve(cfg, record, false, "http://localhost/responses").Enabled {
		t.Fatal("unpersisted login received file provenance")
	}
	store := NewFileTokenStore()
	store.SetBaseDir(t.TempDir())
	if _, err := store.Save(coreauth.WithAuthCreationIntent(t.Context()), record); err != nil {
		t.Fatal(err)
	}
	if resolver.Resolve(cfg, record, false, "http://localhost/responses").ID != "3216ba40-955f-42a6-aabf-a9ac6ae94a30" {
		t.Fatal("login used a foreign account identity")
	}
}

func TestCodexFileCredentialReloadFromStore(t *testing.T) {
	store := NewFileTokenStore()
	store.SetBaseDir(t.TempDir())
	manager := coreauth.NewManager(store, nil, nil)
	original := &coreauth.Auth{
		ID: "runtime.json", Provider: "codex", FileName: "runtime.json",
		Metadata: map[string]any{"type": "codex", "access_token": "synthetic", "codex_device_fingerprint": "device"},
	}
	ctx := t.Context()
	runtimeAuth, err := manager.Register(ctx, original)
	if err != nil || runtimeAuth.IsActiveCodexFileCredential() {
		t.Fatalf("ordinary registration/save assigned file origin: %v", err)
	}
	load := func() *coreauth.Auth {
		t.Helper()
		if err := manager.Load(ctx); err != nil {
			t.Fatal(err)
		}
		current, ok := manager.GetByID(original.ID)
		if !ok || !current.IsActiveCodexFileCredential() {
			t.Fatal("the local store did not publish an eligible file credential")
		}
		return current
	}
	first := load()
	second := load()
	if !first.IsRetiredCodexFileCredential() || first.CodexFileCredentialDone() == second.CodexFileCredentialDone() ||
		runtimeAuth.IsActiveCodexFileCredential() {
		t.Fatal("cold loader transferred file eligibility to an earlier registration")
	}
	if err := store.Delete(ctx, original.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := manager.GetByID(original.ID); ok || !second.IsRetiredCodexFileCredential() {
		t.Fatal("reload after deleting the file retained its registration")
	}
}

func TestCodexFileCredentialEquivalentWatcherReadKeepsSocketLifetime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "one.json")
	const data = `{"type":"codex","access_token":"synthetic-one","account_id":"workspace-a","chatgpt_user_id":"member-one","plan_type":"self_serve_business_prolite","websockets":true}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	store := NewFileTokenStore()
	store.SetBaseDir(dir)
	manager := coreauth.NewManager(store, nil, nil)
	if err := manager.Load(ctx); err != nil {
		t.Fatal(err)
	}
	cold, ok := manager.GetByID("one.json")
	if !ok || !cold.IsActiveCodexFileCredential() {
		t.Fatal("cold loader did not select the file credential")
	}
	saved, err := manager.Update(ctx, cold.Clone())
	if err != nil || saved.Attributes["chatgpt_user_id"] != "member-one" || saved.CodexFileCredentialDone() != cold.CodexFileCredentialDone() {
		t.Fatalf("ordinary post-save identity projection closed the socket lifetime: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	files, err := synthesizer.SynthesizeAuthFile(&synthesizer.SynthesisContext{AuthDir: dir}, path, raw)
	if err != nil || len(files) != 1 || files[0].Attributes["chatgpt_user_id"] != "" {
		t.Fatalf("unexpected watcher projection: %v", err)
	}
	watched, err := manager.Update(coreauth.WithSkipPersist(ctx), files[0])
	if err != nil || !watched.IsActiveCodexFileCredential() || watched.CodexFileCredentialDone() != cold.CodexFileCredentialDone() || cold.IsRetiredCodexFileCredential() {
		t.Fatalf("equivalent watcher observation closed the socket lifetime: %v", err)
	}
}

func TestCodexDeviceFingerprintReloginReplacesCredentialIdentity(t *testing.T) {
	for _, scenario := range []struct {
		name, account, user, plan, want string
	}{
		{"member-change", "acc-team-1", "user-bbb", "team", "fd5de10e-f853-4dd0-92f4-ece041b115a9"},
		{"account-change", "acc-test-2", "", "free", "3216ba40-955f-42a6-aabf-a9ac6ae94a30"},
		{"missing-member", "acc-team-1", "", "team", "38c7c364-2427-4d06-b94e-823bb0ccb808"},
		{"missing-account-and-plan", "", "", "", "1318bcb2-1f7d-477a-8ab8-a399dca931c6"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dir := t.TempDir()
			claims := ojson.NewDocString(`{"email":"synthetic@example.test","https://api.openai.com/auth":{}}`)
			for key, value := range map[string]string{
				"chatgpt_account_id": scenario.account, "chatgpt_user_id": scenario.user, "chatgpt_plan_type": scenario.plan,
			} {
				if value != "" {
					if errSet := claims.Set("https://api\\.openai\\.com/auth."+key, value); errSet != nil {
						t.Fatal(errSet)
					}
				}
			}
			bundle := &codex.CodexAuthBundle{TokenData: codex.CodexTokenData{
				IDToken:     "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(claims.Bytes()) + ".sig",
				AccessToken: "new-access", RefreshToken: "new-refresh", AccountID: scenario.account,
				Email: "synthetic@example.test", PlanType: scenario.plan,
			}}
			record, errBuild := NewCodexAuthenticator().buildAuthRecord(codex.NewCodexAuth(nil), bundle)
			if errBuild != nil {
				t.Fatal(errBuild)
			}
			path := filepath.Join(dir, record.FileName)
			previous := ojson.NewDocString(`{"type":"codex","access_token":"old-access","refresh_token":"old-refresh","account_id":"acc-team-1","chatgpt_user_id":"user-aaa","chatgpt_plan_type":"team","plan_type":"team","plan_type_defaulted":false,"codex_device_fingerprint":"device","operator_note":"keep","header":{"X-Operator":"keep"},"use_siwc":false,"siwc":{"access_token":"siwc-access","refresh_token":"siwc-refresh"}}`)
			if errSet := previous.Set("id_token", makeTestCodexJWT("team", "acc-team-1")); errSet != nil {
				t.Fatal(errSet)
			}
			if errWrite := os.WriteFile(path, previous.Bytes(), 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			store := NewFileTokenStore()
			manager := NewManager(store, &dummyAuthenticator{provider: "codex", record: record})
			cfg := &config.Config{AuthDir: dir, Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
			loggedIn, savedPath, errLogin := manager.Login(context.Background(), "codex", cfg, nil)
			if errLogin != nil {
				t.Fatal(errLogin)
			}
			if savedPath != path {
				t.Fatal("re-login did not replace the matching credential file")
			}
			raw, errRead := os.ReadFile(path)
			if errRead != nil {
				t.Fatal(errRead)
			}
			disk := ojson.NewDoc(raw)
			if disk.Get("access_token").String() != "new-access" || disk.Get("refresh_token").String() != "new-refresh" || disk.Get("id_token").String() != bundle.TokenData.IDToken {
				t.Fatal("re-login did not adopt the new credential version")
			}
			if disk.Get("operator_note").String() != "keep" || disk.Get("header.X-Operator").String() != "keep" || disk.Get("codex_device_fingerprint").String() != "device" || disk.Get("siwc.access_token").String() != "siwc-access" || disk.Get("use_siwc").Bool() {
				t.Fatal("re-login lost administrator settings or independent SIWC credentials")
			}
			auths, errSynthesize := synthesizer.SynthesizeAuthFile(&synthesizer.SynthesisContext{Config: cfg, AuthDir: dir, IDGenerator: synthesizer.NewStableIDGenerator()}, path, raw)
			if errSynthesize != nil || len(auths) != 1 {
				t.Fatalf("reload failed: %v count=%d", errSynthesize, len(auths))
			}
			for _, auth := range []*coreauth.Auth{loggedIn, auths[0]} {
				var resolver helps.CodexDeviceResolver
				id := resolver.Resolve(cfg, auth, false, "http://localhost/responses").ID
				if id != scenario.want {
					t.Errorf("new login used the prior credential identity, got %s", id)
				}
			}
			if got := disk.Get("chatgpt_user_id").String(); got != "" && got != scenario.user {
				t.Error("persisted login retained a stale member hint")
			}
		})
	}
}

// BuildCodexAuthRecordForTest exposes the real login-record builder to external
// integration tests without adding an executor dependency to the auth package.
func BuildCodexAuthRecordForTest(bundle *codex.CodexAuthBundle) (*coreauth.Auth, error) {
	return NewCodexAuthenticator().buildAuthRecord(codex.NewCodexAuth(nil), bundle)
}

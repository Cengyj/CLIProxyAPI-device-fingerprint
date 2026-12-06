package management

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func codexIdentityV8Request(t *testing.T, router http.Handler, method, path, body, etag string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if etag != "" {
		req.Header.Set("If-Match", etag)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func codexIdentityV8Status(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("HTTP status=%d, want %d: %s", rec.Code, want, rec.Body.String())
	}
}

func codexIdentityV8Read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCodexIdentityV8ConfigCRUDAndReload(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) { testCodexIdentityV8ConfigCRUDAndReload(t, mode) })
	}
}

func testCodexIdentityV8ConfigCRUDAndReload(t *testing.T, mode config.CodexConvergenceMode) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("config-version: 8\nserver: {port: 8317}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{cfg: cfg, configFilePath: path}
	reloaded := make(chan *config.Config, 8)
	h.SetConfigReloadHook(func(_ context.Context, next *config.Config) { reloaded <- next })
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		router.Handle(method, "/v8/management/config", h.ConfigV8)
		router.Handle(method, "/v8/management/config.yaml", h.ConfigV8)
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
	const group = "/v8/management/config/oauth/providers/codex/identity-convergence"
	const leaf = group + "/mode"
	fileETag := func() string { return `"` + config.ComputeSourceHash(codexIdentityV8Read(t, path)) + `"` }
	assertPublished := func(want config.CodexConvergenceMode) {
		t.Helper()
		loaded, errLoad := config.LoadConfig(path)
		if errLoad != nil || loaded.Codex.IdentityConvergence.Mode != want {
			t.Fatalf("persisted mode mismatch: config=%v err=%v", loaded, errLoad)
		}
		if got := h.configSnapshot().Codex.IdentityConvergence.Mode; got != want {
			t.Fatalf("handler snapshot mode=%s, want %s", got, want)
		}
		select {
		case next := <-reloaded:
			if next.Codex.IdentityConvergence.Mode != want || next.SourceHash != loaded.SourceHash {
				t.Fatal("reload hook did not receive the exact persisted snapshot")
			}
			next.Codex.IdentityConvergence.Mode = "mutated-test-copy"
			if h.configSnapshot().Codex.IdentityConvergence.Mode != want {
				t.Fatal("reload hook shares mutable config with the handler")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("configuration reload hook was not invoked")
		}
	}
	initialETag := fileETag()
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, leaf, "", ""), http.StatusNotFound)
	if h.configSnapshot().Codex.IdentityConvergence.Mode != "" {
		t.Fatal("missing configuration did not preserve the off default")
	}
	put := codexIdentityV8Request(t, router, http.MethodPut, leaf, `" `+strings.ToUpper(string(mode))+` "`, initialETag)
	codexIdentityV8Status(t, put, http.StatusOK)
	assertPublished(mode)
	if put.Header().Get("ETag") != fileETag() {
		t.Fatal("mode write did not return the persisted ETag")
	}
	get := codexIdentityV8Request(t, router, http.MethodGet, leaf, "", "")
	codexIdentityV8Status(t, get, http.StatusOK)
	if value, errParse := config.ParseCodexConvergenceMode(ojson.ParseBytes(get.Body.Bytes()).String()); errParse != nil || value != mode {
		t.Fatal("mode GET does not round-trip the normalized mode")
	}
	before := codexIdentityV8Read(t, path)
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := codexIdentityV8Request(t, router, method, leaf, `"off"`, initialETag)
		codexIdentityV8Status(t, rec, http.StatusPreconditionFailed)
		if !bytes.Equal(before, codexIdentityV8Read(t, path)) || h.configSnapshot().Codex.IdentityConvergence.Mode != mode {
			t.Fatalf("stale %s changed the identity policy", method)
		}
	}
	for _, raw := range []string{`true`, `1`, `{}`, `[]`, `"unknown"`, `"device-extra"`} {
		t.Run("invalid_"+raw, func(t *testing.T) {
			rec := codexIdentityV8Request(t, router, http.MethodPut, leaf, raw, fileETag())
			codexIdentityV8Status(t, rec, http.StatusUnprocessableEntity)
			if !bytes.Equal(before, codexIdentityV8Read(t, path)) || h.configSnapshot().Codex.IdentityConvergence.Mode != mode {
				t.Fatal("invalid mode replaced the persisted or active snapshot")
			}
		})
	}
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, group, `{"mode":"off"}`, fileETag()), http.StatusOK)
	assertPublished(config.CodexConvergenceOff)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodDelete, leaf, "", fileETag()), http.StatusOK)
	assertPublished("")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, leaf, "", ""), http.StatusNotFound)
	for _, raw := range []string{`null`, `""`} {
		codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPut, leaf, raw, fileETag()), http.StatusOK)
		assertPublished("")
	}
	yaml := "config-version: 8\nserver: {port: 8317}\noauth:\n  providers:\n    codex:\n      identity-convergence: {mode: " + string(mode) + "}\n"
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPut, "/v8/management/config.yaml", yaml, fileETag()), http.StatusOK)
	assertPublished(mode)
	if h.configSnapshot().ForAPIKey().Codex.IdentityConvergence.Mode != "" {
		t.Fatal("v8 OAuth identity policy leaked into API-key configuration")
	}
}

func newCodexIdentityV8Credentials(t *testing.T) (*Handler, *gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	authDir := t.TempDir()
	store := sdkAuth.NewFileTokenStore()
	store.SetBaseDir(authDir)
	cfg := &config.Config{AuthDir: authDir}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	manager := coreauth.NewManager(store, nil, nil)
	manager.SetConfig(cfg)
	h := &Handler{cfg: cfg, authManager: manager, tokenStore: store}
	router := gin.New()
	v8 := router.Group("/v8/management", func(c *gin.Context) {
		c.Set(ConfigV8ContextKey, true)
		c.Next()
	})
	v8.POST("/credentials", h.UploadAuthFileV8)
	v8.PATCH("/credentials/fields", h.PatchAuthFileFields)
	v8.DELETE("/credentials", h.DeleteAuthFileV8)
	return h, router, filepath.Join(authDir, "fixture.json")
}

func codexIdentityV8Fixture(t *testing.T, mode string) string {
	t.Helper()
	doc := ojson.NewDocString(`{"type":"codex","account_id":"account-local","chatgpt_user_id":"user-local","access_token":"local-access","refresh_token":"local-refresh","id_token":"local-id","client_id":"local-client","priority":3,"weight":2,"note":"preserve"}`)
	if mode != "" {
		if err := doc.SetRaw(config.CodexConvergenceMetadataKey, mode); err != nil {
			t.Fatal(err)
		}
	}
	return doc.String()
}

func codexIdentityV8Credential(t *testing.T, h *Handler) *coreauth.Auth {
	t.Helper()
	auth, found := h.authManager.GetByID("fixture.json")
	if !found || auth == nil || auth.Provider != "codex" {
		t.Fatal("uploaded credential did not publish the expected Auth.ID/provider")
	}
	return auth
}

func TestCodexIdentityV8CredentialUploadValidation(t *testing.T) {
	for _, mode := range []string{"", `null`, `""`, `"off"`, `" DEVICE "`} {
		t.Run("valid_"+mode, func(t *testing.T) {
			h, router, path := newCodexIdentityV8Credentials(t)
			raw := codexIdentityV8Fixture(t, mode)
			rec := codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", raw, "")
			codexIdentityV8Status(t, rec, http.StatusOK)
			stored := ojson.ParseBytes(codexIdentityV8Read(t, path))
			if mode == `" DEVICE "` {
				if stored.Get(config.CodexConvergenceMetadataKey).String() != "device" {
					t.Fatal("import did not persist the canonical policy")
				}
			} else if string(codexIdentityV8Read(t, path)) != raw {
				t.Fatal("valid import changed unrelated payload bytes")
			}
			auth := codexIdentityV8Credential(t, h)
			if mode == `" DEVICE "` && (auth.Metadata[config.CodexConvergenceMetadataKey] != "device" || !auth.FileSnapshotMatchesDisk()) {
				t.Fatal("canonical upload did not publish the exact persisted policy snapshot")
			}
			got, err := config.ParseCodexConvergenceMode(auth.Metadata[config.CodexConvergenceMetadataKey])
			if err != nil || (mode == `" DEVICE "` && got != config.CodexConvergenceDevice) || (mode == `"off"` && got != config.CodexConvergenceOff) {
				t.Fatal("published override does not match uploaded policy")
			}
		})
	}
	for _, mode := range []string{`true`, `0`, `{}`, `[]`, `"unknown"`, `"device-extra"`} {
		for _, existing := range []bool{false, true} {
			t.Run(mode+"/existing_"+map[bool]string{false: "false", true: "true"}[existing], func(t *testing.T) {
				h, router, path := newCodexIdentityV8Credentials(t)
				var before []byte
				var authBefore *coreauth.Auth
				if existing {
					codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, `"device"`), ""), http.StatusOK)
					before = codexIdentityV8Read(t, path)
					authBefore = codexIdentityV8Credential(t, h)
				}
				rec := codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, mode), "")
				codexIdentityV8Status(t, rec, http.StatusBadRequest)
				if existing {
					if !bytes.Equal(before, codexIdentityV8Read(t, path)) || !reflect.DeepEqual(authBefore, codexIdentityV8Credential(t, h)) {
						t.Fatal("invalid upload replaced disk or live credential")
					}
				} else if _, err := os.Stat(path); !os.IsNotExist(err) || len(h.authManager.List()) != 0 {
					t.Fatal("invalid first upload created disk or live credential")
				}
			})
		}
	}
}

func TestCodexIdentityV8CredentialPatchValidationAndInheritance(t *testing.T) {
	for _, tt := range []struct {
		name, key, value string
		status           int
		want             config.CodexConvergenceMode
	}{
		{name: "explicit_off", key: config.CodexConvergenceMetadataKey, value: `"off"`, status: http.StatusOK, want: config.CodexConvergenceOff},
		{name: "normalized", key: " codex_convergence_mode ", value: `" DEVICE "`, status: http.StatusOK, want: config.CodexConvergenceDevice},
		{name: "null_inherits", key: config.CodexConvergenceMetadataKey, value: `null`, status: http.StatusOK},
		{name: "empty_inherits", key: config.CodexConvergenceMetadataKey, value: `" "`, status: http.StatusOK},
		{name: "boolean", key: config.CodexConvergenceMetadataKey, value: `true`, status: http.StatusBadRequest},
		{name: "number", key: config.CodexConvergenceMetadataKey, value: `1`, status: http.StatusBadRequest},
		{name: "object", key: config.CodexConvergenceMetadataKey, value: `{}`, status: http.StatusBadRequest},
		{name: "array", key: config.CodexConvergenceMetadataKey, value: `[]`, status: http.StatusBadRequest},
		{name: "unknown", key: config.CodexConvergenceMetadataKey, value: `"unknown"`, status: http.StatusBadRequest},
		{name: "invalid_suffix", key: config.CodexConvergenceMetadataKey, value: `"device-extra"`, status: http.StatusBadRequest},
		{name: "nested_scalar_bypass", key: config.CodexConvergenceMetadataKey + ".nested", value: `"device"`, status: http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, router, path := newCodexIdentityV8Credentials(t)
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, `"device"`), ""), http.StatusOK)
			before := codexIdentityV8Read(t, path)
			authBefore := codexIdentityV8Credential(t, h)
			doc := ojson.NewDocString(`{"name":"fixture.json"}`)
			if err := doc.SetRaw(strings.ReplaceAll(tt.key, ".", `\.`), tt.value); err != nil {
				t.Fatal(err)
			}
			rec := codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", doc.String(), "")
			codexIdentityV8Status(t, rec, tt.status)
			auth := codexIdentityV8Credential(t, h)
			if tt.status != http.StatusOK {
				if !bytes.Equal(before, codexIdentityV8Read(t, path)) || !reflect.DeepEqual(authBefore, auth) {
					t.Fatal("rejected patch changed disk or live credential")
				}
				return
			}
			mode, err := config.ParseCodexConvergenceMode(auth.Metadata[config.CodexConvergenceMetadataKey])
			if err != nil || mode != tt.want {
				t.Fatalf("live override=%s err=%v, want %s", mode, err, tt.want)
			}
			stored := ojson.ParseBytes(codexIdentityV8Read(t, path))
			if tt.value != `null` && (auth.Metadata[config.CodexConvergenceMetadataKey] != string(tt.want) || stored.Get(config.CodexConvergenceMetadataKey).String() != string(tt.want)) {
				t.Fatal("patch did not persist and publish the canonical mode")
			}
			storedMode, err := config.ParseCodexConvergenceMode(stored.Get(config.CodexConvergenceMetadataKey).Value())
			if err != nil || storedMode != tt.want {
				t.Fatalf("persisted override=%s err=%v, want %s", storedMode, err, tt.want)
			}
			for _, field := range []string{"account_id", "chatgpt_user_id", "client_id", "priority", "weight", "note", "access_token", "refresh_token", "id_token"} {
				if !reflect.DeepEqual(auth.Metadata[field], authBefore.Metadata[field]) || stored.Get(field).Raw != ojson.GetBytes(before, field).Raw {
					t.Errorf("policy patch changed unrelated field %s", field)
				}
			}
		})
	}
}

func TestCodexIdentityV8CredentialReloginPreservesOverride(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		t.Run(mode, func(t *testing.T) {
			h, router, path := newCodexIdentityV8Credentials(t)
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, `"`+mode+`"`), ""), http.StatusOK)
			tokens := &codex.CodexTokenStorage{Type: "codex", AccountID: "account-local", AccessToken: "new-local-access", RefreshToken: "new-local-refresh", IDToken: "new-local-id", Expire: "2030-12-31T23:59:59Z"}
			record := &coreauth.Auth{ID: "fixture.json", FileName: "fixture.json", Provider: "codex", Storage: tokens, Metadata: map[string]any{"account_id": tokens.AccountID}}
			if saved, err := h.saveTokenRecord(context.Background(), record); err != nil || saved != path {
				t.Fatalf("re-login persistence path=%s err=%v", saved, err)
			}
			stored := ojson.ParseBytes(codexIdentityV8Read(t, path))
			for _, field := range []string{config.CodexConvergenceMetadataKey, "account_id", "chatgpt_user_id", "client_id", "priority", "weight", "note"} {
				if stored.Get(field).Raw != ojson.Get(codexIdentityV8Fixture(t, `"`+mode+`"`), field).Raw {
					t.Errorf("re-login lost policy or metadata field %s", field)
				}
			}
			if stored.Get("access_token").String() != tokens.AccessToken || stored.Get("refresh_token").String() != tokens.RefreshToken {
				t.Fatal("re-login failed to replace token material")
			}
			current := codexIdentityV8Credential(t, h)
			if current.Metadata[config.CodexConvergenceMetadataKey] != mode || current.Metadata["access_token"] != tokens.AccessToken {
				t.Fatal("re-login did not publish the persisted policy and token together")
			}
		})
	}
}

func TestCodexIdentityV8CredentialDeleteAndReuploadDoesNotRestoreOverride(t *testing.T) {
	h, router, path := newCodexIdentityV8Credentials(t)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, `"off"`), ""), http.StatusOK)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodDelete, "/v8/management/credentials?name=fixture.json", "", ""), http.StatusOK)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("deleted credential file remains present")
	}
	if current, found := h.authManager.GetByID("fixture.json"); found && current != nil && !current.Disabled {
		t.Fatal("deleted credential remains active")
	}
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, ""), ""), http.StatusOK)
	current := codexIdentityV8Credential(t, h)
	if _, exists := current.Metadata[config.CodexConvergenceMetadataKey]; exists {
		t.Fatal("re-upload restored an override from the deleted credential")
	}
	if ojson.GetBytes(codexIdentityV8Read(t, path), config.CodexConvergenceMetadataKey).Exists() {
		t.Fatal("re-upload persisted an override absent from the new input")
	}
	if current.Disabled || h.configSnapshot().Codex.IdentityConvergence.Mode != config.CodexConvergenceDevice {
		t.Fatal("replacement credential is not eligible to inherit the active policy")
	}
}

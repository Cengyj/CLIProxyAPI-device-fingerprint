package management

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func codexSummaryRoutes(h *Handler, router *gin.Engine) {
	router.GET("/v8/management/credentials", func(c *gin.Context) {
		c.Set(ConfigV8ContextKey, true)
		h.ListAuthFiles(c)
	})
	router.GET("/v0/management/auth-files", h.ListAuthFiles)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		router.Handle(method, "/v8/management/config", h.ConfigV8)
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
}

func codexSummaryRead(t *testing.T, router http.Handler) (codexConvergenceSummary, []byte) {
	t.Helper()
	rec := codexIdentityV8Request(t, router, http.MethodGet, "/v8/management/credentials?name=fixture.json", "", "")
	codexIdentityV8Status(t, rec, http.StatusOK)
	var payload struct {
		Files []struct {
			Summary codexConvergenceSummary `json:"codex_convergence"`
		} `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || len(payload.Files) != 1 {
		t.Fatalf("invalid credential readback: err=%v body=%s", err, rec.Body.String())
	}
	return payload.Files[0].Summary, rec.Body.Bytes()
}

func TestCodexConvergenceSummaryV8PolicyReadback(t *testing.T) {
	h, router, authPath := newCodexIdentityV8Credentials(t)
	codexSummaryRoutes(h, router)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("config-version: 8\nserver: {port: 8317}\noauth:\n  auth-dir: "+filepath.Dir(authPath)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	h.configFilePath = path
	h.SetConfig(cfg)
	h.authManager.SetConfig(cfg)
	h.SetConfigReloadHook(func(_ context.Context, next *config.Config) { h.authManager.SetConfig(next) })
	fixture := ojson.NewDocString(codexIdentityV8Fixture(t, ""))
	_ = fixture.Set("disabled", false)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", fixture.String(), ""), http.StatusOK)
	var original map[string]any
	if err := json.Unmarshal(codexIdentityV8Read(t, authPath), &original); err != nil {
		t.Fatal(err)
	}
	const leaf = "/v8/management/config/oauth/providers/codex/identity-convergence/mode"
	setGlobal := func(mode string) {
		t.Helper()
		read := codexIdentityV8Request(t, router, http.MethodGet, "/v8/management/config", "", "")
		codexIdentityV8Status(t, read, http.StatusOK)
		rec := codexIdentityV8Request(t, router, http.MethodPut, leaf, `"`+mode+`"`, read.Header().Get("ETag"))
		codexIdentityV8Status(t, rec, http.StatusOK)
		codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, leaf, "", ""), http.StatusOK)
	}
	for _, global := range []string{"off", "device"} {
		setGlobal(global)
		for _, override := range []string{"inherit", "off", "device"} {
			t.Run(global+"/"+override, func(t *testing.T) {
				value := `"` + override + `"`
				if override == "inherit" {
					value = `null`
				}
				rec := codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", `{"name":"fixture.json","codex_convergence_mode":`+value+`}`, "")
				codexIdentityV8Status(t, rec, http.StatusOK)
				summary, body := codexSummaryRead(t, router)
				want, source := override, "credential"
				if override == "inherit" {
					want, source = global, "global"
					if summary.CredentialMode != nil {
						t.Fatal("inheritance was represented as an explicit mode")
					}
				} else if summary.CredentialMode == nil || string(*summary.CredentialMode) != override {
					t.Fatal("credential selection does not match persisted override")
				}
				if string(summary.GlobalMode) != global || string(summary.EffectiveMode) != want || summary.Source != source || !summary.Editable || summary.Scope != "ordinary_codex_oauth" {
					t.Fatalf("incorrect policy readback: %+v", summary)
				}
				for _, secret := range []string{"local-access", "local-refresh", "local-id", "local-client"} {
					if strings.Contains(string(body), secret) {
						t.Fatal("credential list exposed a secret")
					}
				}
				var stored map[string]any
				if err := json.Unmarshal(codexIdentityV8Read(t, authPath), &stored); err != nil {
					t.Fatal(err)
				}
				delete(stored, config.CodexConvergenceMetadataKey)
				if !reflect.DeepEqual(stored, original) {
					t.Fatalf("single-field policy patch changed other credential fields: got=%v want=%v", stored, original)
				}
				auth := codexIdentityV8Credential(t, h)
				actual, _ := coreauth.CodexConvergencePolicy(h.configSnapshot(), auth, false)
				if string(actual) != want {
					t.Fatal("runtime policy differs from management readback")
				}
				if excluded, _ := coreauth.CodexConvergencePolicy(h.configSnapshot(), auth, true); excluded != config.CodexConvergenceOff {
					t.Fatal("ordinary OAuth summary changed actual SIWC policy")
				}
			})
		}
	}
	setGlobal("off")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", `{"name":"fixture.json","codex_convergence_mode":null}`, ""), http.StatusOK)
	if summary, _ := codexSummaryRead(t, router); summary.EffectiveMode != config.CodexConvergenceOff || summary.CredentialMode != nil {
		t.Fatal("reset inheritance did not immediately adopt global off")
	}
	setGlobal("device")
	if summary, _ := codexSummaryRead(t, router); summary.EffectiveMode != config.CodexConvergenceDevice || summary.Source != "global" {
		t.Fatal("inherited policy did not follow subsequent global update")
	}
	before := codexIdentityV8Read(t, authPath)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", `{"name":"fixture.json","codex_convergence_mode":"inherit"}`, ""), http.StatusBadRequest)
	if string(before) != string(codexIdentityV8Read(t, authPath)) {
		t.Fatal("rejected policy persisted changes")
	}
	if summary, _ := codexSummaryRead(t, router); summary.EffectiveMode != config.CodexConvergenceDevice || summary.Source != "global" {
		t.Fatal("failed save changed server readback")
	}
	legacy := codexIdentityV8Request(t, router, http.MethodGet, "/v0/management/auth-files", "", "")
	if strings.Contains(legacy.Body.String(), "codex_convergence") {
		t.Fatal("new metadata leaked into the frozen v0 surface")
	}
}

func TestCodexConvergenceSummaryV8EligibilityAndInvalidPolicy(t *testing.T) {
	for _, test := range []struct {
		name, reason, source string
		mode                 config.CodexConvergenceMode
		edit                 func(*coreauth.Auth)
	}{
		{name: "nested_siwc_keeps_outer_oauth", source: "global", mode: config.CodexConvergenceDevice, edit: func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "synthetic-nested", "refresh_token": "synthetic-nested-refresh"}
		}},
		{name: "api_key", reason: "api_key", source: "outside_scope", mode: config.CodexConvergenceOff, edit: func(a *coreauth.Auth) { a.Attributes[coreauth.AttributeAPIKey] = "synthetic-api-key" }},
		{name: "runtime_only", reason: "runtime_only", source: "global", mode: config.CodexConvergenceDevice, edit: func(a *coreauth.Auth) { a.Attributes[coreauth.AttributeRuntimeOnly] = "true" }},
		{name: "no_outer_oauth", reason: "missing_outer_oauth", source: "outside_scope", mode: config.CodexConvergenceOff, edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "access_token")
			delete(a.Metadata, "refresh_token")
			a.Metadata["siwc"] = map[string]any{"access_token": "synthetic-nested"}
		}},
		{name: "invalid_policy_is_not_inheritance", source: "invalid_credential_policy", mode: config.CodexConvergenceOff, edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, router, _ := newCodexIdentityV8Credentials(t)
			codexSummaryRoutes(h, router)
			fixture := ojson.NewDocString(codexIdentityV8Fixture(t, ""))
			if test.name == "no_outer_oauth" {
				_ = fixture.Delete("access_token")
				_ = fixture.Delete("refresh_token")
			}
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", fixture.String(), ""), http.StatusOK)
			auth := codexIdentityV8Credential(t, h)
			if _, _, err := h.authManager.Modify(context.Background(), auth.ID, auth.RegistrationEpoch, func(current *coreauth.Auth) error {
				test.edit(current)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			summary, body := codexSummaryRead(t, router)
			if summary.Source != test.source || summary.EffectiveMode != test.mode || summary.UnavailableReason != test.reason || summary.Editable != (test.reason == "") {
				t.Fatalf("unexpected summary: %+v", summary)
			}
			for _, secret := range []string{"synthetic-api-key", "synthetic-nested"} {
				if strings.Contains(string(body), secret) {
					t.Fatal("summary exposed excluded credential secrets")
				}
			}
		})
	}
}

func TestCodexConvergenceSummaryV8DiskFallbackIsReadOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "fixture.json")
	if err := os.WriteFile(path, []byte(codexIdentityV8Fixture(t, `"off"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AuthDir: filepath.Dir(path)}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	h := &Handler{cfg: cfg}
	router := gin.New()
	codexSummaryRoutes(h, router)
	summary, body := codexSummaryRead(t, router)
	if summary.Editable || summary.UnavailableReason != "manager_unavailable" || summary.CredentialMode == nil || *summary.CredentialMode != config.CodexConvergenceOff || summary.EffectiveMode != config.CodexConvergenceOff {
		t.Fatalf("disk fallback advertised editable or incorrect mode: %+v", summary)
	}
	if strings.Contains(string(body), "local-access") || strings.Contains(string(body), "local-refresh") {
		t.Fatal("disk fallback exposed token data")
	}
	legacy := codexIdentityV8Request(t, router, http.MethodGet, "/v0/management/auth-files", "", "")
	if ojson.GetBytes(legacy.Body.Bytes(), "files.0.codex_convergence").Exists() {
		t.Fatal("disk fallback changed the frozen v0 shape")
	}
}

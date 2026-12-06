package management

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexIdentityV8InvalidModeEditsKeepSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, value := range []string{"session", " FULL "} {
		t.Run(value, func(t *testing.T) {
			source := []byte("config-version: 8\nserver: {port: 8317, server-id: 11111111-1111-4111-8111-111111111111}\noauth: {providers: {codex: {identity-convergence: {mode: 'device'}}}}\n")
			cfg, err := config.ParseConfigBytes(source)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, source, 0o600); err != nil {
				t.Fatal(err)
			}
			h := &Handler{cfg: cfg, configFilePath: path}
			router := gin.New()
			for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				router.Handle(method, "/v8/management/config", h.ConfigV8)
				router.Handle(method, "/v8/management/config.yaml", h.ConfigV8)
				router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
			}
			const leaf = "/v8/management/config/oauth/providers/codex/identity-convergence/mode"
			etag := `"` + config.ComputeSourceHash(source) + `"`
			for _, tc := range []struct{ method, path, body string }{
				{http.MethodPut, leaf, `"` + value + `"`},
				{http.MethodPatch, "/v8/management/config/oauth/providers/codex", `{"identity-convergence":{"mode":"` + value + `"}}`},
				{http.MethodPatch, "/v8/management/config", `{"oauth":{"providers":{"codex":{"identity-convergence":{"mode":"` + value + `"}}}}}`},
				{http.MethodPut, "/v8/management/config.yaml", strings.Replace(string(source), "'device'", "'"+value+"'", 1)},
			} {
				rec := codexIdentityV8Request(t, router, tc.method, tc.path, tc.body, etag)
				codexIdentityV8Status(t, rec, http.StatusUnprocessableEntity)
				if !strings.Contains(rec.Body.String(), "invalid codex identity convergence mode") {
					t.Fatalf("edit failed for an unrelated reason: %s", rec.Body.String())
				}
				if !bytes.Equal(codexIdentityV8Read(t, path), source) || h.configSnapshot().Codex.IdentityConvergence.Mode != config.CodexConvergenceDevice {
					t.Fatal("rejected edit changed disk or runtime policy")
				}
			}
		})
	}
}

func TestCodexIdentityV8InvalidCredentialPolicyImportAndReadback(t *testing.T) {
	for _, value := range []string{"session", " FULL "} {
		t.Run(value, func(t *testing.T) {
			h, router, path := newCodexIdentityV8Credentials(t)
			router.GET("/v8/management/credentials/download", func(c *gin.Context) { c.Set(ConfigV8ContextKey, true); h.DownloadAuthFile(c) })
			raw := codexIdentityV8Fixture(t, `"`+value+`"`)
			rec := codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", raw, "")
			codexIdentityV8Status(t, rec, http.StatusBadRequest)
			if len(h.authManager.List()) != 0 {
				t.Fatal("invalid upload published a credential")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("invalid upload created a credential file: %v", err)
			}
			valid := codexIdentityV8Fixture(t, `"device"`)
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", valid, ""), http.StatusOK)
			stored := codexIdentityV8Read(t, path)
			patch := codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", `{"name":"fixture.json","codex_convergence_mode":"`+value+`"}`, "")
			codexIdentityV8Status(t, patch, http.StatusBadRequest)
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", raw, ""), http.StatusBadRequest)
			if !bytes.Equal(codexIdentityV8Read(t, path), stored) || codexIdentityV8Credential(t, h).Metadata[config.CodexConvergenceMetadataKey] != "device" {
				t.Fatal("invalid metadata edit replaced the valid policy")
			}
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			download := codexIdentityV8Request(t, router, http.MethodGet, "/v8/management/credentials/download?name=fixture.json", "", "")
			codexIdentityV8Status(t, download, http.StatusOK)
			if download.Body.String() != raw || string(codexIdentityV8Read(t, path)) != raw {
				t.Fatal("download rewrote the source or presented a different policy")
			}
		})
	}
}

func TestCodexIdentityV8InvalidModeRejectedInNewOAuthMetadata(t *testing.T) {
	for _, value := range []string{"session", " FULL "} {
		t.Run(strings.TrimSpace(value), func(t *testing.T) {
			h, router, _ := newCodexIdentityV8Credentials(t)
			router.POST("/v8/management/oauth/start", h.StartOAuthV8)
			rec := codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/oauth/start", `{"provider":"codex","codex_convergence_mode":"`+value+`"}`, "")
			codexIdentityV8Status(t, rec, http.StatusBadRequest)
			if !strings.Contains(rec.Body.String(), "invalid codex identity convergence mode") || len(h.authManager.List()) != 0 {
				t.Fatal("invalid OAuth metadata created a credential")
			}
		})
	}
}

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestManagementBundledPanelHTTP(t *testing.T) {
	t.Setenv("MANAGEMENT_STATIC_PATH", "")
	t.Setenv("WRITABLE_PATH", "")
	t.Setenv("writable_path", "")
	for _, tc := range []struct {
		name, repository  string
		explicit, missing bool
		disabled, home    bool
		want              string
	}{
		{name: "bundled over old static", want: "<html>bundled fingerprint editor</html>"},
		{name: "default repository", repository: config.DefaultPanelGitHubRepository, want: "<html>bundled fingerprint editor</html>"},
		{name: "custom repository", repository: "https://github.com/example/custom", want: "<html>old cached panel</html>"},
		{name: "explicit static", explicit: true, want: "<html>explicit panel</html>"},
		{name: "missing bundle", missing: true, want: "<html>old cached panel</html>"},
		{name: "panel disabled", disabled: true},
		{name: "Home disabled route", home: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.yaml")
			const yaml = "config-version: 8\nserver: {port: 8317, server-id: 11111111-2222-4333-8444-555555555555}\noauth: {providers: {codex: {device-fingerprint-mode: device}}}\n"
			bundle := filepath.Join(dir, "bundle.html")
			static := filepath.Join(dir, "static", "management.html")
			explicit := filepath.Join(dir, "explicit", "management.html")
			for path, contents := range map[string]string{configPath: yaml, bundle: "<html>bundled fingerprint editor</html>", static: "<html>old cached panel</html>", explicit: "<html>explicit panel</html>"} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				bundle = filepath.Join(dir, "missing.html")
			}
			t.Setenv("MANAGEMENT_BUNDLED_PATH", bundle)
			if tc.explicit {
				t.Setenv("MANAGEMENT_STATIC_PATH", explicit)
			}
			cfg, err := config.ParseConfigBytes([]byte(yaml))
			if err != nil {
				t.Fatal(err)
			}
			cfg.RemoteManagement.PanelGitHubRepository = tc.repository
			cfg.RemoteManagement.DisableControlPanel = tc.disabled
			cfg.Home.Enabled = tc.home
			cfg.RemoteManagement.SecretKey = "synthetic-configured-key"
			h := management.NewHandler(cfg, configPath, nil)
			h.SetLocalPassword("synthetic-bundle-test-password")
			s := &Server{cfg: cfg, configFilePath: configPath, engine: gin.New(), mgmt: h}
			s.managementRoutesEnabled.Store(true)
			s.registerManagementRoutes()
			s.engine.GET("/management.html", s.serveManagementControlPanel)
			srv := httptest.NewServer(s.engine)
			defer srv.Close()
			get := func(path string, authenticated bool) (*http.Response, string) {
				t.Helper()
				req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if authenticated {
					req.Header.Set("Authorization", "Bearer synthetic-bundle-test-password")
				}
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return resp, string(raw)
			}
			resp, body := get("/management.html", false)
			if tc.disabled || tc.home {
				if resp.StatusCode != http.StatusNotFound {
					t.Fatalf("disabled panel status = %d", resp.StatusCode)
				}
				return
			}
			if resp.StatusCode != http.StatusOK || body != tc.want {
				t.Fatalf("panel status = %d, body = %q, want %q", resp.StatusCode, body, tc.want)
			}
			resp, _ = get("/v8/management/config.yaml", false)
			if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get(management.CodexFingerprintModesHeader) != "" {
				t.Fatal("panel selection changed capability authentication")
			}
			resp, _ = get("/v8/management/config.yaml", true)
			if resp.StatusCode != http.StatusOK || resp.Header.Get(management.CodexFingerprintModesHeader) != "off,device,session,full" {
				t.Fatal("authenticated fingerprint capabilities missing")
			}
		})
	}
}

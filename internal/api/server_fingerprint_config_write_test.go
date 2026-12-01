package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestManagementFingerprintConfigWriteHTTP(t *testing.T) {
	for _, route := range []struct{ endpoint, layout string }{
		{"v0", "legacy"}, {"v0", "v8"}, {"v8", "v8"},
	} {
		for _, tc := range []struct {
			name, before, after, want string
			status                    int
		}{
			{"off", "device", "off", "off", 200},
			{"device", "off", "device", "device", 200},
			{"session", "off", "session", "session", 200},
			{"full", "off", "full", "full", 200},
			{"case", "off", "' FuLl '", " FuLl ", 200},
			{"blank", "device", "' '", " ", 200},
			{"null", "device", "null", "", 200},
			{"missing", "device", "", "", 200},
			{"historical unchanged", "HISTORIC", "HISTORIC", "HISTORIC", 200},
			{"new unknown", "device", "newly-invalid", "device", 422},
			{"changed unknown", "HISTORIC", "newly-invalid", "HISTORIC", 422},
			{"boolean", "device", "true", "device", 422},
			{"number", "device", "42", "device", 422},
			{"repair broken source", "device", "full", "full", 200},
			{"recreate missing source", "device", "session", "session", 200},
		} {
			if route.endpoint != "v0" && (tc.name == "repair broken source" || tc.name == "recreate missing source") {
				continue // The legacy upload endpoint also serves as a repair path.
			}
			t.Run(route.endpoint+"/"+route.layout+"/"+tc.name, func(t *testing.T) {
				document := func(mode string) string {
					field := ""
					if mode != "" {
						field = "device-fingerprint-mode: " + mode
					}
					if route.layout == "legacy" {
						return "port: 8317\nserver-id: 11111111-2222-4333-8444-555555555555\ncodex: {" + field + "}\n"
					}
					return "config-version: 8\nserver: {port: 8317, server-id: 11111111-2222-4333-8444-555555555555}\noauth: {providers: {codex: {" + field + "}}}\n"
				}
				path := filepath.Join(t.TempDir(), "config.yaml")
				original := document(tc.before)
				if err := os.WriteFile(path, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
				cfg, err := config.ParseConfigBytes([]byte(original))
				if err != nil {
					t.Fatal(err)
				}
				cfg.RemoteManagement.SecretKey = "synthetic-configured-key"
				if tc.name == "repair broken source" {
					if err := os.WriteFile(path, []byte("oauth: {"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.name == "recreate missing source" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				h := management.NewHandler(cfg, path, nil)
				h.SetLocalPassword("synthetic-management-password")
				s := &Server{cfg: cfg, engine: gin.New(), mgmt: h}
				s.managementRoutesEnabled.Store(true)
				s.registerManagementRoutes()
				httpServer := httptest.NewServer(s.engine)
				defer httpServer.Close()
				send := func(authenticated bool) (int, string) {
					t.Helper()
					url := fmt.Sprintf("%s/%s/management/config.yaml", httpServer.URL, route.endpoint)
					req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(document(tc.after)))
					if err != nil {
						t.Fatal(err)
					}
					if authenticated {
						req.Header.Set("Authorization", "Bearer synthetic-management-password")
					}
					resp, err := httpServer.Client().Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer resp.Body.Close()
					raw, err := io.ReadAll(resp.Body)
					if err != nil {
						t.Fatal(err)
					}
					return resp.StatusCode, string(raw)
				}
				if status, body := send(false); status != http.StatusUnauthorized {
					t.Fatalf("unauthenticated write status=%d body=%s", status, body)
				}
				status, response := send(true)
				if status != tc.status {
					t.Fatalf("write status=%d want=%d body=%s", status, tc.status, response)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if status != http.StatusOK && (string(raw) != original || !strings.Contains(response, config.CodexFingerprintModePath)) {
					t.Fatal("invalid write changed disk or omitted the rejected field")
				}
				saved, err := config.ParseConfigBytes(raw)
				if err != nil || saved.Codex.DeviceFingerprintMode != tc.want {
					t.Fatalf("saved mode=%q want=%q err=%v", saved.Codex.DeviceFingerprintMode, tc.want, err)
				}
			})
		}
	}
}

package management

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexDeviceFingerprintManagementEdits(t *testing.T) {
	const field = "/v8/management/config/oauth/providers/codex/device-fingerprint-mode"
	const document = "/v8/management/config.yaml"
	const root = "/v8/management/config"
	const original = "config-version: 8\nserver: {port: 8317}\noauth: {providers: {codex: {device-fingerprint-mode: ' HISTORIC '}}}\n"
	for _, tc := range []struct {
		name, method, path, body string
		status                   int
		want                     string
	}{
		{"untouched patch", "PATCH", root, `{"server":{"port":9200}}`, 200, " HISTORIC "},
		{"untouched source", "PUT", document, strings.Replace(original, "8317", "9200", 1), 200, " HISTORIC "},
		{"new unknown", "PATCH", root, `{"oauth":{"providers":{"codex":{"device-fingerprint-mode":"unrecognized"}}}}`, 422, " HISTORIC "},
		{"new full", "PUT", field, `"full"`, 200, "full"},
		{"new session source", "PUT", document, strings.Replace(original, " HISTORIC ", "session", 1), 200, "session"},
		{"array", "PUT", field, `["device"]`, 422, " HISTORIC "},
		{"boolean", "PUT", field, `true`, 422, " HISTORIC "},
		{"numeric string", "PUT", field, `"42"`, 422, " HISTORIC "},
		{"case", "PATCH", root, `{"oauth":{"providers":{"codex":{"device-fingerprint-mode":" DeViCe "}}}}`, 200, " DeViCe "},
		{"off", "PUT", field, `"off"`, 200, "off"},
		{"blank", "PUT", field, `"  "`, 200, "  "},
		{"null", "PUT", field, "null", 200, ""},
		{"delete", "DELETE", field, "", 200, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.ParseConfigBytes([]byte(original))
			if err != nil {
				t.Fatal(err)
			}
			h := &Handler{cfg: cfg, configFilePath: path}
			router := gin.New()
			for _, url := range []string{document, root, root + "/*path"} {
				router.Handle(tc.method, url, h.ConfigV8)
			}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("If-Match", configV8ETag(config.ComputeSourceHash([]byte(original))))
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status %d, body %s", res.Code, res.Body.String())
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status != http.StatusOK && (string(data) != original || !strings.Contains(res.Body.String(), `"field":"oauth.providers.codex.device-fingerprint-mode"`)) {
				t.Fatalf("invalid edit changed storage or did not identify the field: %s", res.Body.String())
			}
			loaded, err := config.ParseConfigBytes(data)
			if err != nil || loaded.Codex.DeviceFingerprintMode != tc.want {
				t.Fatalf("mode = %q, expected %q, err = %v", loaded.Codex.DeviceFingerprintMode, tc.want, err)
			}
		})
	}
}

func TestCodexDeviceFingerprintManagementAnchors(t *testing.T) {
	const document = "/v8/management/config.yaml"
	for _, source := range []string{
		"plugins: {configs: {example: {mode: &mode HISTORIC}}}\noauth: {providers: {codex: {device-fingerprint-mode: *mode}}}\n",
		"plugins: {configs: {example: &m {device-fingerprint-mode: HISTORIC}}}\noauth: {providers: {codex: *m}}\n",
		"plugins: {configs: {example: &m {device-fingerprint-mode: HISTORIC}}}\noauth: {providers: {codex: {<<: [*m]}}}\n",
	} {
		const prefix = "config-version: 8\nserver: {port: 8317}\n"
		original := prefix + source
		for _, mode := range []string{"HISTORIC", "full", "device", "new-unknown"} {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.ParseConfigBytes([]byte(original))
			if err != nil || cfg.Codex.DeviceFingerprintMode != "HISTORIC" {
				t.Fatalf("baseline anchor resolution: %v", err)
			}
			h := &Handler{cfg: cfg, configFilePath: path}
			router := gin.New()
			router.PUT(document, h.ConfigV8)
			next := strings.Replace(strings.Replace(original, "HISTORIC", mode, 1), "8317", "9200", 1)
			req := httptest.NewRequest("PUT", document, strings.NewReader(next))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			want := 200
			wantMode := mode
			if mode == "new-unknown" {
				want = 422
				wantMode = "HISTORIC"
			}
			if rec.Code != want {
				t.Fatalf("source %q mode %q status %d: %s", source, mode, rec.Code, rec.Body.String())
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := config.ParseConfigBytes(data)
			if err != nil || got.Codex.DeviceFingerprintMode != wantMode {
				t.Fatalf("mode %q, err %v", got.Codex.DeviceFingerprintMode, err)
			}
		}
	}
}

func TestCodexDeviceFingerprintManagementPatchIndependentPlugin(t *testing.T) {
	const source = "config-version: 8\nserver: {port: 8317}\nplugins: {configs: {example: &settings {device-fingerprint-mode: HISTORIC}}}\noauth: {providers: {codex: {<<: *settings}}}\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseConfigBytes([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{cfg: cfg, configFilePath: path}
	router := gin.New()
	router.PATCH("/v8/management/config/*path", h.ConfigV8)
	req := httptest.NewRequest(http.MethodPatch, "/v8/management/config/plugins/configs/example/device-fingerprint-mode", strings.NewReader(`"plugin-specific"`))
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("PATCH returned %d: %s", res.Code, res.Body.String())
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.DecodeFirstConfigDocument(stored)
	if err != nil {
		t.Fatal(err)
	}
	pluginMode := configV8Node(doc.Content[0], []string{"plugins", "configs", "example", "device-fingerprint-mode"})
	if pluginMode == nil || pluginMode.Value != "plugin-specific" {
		t.Fatal("management PATCH lost the plugin-specific edit")
	}
	saved, err := config.ParseConfigBytes(stored)
	if err != nil || saved.Codex.DeviceFingerprintMode != "HISTORIC" {
		t.Fatalf("plugin edit displaced the historical Codex mode: %v", err)
	}
}

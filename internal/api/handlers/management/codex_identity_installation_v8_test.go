package management

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexIdentityInstallationV8ConfigCRUDAndReload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if errWrite := os.WriteFile(path, []byte("config-version: 8\nserver: {port: 8317}\n"), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	cfg, errLoad := config.LoadConfig(path)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	h := &Handler{cfg: cfg, configFilePath: path}
	reloaded := make(chan *config.Config, 32)
	h.SetConfigReloadHook(func(_ context.Context, next *config.Config) { reloaded <- next })
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		router.Handle(method, "/v8/management/config", h.ConfigV8)
		router.Handle(method, "/v8/management/config.yaml", h.ConfigV8)
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
	const group = "/v8/management/config/oauth/providers/codex/identity-convergence"
	const leaf = group + "/installation-id"
	fileETag := func() string { return `"` + config.ComputeSourceHash(codexIdentityV8Read(t, path)) + `"` }
	assertPublished := func(wantMode config.CodexConvergenceMode, wantInstallation string) {
		t.Helper()
		loaded, errLoad := config.LoadConfig(path)
		if errLoad != nil {
			t.Fatal(errLoad)
		}
		assertConfig := func(name string, value *config.Config) {
			t.Helper()
			if value == nil || value.Codex.IdentityConvergence.Mode != wantMode || string(value.Codex.IdentityConvergence.InstallationID) != wantInstallation || value.SourceHash != loaded.SourceHash {
				t.Fatalf("%s lost the committed identity snapshot: cfg=%v want mode=%q installation=%q hash=%q", name, value, wantMode, wantInstallation, loaded.SourceHash)
			}
			if api := value.ForAPIKey(); api.Codex.IdentityConvergence.Mode != "" || api.Codex.IdentityConvergence.InstallationID != "" {
				t.Fatalf("%s leaked OAuth identity into API-key view", name)
			}
		}
		assertConfig("disk", loaded)
		assertConfig("handler", h.configSnapshot())
		select {
		case next := <-reloaded:
			assertConfig("reload hook", next)
			next.Codex.IdentityConvergence.InstallationID = "mutated-hook-copy"
			delete(next.OAuthOnlyFields, "codex.identity-convergence.installation-id")
			assertConfig("handler after hook mutation", h.configSnapshot())
		case <-time.After(5 * time.Second):
			t.Fatal("installation-id write did not publish a reload snapshot")
		}
	}
	mutate := func(method, endpoint, body string, mode config.CodexConvergenceMode, installation string) {
		t.Helper()
		rec := codexIdentityV8Request(t, router, method, endpoint, body, fileETag())
		codexIdentityV8Status(t, rec, http.StatusOK)
		if rec.Header().Get("ETag") != fileETag() {
			t.Fatal("successful identity mutation did not return its committed ETag")
		}
		assertPublished(mode, installation)
	}
	initialETag := fileETag()
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, leaf, "", ""), http.StatusNotFound)
	mutate(http.MethodPut, leaf, `"  Pinned-device:A  "`, "", "Pinned-device:A")
	get := codexIdentityV8Request(t, router, http.MethodGet, leaf, "", "")
	codexIdentityV8Status(t, get, http.StatusOK)
	// GET is the persisted document view; normalization belongs to runtime decoding.
	if value := ojson.ParseBytes(get.Body.Bytes()); value.Type != ojson.String || strings.TrimSpace(value.String()) != "Pinned-device:A" || get.Header().Get("ETag") != fileETag() {
		t.Fatalf("installation-id GET lost the stored value or version: %s", get.Body.String())
	}
	before := codexIdentityV8Read(t, path)
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := codexIdentityV8Request(t, router, method, leaf, `"stale-device"`, initialETag)
		codexIdentityV8Status(t, rec, http.StatusPreconditionFailed)
		if !bytes.Equal(before, codexIdentityV8Read(t, path)) || h.configSnapshot().Codex.IdentityConvergence.InstallationID != "Pinned-device:A" || rec.Header().Get("ETag") != fileETag() {
			t.Fatalf("stale %s replaced installation-id or reported the wrong ETag", method)
		}
	}
	for _, raw := range []string{`true`, `123`, `1.25`, `{}`, `[]`} {
		t.Run("invalid_"+raw, func(t *testing.T) {
			rec := codexIdentityV8Request(t, router, http.MethodPut, leaf, raw, fileETag())
			codexIdentityV8Status(t, rec, http.StatusUnprocessableEntity)
			if !bytes.Equal(before, codexIdentityV8Read(t, path)) || h.configSnapshot().Codex.IdentityConvergence.InstallationID != "Pinned-device:A" || h.configSnapshot().Codex.IdentityConvergence.Mode != "" {
				t.Fatal("invalid installation-id replaced a persisted or active snapshot")
			}
		})
	}
	select {
	case <-reloaded:
		t.Fatal("rejected update published a reload snapshot")
	default:
	}
	mutate(http.MethodPatch, group, `{"mode":"device"}`, config.CodexConvergenceDevice, "Pinned-device:A")
	mutate(http.MethodPatch, group, `{"installation-id":"pinned-device-B"}`, config.CodexConvergenceDevice, "pinned-device-B")
	mutate(http.MethodPatch, "/v8/management/config", `{"server":{"port":8318}}`, config.CodexConvergenceDevice, "pinned-device-B")
	mutate(http.MethodPut, group, `{"installation-id":"pinned-device-C"}`, "", "pinned-device-C")
	mutate(http.MethodPut, group+"/mode", `"device"`, config.CodexConvergenceDevice, "pinned-device-C")
	mutate(http.MethodDelete, leaf, "", config.CodexConvergenceDevice, "")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, leaf, "", ""), http.StatusNotFound)
	for _, raw := range []string{`"temporary-device"`, `null`, `""`, `"   "`} {
		want := ""
		if raw == `"temporary-device"` {
			want = "temporary-device"
		}
		mutate(http.MethodPut, leaf, raw, config.CodexConvergenceDevice, want)
	}
	mutate(http.MethodPatch, group, `{"installation-id":"pinned-device-D"}`, config.CodexConvergenceDevice, "pinned-device-D")
	mutate(http.MethodPatch, group, `{"installation-id":null}`, config.CodexConvergenceDevice, "")
	mutate(http.MethodPut, group, `{"mode":"off","installation-id":"pinned-off-device"}`, config.CodexConvergenceOff, "pinned-off-device")
	mutate(http.MethodDelete, group+"/mode", "", "", "pinned-off-device")
	yaml := "config-version: 8\nserver: {port: 8319}\noauth:\n  providers:\n    codex:\n      identity-convergence: {mode: off, installation-id: '  pinned-yaml-device  '}\n"
	mutate(http.MethodPut, "/v8/management/config.yaml", yaml, config.CodexConvergenceOff, "pinned-yaml-device")
	mutate(http.MethodDelete, group, "", "", "")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, group, "", ""), http.StatusNotFound)
}

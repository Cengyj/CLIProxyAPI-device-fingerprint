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

func TestCodexImageBridgeV8RetiredConfigLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	initial := "config-version: 8\nserver: {port: 8317}\noauth:\n  providers:\n    codex:\n      image-generation-bridge: {enabled: true, model: gpt-image-2.5}\n      identity-convergence: {mode: off}\n      header-defaults: {user-agent: preserved-agent}\n"
	if errWrite := os.WriteFile(path, []byte(initial), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	cfg, errLoad := config.LoadConfig(path)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	// LoadConfig may persist the existing server identity before any API call.
	loadedBytes := codexIdentityV8Read(t, path)
	h := &Handler{cfg: cfg, configFilePath: path}
	reloaded := make(chan *config.Config, 16)
	h.SetConfigReloadHook(func(_ context.Context, next *config.Config) { reloaded <- next })
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		router.Handle(method, "/v8/management/config", h.ConfigV8)
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
	const retired = "/v8/management/config/oauth/providers/codex/image-generation-bridge"
	const group = "/v8/management/config/oauth/providers/codex/identity-convergence"
	fileETag := func() string { return `"` + config.ComputeSourceHash(codexIdentityV8Read(t, path)) + `"` }
	assertSnapshot := func(label string, value *config.Config, mode config.CodexConvergenceMode, sourceHash string) {
		t.Helper()
		if value == nil || value.Codex.IdentityConvergence.Mode != mode || value.SourceHash != sourceHash {
			t.Fatalf("%s did not retain the committed mode", label)
		}
		if value.CodexHeaderDefaults.UserAgent != "preserved-agent" || value.ForAPIKey().Codex.IdentityConvergence.Mode != "" {
			t.Fatalf("%s changed header policy or leaked OAuth mode into API-key scope", label)
		}
		for key := range value.OAuthOnlyFields {
			if strings.Contains(key, "image-generation-bridge") {
				t.Fatalf("%s retained the retired bridge scope", label)
			}
		}
	}
	mutate := func(method, endpoint, raw string, mode config.CodexConvergenceMode) {
		t.Helper()
		rec := codexIdentityV8Request(t, router, method, endpoint, raw, fileETag())
		codexIdentityV8Status(t, rec, http.StatusOK)
		loaded, errReload := config.LoadConfig(path)
		if errReload != nil {
			t.Fatal(errReload)
		}
		if rec.Header().Get("ETag") != fileETag() {
			t.Fatal("successful mode mutation returned an incorrect ETag")
		}
		assertSnapshot("disk", loaded, mode, loaded.SourceHash)
		assertSnapshot("handler", h.configSnapshot(), mode, loaded.SourceHash)
		select {
		case next := <-reloaded:
			assertSnapshot("reload hook", next, mode, loaded.SourceHash)
			next.Codex.IdentityConvergence.Mode = "mutated-hook"
			assertSnapshot("handler after hook mutation", h.configSnapshot(), mode, loaded.SourceHash)
		case <-time.After(5 * time.Second):
			t.Fatal("committed mode update did not publish a reload snapshot")
		}
	}
	initialETag := fileETag()
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, retired, "", ""), http.StatusNotFound)
	rootGet := codexIdentityV8Request(t, router, http.MethodGet, "/v8/management/config", "", "")
	codexIdentityV8Status(t, rootGet, http.StatusOK)
	if ojson.GetBytesNoCopy(rootGet.Body.Bytes(), "oauth.providers.codex.image-generation-bridge").Exists() || !bytes.Equal(loadedBytes, codexIdentityV8Read(t, path)) {
		t.Fatal("GET exposed retired configuration or rewrote the loaded file")
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		for _, raw := range []string{`{"enabled":true}`, `{"enabled":false}`, `{"model":"gpt-image-2.5"}`, `{"enabled":"dirty"}`} {
			rec := codexIdentityV8Request(t, router, method, retired, raw, fileETag())
			codexIdentityV8Status(t, rec, http.StatusBadRequest)
			if !bytes.Equal(loadedBytes, codexIdentityV8Read(t, path)) {
				t.Fatal("retired group write changed the persisted file")
			}
		}
	}
	mutate(http.MethodPut, group+"/mode", `"device"`, config.CodexConvergenceDevice)
	saved := codexIdentityV8Read(t, path)
	if !strings.Contains(string(saved), "# oauth.providers.codex.image-generation-bridge:") || !strings.Contains(string(saved), "gpt-image-2.5") {
		t.Fatal("successful mutation lost the retired configuration archive")
	}
	if err := config.ValidateV8Config(saved); err != nil {
		t.Fatalf("retired group remained active after migration: %v", err)
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, etag := range []string{initialETag, `W/` + fileETag(), `not-an-etag`} {
			rec := codexIdentityV8Request(t, router, method, group, `{"mode":"off"}`, etag)
			codexIdentityV8Status(t, rec, http.StatusPreconditionFailed)
			if !bytes.Equal(saved, codexIdentityV8Read(t, path)) || rec.Header().Get("ETag") != fileETag() {
				t.Fatal("rejected ETag changed config or returned a stale version")
			}
		}
	}
	for _, raw := range []string{`{"mode":true}`, `{"mode":1}`, `{"mode":[]}`, `{"mode":{}}`, `{"mode":"unknown"}`} {
		codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, group, raw, fileETag()), http.StatusUnprocessableEntity)
		if !bytes.Equal(saved, codexIdentityV8Read(t, path)) {
			t.Fatal("invalid mode changed config")
		}
	}
	h.mu.Lock()
	generation := h.reloadGeneration
	h.mu.Unlock()
	if generation != 1 {
		t.Fatalf("rejected updates scheduled reloads: %d", generation)
	}
	select {
	case <-reloaded:
		t.Fatal("rejected update published a reload snapshot")
	default:
	}
	mutate(http.MethodPatch, group, `{"mode":"off"}`, config.CodexConvergenceOff)
	mutate(http.MethodDelete, group+"/mode", "", "")
	mutate(http.MethodPut, group+"/mode", `null`, "")
	mutate(http.MethodPut, group+"/mode", `"device"`, config.CodexConvergenceDevice)
	mutate(http.MethodDelete, group, "", "")
	if strings.Count(string(codexIdentityV8Read(t, path)), "# oauth.providers.codex.image-generation-bridge:") != 1 {
		t.Fatal("later mode operations lost or duplicated the retired group archive")
	}
}

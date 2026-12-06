package management

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConvergenceHeaderDefaultsV8CRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	file := filepath.Join(t.TempDir(), "config.yaml")
	raw := []byte("config-version: 8\nserver: {port: 8317}\noauth: {providers: {codex: {header-defaults: {user-agent: existing-agent, beta-features: existing-beta}}}}\n")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{cfg: cfg, configFilePath: file}
	reloaded := make(chan *config.Config, 16)
	h.SetConfigReloadHook(func(_ context.Context, next *config.Config) { reloaded <- next })
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
	const group = "/v8/management/config/oauth/providers/codex/header-defaults"
	etag := func() string { return `"` + config.ComputeSourceHash(codexIdentityV8Read(t, file)) + `"` }
	assertPublished := func(version, originator string) {
		t.Helper()
		want := config.CodexHeaderDefaults{UserAgent: "existing-agent", BetaFeatures: "existing-beta", Version: version, Originator: originator}
		loaded, errLoad := config.LoadConfig(file)
		if errLoad != nil || loaded.CodexHeaderDefaults != want || loaded.Codex.IdentityConvergence.Mode != "" {
			t.Fatalf("persisted defaults changed: config=%v error=%v", loaded, errLoad)
		}
		if h.configSnapshot().CodexHeaderDefaults != want || h.configSnapshot().ForAPIKey().CodexHeaderDefaults != (config.CodexHeaderDefaults{}) {
			t.Fatal("active snapshot or OAuth scope mismatch")
		}
		select {
		case next := <-reloaded:
			if next.CodexHeaderDefaults != want || next.SourceHash != loaded.SourceHash {
				t.Fatal("reload hook did not receive the persisted defaults")
			}
			next.CodexHeaderDefaults.Version = "mutated-hook-copy"
			if h.configSnapshot().CodexHeaderDefaults != want {
				t.Fatal("reload hook shared mutable config with the handler")
			}
		case <-t.Context().Done():
			t.Fatal("test canceled before the asynchronous reload hook published")
		}
	}
	initial := etag()
	for _, field := range []string{"version", "originator"} {
		codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, group+"/"+field, "", ""), http.StatusNotFound)
	}
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPut, group+"/version", `"  0.114.0  "`, etag()), http.StatusOK)
	assertPublished("0.114.0", "")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, group, `{"originator":"  configured-origin  "}`, etag()), http.StatusOK)
	assertPublished("0.114.0", "configured-origin")
	// Management reads preserve source spelling while published snapshots are normalized.
	for field, want := range map[string]string{"version": "  0.114.0  ", "originator": "  configured-origin  "} {
		rec := codexIdentityV8Request(t, router, http.MethodGet, group+"/"+field, "", "")
		codexIdentityV8Status(t, rec, http.StatusOK)
		if value := ojson.ParseBytes(rec.Body.Bytes()).String(); value != want {
			t.Fatalf("GET %s = %q, want %q", field, value, want)
		}
	}
	before := codexIdentityV8Read(t, file)
	for _, field := range []string{"version", "originator"} {
		for _, value := range []string{"[]", "{}"} {
			t.Run(field+"_"+value, func(t *testing.T) {
				rec := codexIdentityV8Request(t, router, http.MethodPut, group+"/"+field, value, etag())
				codexIdentityV8Status(t, rec, http.StatusUnprocessableEntity)
				if !bytes.Equal(before, codexIdentityV8Read(t, file)) {
					t.Fatal("invalid value changed the file")
				}
			})
		}
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		codexIdentityV8Status(t, codexIdentityV8Request(t, router, method, group+"/version", `"0.200.0"`, initial), http.StatusPreconditionFailed)
		if !bytes.Equal(before, codexIdentityV8Read(t, file)) {
			t.Fatal("stale ETag mutation changed the file")
		}
	}
	select {
	case <-reloaded:
		t.Fatal("rejected mutation published a config snapshot")
	default:
	}
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodDelete, group+"/version", "", etag()), http.StatusOK)
	assertPublished("", "configured-origin")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodGet, group+"/version", "", ""), http.StatusNotFound)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPut, group+"/originator", "null", etag()), http.StatusOK)
	assertPublished("", "")
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, group, `{"version":" ","originator":" "}`, etag()), http.StatusOK)
	assertPublished("", "")
}

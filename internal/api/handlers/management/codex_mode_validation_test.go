package management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	fileauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexConvergenceV8Patch(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "")
	cfg := &config.Config{AuthDir: t.TempDir()}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	store := fileauth.NewFileTokenStore()
	store.SetBaseDir(cfg.AuthDir)
	manager := coreauth.NewManager(store, nil, nil)
	const name = "fixture.json"
	_, err := manager.Register(t.Context(), &coreauth.Auth{
		ID: name, FileName: name, Provider: "codex",
		Attributes: map[string]string{"path": filepath.Join(cfg.AuthDir, name)},
		Metadata: map[string]any{
			"type": "codex", "access_token": "synthetic", "note": "keep",
			"codex_convergence_mode": "device", "siwc": map[string]any{"access_token": "fixture"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandlerWithoutConfigFilePath(cfg, manager)
	published := 0
	h.SetPostAuthPersistHook(func(context.Context, *coreauth.Auth) error {
		published++
		return nil
	})
	request := func(fields, tag string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set(ConfigV8ContextKey, true)
		if fields == "" {
			c.Request = httptest.NewRequest(http.MethodGet, "/?name="+name, nil)
			h.DownloadAuthFile(c)
		} else {
			c.Request = httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(`{"name":"fixture.json",`+fields+`}`))
			if tag != "" {
				c.Request.Header.Set("If-Match", tag)
			}
			h.PatchAuthFileFields(c)
		}
		return rec
	}
	original := request("", "")
	tag := original.Header().Get("ETag")
	before, ok := manager.GetByID(name)
	if !ok || original.Code != 200 || tag == "" || !coreauth.CodexConvergenceEnabled(cfg, before, false) {
		t.Fatal("expected an editable ordinary OAuth grant")
	}
	if rec := request(`"codex_convergence_mode":false`, `"stale"`); rec.Code != 412 {
		t.Fatalf("stale edit returned %d", rec.Code)
	}
	for _, field := range []string{
		`"codex_convergence_mode":true`, `"codex_convergence_mode":false`,
		`"codex_convergence_mode":123`, `"codex_convergence_mode":[]`,
		`"codex_convergence_mode":{"private":"do-not-echo"}`,
		`"codex_convergence_mode":"do-not-echo"`, `"codex_convergence_mode":"inherit"`,
		`"codex_convergence_mode.child":"off"`, `" codex_convergence_mode . child ":null`,
		`"codex_convergence_\u006dode":true`,
		`"codex_convergence_mode":false,"codex_convergence_mode":"off"`,
		`"codex_convergence_mode":"device","codex_convergence_\u006dode":null`,
	} {
		for _, version := range []string{tag, ""} {
			rec := request(field+`,"note":"changed","request_retry":7,"disabled":true`, version)
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), "codex_convergence_mode") || strings.Contains(rec.Body.String(), "do-not-echo") {
				t.Fatalf("invalid mode %s returned %d or an unsafe error", field, rec.Code)
			}
		}
	}
	for _, fields := range []string{
		`"n\u0061me":"fixture.json","codex_convergence_mode":"off"`,
		`"codex_convergence_mode":"off"} {"codex_convergence_mode":"device"`,
	} {
		if rec := request(fields, ""); rec.Code != 400 {
			t.Errorf("ambiguous patch %s returned %d", fields, rec.Code)
		}
	}
	after, _ := manager.GetByID(name)
	saved := request("", "")
	if !reflect.DeepEqual(before, after) || saved.Body.String() != original.Body.String() || saved.Header().Get("ETag") != tag || published != 0 {
		t.Fatal("rejected patch changed the credential or published a change")
	}
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{`" OFF "`, false}, {`null`, true}, {`"off"`, false}, {`""`, true},
		{`"off"`, false}, {`"  "`, true}, {`"off"`, false}, {`" DeViCe "`, true},
	} {
		rec := request(`"codex_convergence_mode":`+tc.value, tag)
		current, found := manager.GetByID(name)
		files, errList := store.List(t.Context())
		if rec.Code != 200 || !found || errList != nil || len(files) != 1 {
			t.Fatalf("failed to persist %s, status %d", tc.value, rec.Code)
		}
		for _, auth := range []*coreauth.Auth{current, files[0]} {
			if coreauth.CodexConvergenceEnabled(cfg, auth, false) != tc.want || coreauth.CodexConvergenceEnabled(cfg, auth, true) {
				t.Fatalf("incorrect partition policy for %s", tc.value)
			}
		}
		tag = request("", "").Header().Get("ETag")
	}
}

func TestCodexConvergenceV8GrantTransition(t *testing.T) {
	data := []byte(`{"type":"codex","access_token":"fixture","codex_convergence_mode":"device"}`)
	current := &coreauth.Auth{
		Provider: "codex",
		Metadata: map[string]any{"type": "codex", "access_token": "fixture", "api_key": "fixture"},
	}
	if codexModeVersion(data, current) != "" {
		t.Fatal("a file replacement must not authorize a write against a conflicting in-memory grant")
	}
	delete(current.Metadata, "api_key")
	if codexModeVersion(data, current) != "" {
		t.Fatal("a pending mode update must not be overwritten")
	}
	current.Metadata["codex_convergence_mode"] = "device"
	if codexModeVersion(data, current) == "" {
		t.Fatal("matching ordinary grant lost its version")
	}
	for _, malformed := range []string{
		`{"type":"codex","auth_kind":true,"access_token":"fixture"}`,
		`{"type":"codex","access_token":"fixture"} {}`,
	} {
		if codexModeVersion([]byte(malformed), nil) != "" {
			t.Fatal("ambiguous file received an editor version")
		}
	}
}

func TestCodexConvergenceV8FileEquivalence(t *testing.T) {
	current := &coreauth.Auth{
		Provider: "codex",
		Metadata: map[string]any{
			"type": "codex", "access_token": "fixture", "disable_cooling": true,
			"extra": []any{float64(1), float64(1000)},
		},
	}
	for _, numbers := range []string{"1,1000", "1.0,1e3", "1.00,1000.0"} {
		data := []byte(`{"access_token":"fixture", "type":"codex","disable-cooling":true,"extra":[` + numbers + `]}`)
		if codexModeVersion(data, current) == "" {
			t.Errorf("equal metadata rejected for %s", numbers)
		}
	}
	current.Metadata["extra"] = float64(9007199254740992)
	data := []byte(`{"type":"codex","access_token":"fixture","disable_cooling":true,"extra":9007199254740993}`)
	if codexModeVersion(data, current) != "" {
		t.Fatal("mode edit would silently round an unrelated integer")
	}
	if _, found := current.Metadata["disabled"]; found {
		t.Fatal("version check mutated the active credential")
	}
}

func TestCodexConvergenceV8PendingReload(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "")
	cfg := &config.Config{AuthDir: t.TempDir()}
	store := fileauth.NewFileTokenStore()
	store.SetBaseDir(cfg.AuthDir)
	manager := coreauth.NewManager(store, nil, nil)
	const name = "pending.json"
	path := filepath.Join(cfg.AuthDir, name)
	_, err := manager.Register(t.Context(), &coreauth.Auth{
		ID: name, FileName: name, Provider: "codex",
		Attributes: map[string]string{"path": path},
		Metadata:   map[string]any{"type": "codex", "access_token": "fixture", "note": "old"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandlerWithoutConfigFilePath(cfg, manager)
	// The editor downloads the new file while the watcher still holds the previous revision.
	for _, extra := range []string{`"note":"new"`, `"note":"old","extension":{"keep":42}`, `"disabled":true`} {
		data := []byte(`{"type":"codex","access_token":"fixture",` + extra + `}`)
		if errWrite := os.WriteFile(path, data, 0o600); errWrite != nil {
			t.Fatal(errWrite)
		}
		get := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(get)
		c.Set(ConfigV8ContextKey, true)
		c.Request = httptest.NewRequest(http.MethodGet, "/?name="+name, nil)
		h.DownloadAuthFile(c)
		tag := get.Header().Get("ETag")
		if get.Code != 200 || tag == "" {
			t.Fatal("expected current file version")
		}
		rec := httptest.NewRecorder()
		c, _ = gin.CreateTestContext(rec)
		c.Set(ConfigV8ContextKey, true)
		c.Request = httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(`{"name":"pending.json","codex_convergence_mode":"device"}`))
		c.Request.Header.Set("If-Match", tag)
		h.PatchAuthFileFields(c)
		saved, errRead := os.ReadFile(path)
		if rec.Code != 412 || errRead != nil || string(saved) != string(data) {
			t.Errorf("pending reload %s: status=%d preserved=%t", extra, rec.Code, string(saved) == string(data))
		}
	}
}

func TestCodexConvergenceV8Scope(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "")
	cfg := &config.Config{AuthDir: t.TempDir()}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	manager := coreauth.NewManager(nil, nil, nil)
	h := NewHandlerWithoutConfigFilePath(cfg, manager)
	h.tokenStore = fileauth.NewFileTokenStore()
	router := newV8AndV0AuthRouter(h)
	patch := func(name, fields string, v8 bool) int {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set(ConfigV8ContextKey, v8)
		c.Request = httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(`{"name":"`+name+`",`+fields+`}`))
		h.PatchAuthFileFields(c)
		return rec.Code
	}
	for name, grant := range map[string]string{
		"siwc.json":    `"type":"codex","siwc":{"access_token":"synthetic"}`,
		"api.json":     `"type":"codex","api_key":"synthetic","access_token":"synthetic"`,
		"other.json":   `"type":"other","access_token":"synthetic"`,
		"unknown.json": `"type":"codex"`,
	} {
		body := `{` + grant + `,"codex_convergence_mode":true}`
		rec := performUploadRequest(t, router, "/v8/management/credentials", false, map[string]string{name: body}, []string{name})
		if rec.Code != 200 || patch(name, `"codex_convergence_mode":false`, true) != 200 {
			t.Fatalf("changed unrelated metadata handling for %s", name)
		}
	}
	if code := patch("siwc.json", `"access_token":"synthetic","codex_convergence_mode":false`, true); code != 400 {
		t.Fatalf("invalid mode when adding an ordinary grant returned %d", code)
	}
	if code := patch("siwc.json", `"access_token":"synthetic","codex_convergence_mode":"device"`, true); code != 200 {
		t.Fatalf("valid mode when adding an ordinary grant returned %d", code)
	}
	// Out-of-band metadata can still be invalid. Preserve it on unrelated edits.
	if patch("siwc.json", `"codex_convergence_mode":false`, false) != 200 || patch("siwc.json", `"note":"unrelated"`, true) != 200 {
		t.Fatal("unexpected validation outside a v8 mode write")
	}
	current, _ := manager.GetByID("siwc.json")
	if current.Metadata[config.CodexConvergenceMetadataKey] != false || coreauth.CodexConvergenceEnabled(cfg, current, false) {
		t.Fatal("unrelated edit changed an invalid override")
	}
	if patch("siwc.json", `"codex_convergence_mode":null`, true) != 200 {
		t.Fatal("failed to clear invalid value")
	}
	current, _ = manager.GetByID("siwc.json")
	if !coreauth.CodexConvergenceEnabled(cfg, current, false) || coreauth.CodexConvergenceEnabled(cfg, current, true) {
		t.Fatal("clearing the override did not restore ordinary OAuth inheritance")
	}
}

func TestCodexConvergenceV8Upload(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "")
	cfg := &config.Config{AuthDir: t.TempDir()}
	manager := coreauth.NewManager(nil, nil, nil)
	h := NewHandlerWithoutConfigFilePath(cfg, manager)
	h.tokenStore = fileauth.NewFileTokenStore()
	router := newV8AndV0AuthRouter(h)
	const path = "/v8/management/credentials"
	const good = `{"type":"codex","refresh_token":"synthetic","codex_convergence_mode":"device"}`
	const bad = `{"type":"codex","access_token":"synthetic","codex_convergence_mode":{"private":"do-not-echo"}}`
	const name = "first.json"
	upload := func(multipart bool, files map[string]string, names ...string) *httptest.ResponseRecorder {
		return performUploadRequest(t, router, path, multipart, files, names)
	}
	if upload(false, map[string]string{name: good}, name).Code != 200 {
		t.Fatal("valid initial upload failed")
	}
	for _, multipart := range []bool{false, true} {
		rec := upload(multipart, map[string]string{name: bad}, name)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "codex_convergence_mode") || strings.Contains(rec.Body.String(), "do-not-echo") {
			t.Fatalf("invalid upload returned %d or an unsafe error", rec.Code)
		}
	}
	for _, fields := range []string{
		`"codex_convergence_mode":true`, `"codex_convergence_mode":42`,
		`"codex_convergence_mode":[]`, `"codex_convergence_mode":"inherit"`,
		`"codex_convergence_mode":"device","codex_convergence_mode":"off"`,
		`"codex_convergence_mode":"off","codex_convergence_\u006dode":false`,
	} {
		body := `{"type":"codex","access_token":"synthetic",` + fields + `}`
		if rec := upload(false, map[string]string{name: body}, name); rec.Code != 400 {
			t.Fatalf("invalid mode %s in upload returned %d", fields, rec.Code)
		}
	}
	files := map[string]string{name: bad, "second.json": good, "invalid.json": bad}
	rec := upload(true, files, name, "second.json", "invalid.json")
	if rec.Code != 207 || len(manager.List()) != 2 || strings.Contains(rec.Body.String(), "do-not-echo") {
		t.Fatalf("expected per-file validation, status %d", rec.Code)
	}
	for _, id := range []string{name, "second.json"} {
		data, err := os.ReadFile(filepath.Join(cfg.AuthDir, id))
		auth, ok := manager.GetByID(id)
		if err != nil || string(data) != good || !ok || !coreauth.CodexConvergenceEnabled(cfg, auth, false) {
			t.Fatalf("file and runtime disagree for %s", id)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.AuthDir, "invalid.json")); !os.IsNotExist(err) {
		t.Fatal("invalid file created")
	}
	for _, value := range []string{`null`, `""`, `" "`, `" OFF "`, `" DeViCe "`} {
		body := `{"type":"codex","access_token":"synthetic","extra":{"codex_convergence_mode":42},"codex_convergence_\u006dode":` + value + `}`
		rec := upload(false, map[string]string{name: body}, name)
		data, err := os.ReadFile(filepath.Join(cfg.AuthDir, name))
		if rec.Code != 200 || err != nil || string(data) != body {
			t.Fatalf("valid upload %s returned %d or rewrote the file", value, rec.Code)
		}
	}
}

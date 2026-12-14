package management

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	fileauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type fingerprintPanelFixture struct {
	handler *Handler
	manager *coreauth.Manager
	path    string
}

func newFingerprintPanelFixture(t *testing.T, raw string) fingerprintPanelFixture {
	t.Helper()
	t.Setenv("MANAGEMENT_PASSWORD", "")
	dir := t.TempDir()
	store := fileauth.NewFileTokenStore()
	store.SetBaseDir(dir)
	manager := coreauth.NewManager(store, nil, nil)
	const name = "fixture.json"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	provider, _ := fields["type"].(string)
	_, err := manager.Register(coreauth.WithSkipPersist(context.Background()), &coreauth.Auth{
		ID: name, FileName: name, Provider: provider, Attributes: map[string]string{coreauth.AttributePath: path},
		Metadata: fields,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AuthDir: dir}
	cfg.Codex.Fingerprint.Mode = config.CodexFingerprintSession
	return fingerprintPanelFixture{NewHandlerWithoutConfigFilePath(cfg, manager), manager, path}
}

func (f fingerprintPanelFixture) request(method, body, tag string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Set(ConfigV8ContextKey, true)
	c.Request = httptest.NewRequest(method, "/?name=fixture.json", strings.NewReader(body))
	if tag != "" {
		c.Request.Header.Set("If-Match", tag)
	}
	if method == http.MethodGet {
		f.handler.DownloadAuthFile(c)
	} else {
		f.handler.PatchAuthFileFields(c)
	}
	return rec
}

func (f fingerprintPanelFixture) tag(t *testing.T) string {
	t.Helper()
	rec := f.request("GET", "", "")
	tag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || !strings.HasPrefix(tag, `"codex-fp-`) || len(tag) != 75 || !strings.HasSuffix(tag, `"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected a non-cacheable credential with a strong version, status=%d, tag length=%d", rec.Code, len(tag))
	}
	return tag
}

func TestCodexFingerprintPanelSwitch(t *testing.T) {
	const original = `{"type":"codex","access_token":"fixture","codex_fingerprint":{"seed":"00112233-4455-6677-8899-aabbccddeeff","identity_profile":"legacy-v1","algorithm_version":1,"installation_id":"keep","future":{"key":"value"}},"note":"preserve"}`
	f := newFingerprintPanelFixture(t, original)
	tag := f.tag(t)
	for _, tc := range []struct{ raw, want string }{
		{`"device"`, "device"}, {`" session "`, "session"}, {`"full"`, "full"}, {`"off"`, "off"}, {`null`, "session"},
	} {
		body := `{"name":"fixture.json","codex_fingerprint.mode":` + tc.raw + `}`
		if rec := f.request("PATCH", body, tag); rec.Code != 200 {
			t.Fatalf("switch to %s: %d", tc.want, rec.Code)
		}
		next := f.tag(t)
		if next == tag || f.request("PATCH", body, tag).Code != 412 {
			t.Fatal("the prior revision was not invalidated")
		}
		tag = next
		live, ok := f.manager.GetByID("fixture.json")
		if !ok {
			t.Fatal("missing runtime credential")
		}
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		var saved map[string]any
		if err = json.Unmarshal(data, &saved); err != nil {
			t.Fatal(err)
		}
		for _, auth := range []*coreauth.Auth{live, {Provider: "codex", Metadata: saved}} {
			settings, err := coreauth.ResolveCodexFingerprint(f.handler.configSnapshot(), auth)
			if err != nil || string(settings.Mode) != tc.want || (tc.want != "off" && settings.IdentityProfile != "legacy-v1") {
				t.Fatalf("wanted mode %s but runtime/disk resolution failed: %v", tc.want, err)
			}
			cfg := auth.Metadata["codex_fingerprint"].(map[string]any)
			if auth.Metadata["note"] != "preserve" || cfg["installation_id"] != "keep" || cfg["seed"] != "00112233-4455-6677-8899-aabbccddeeff" || cfg["future"].(map[string]any)["key"] != "value" || cfg["identity_profile"] != "legacy-v1" || cfg["algorithm_version"] != float64(1) {
				t.Fatal("switch replaced a sibling field")
			}
			if tc.raw == "null" && cfg["mode"] != nil {
				t.Fatal("inheritance did not clear override")
			}
		}
	}
}

func TestCodexFingerprintPanelConcurrentEdits(t *testing.T) {
	f := newFingerprintPanelFixture(t, `{"type":"codex","siwc":{"access_token":"fixture"},"use_siwc":true}`)
	tag := f.tag(t)
	start, done := make(chan struct{}), make(chan int, 2)
	for _, mode := range []string{"device", "full"} {
		go func() {
			<-start
			done <- f.request("PATCH", `{"name":"fixture.json","codex_fingerprint.mode":"`+mode+`","note":"`+mode+`"}`, tag).Code
		}()
	}
	close(start)
	a, b := <-done, <-done
	if !(a == 200 && b == 412 || a == 412 && b == 200) {
		t.Fatalf("concurrent writes = %d, %d", a, b)
	}
	current, _ := f.manager.GetByID("fixture.json")
	fp := current.Metadata["codex_fingerprint"].(map[string]any)
	if fp["mode"] != current.Metadata["note"] || len(fp) != 1 || current.Metadata["siwc"].(map[string]any)["access_token"] != "fixture" {
		t.Fatal("mixed drafts, changed the grant, or initialized identity on edit")
	}
	if status := f.request("PATCH", `{"name":"fixture.json","note":"only note"}`, tag).Code; status != 200 {
		t.Fatalf("unrelated edit returned %d", status)
	}
}

func TestCodexFingerprintPanelRejectsStaleAndInvalidDrafts(t *testing.T) {
	const src = `{"type":"codex","refresh_token":"fixture","note":"original"}`
	f := newFingerprintPanelFixture(t, src)
	tag := f.tag(t)
	const valid = `{"name":"fixture.json","codex_fingerprint.mode":"device"}`
	for _, invalidTag := range []string{`"wrong"`, "W/" + tag, " ", "*"} {
		if status := f.request("PATCH", valid, invalidTag).Code; status != 412 {
			t.Fatalf("stale revision returned %d", status)
		}
	}
	for _, field := range []string{
		`"codex_fingerprint.mode":"DEVICE"`, `"codex_fingerprint.mode":""`, `"codex_fingerprint.mode":"inherit"`,
		`"codex_fingerprint.mode":true`, `"codex_fingerprint.mode":23`, `"codex_fingerprint.mode":[]`,
		`"codex_fingerprint.mode":{"bad":"private-value"}`, `"codex_fingerprint.mode.field":null`,
		`"codex_fingerprint.mode":"off","codex_fingerprint.\u006dode":"full"`,
		`"codex_fingerprint.mode":"off","codex_fingerprint":null`,
		`"codex_fingerprint.mode":"device","codex_fingerprint.seed":null`,
		`"codex_fingerprint.mode":"full","name":"fixture.json"`,
		`"codex_fingerprint.mode":"off"} {"bad":true`,
	} {
		rec := f.request("PATCH", `{"name":"fixture.json","note":"bad",`+field+`}`, tag)
		if rec.Code != 400 || strings.Contains(rec.Body.String(), "private-value") || f.tag(t) != tag {
			t.Fatalf("invalid draft accepted or leaked, field=%s, status=%d", field, rec.Code)
		}
	}
	for _, replacement := range []string{
		`{"type":"codex","refresh_token":"renewed","note":"original"}`,
		`{"type":"codex","refresh_token":"fixture","note":"changed"}`,
		`{"type":"codex","refresh_token":"fixture","note":"original","disabled":true}`,
	} {
		if err := os.WriteFile(f.path, []byte(replacement), 0600); err != nil {
			t.Fatal(err)
		}
		for _, version := range []string{tag, f.tag(t)} {
			if rec := f.request("PATCH", valid, version); rec.Code != 412 {
				t.Fatalf("pending reload returned %d", rec.Code)
			}
		}
		if data, err := os.ReadFile(f.path); err != nil || !bytes.Equal(data, []byte(replacement)) {
			t.Fatal("overwrote replacement")
		}
	}
}

func TestCodexFingerprintPanelCredentialScope(t *testing.T) {
	f := newFingerprintPanelFixture(t, `{"type":"codex","access_token":"fixture"}`)
	tag := f.tag(t)
	for _, raw := range []string{
		`{"type":"codex","access_token":"fixture","codex_fingerprint.mode":"off"}`,
		`{"type":"codex","access_token":"fixture","codex_fingerprint":{"mode":"full","mode.child":true}}`,
		`{"type":"other","access_token":"fixture"}`,
		`{"type":"codex","api_key":"key","access_token":"fixture"}`,
		`{"type":"codex","api-key":"key","use_siwc":true,"siwc":{"access_token":"fixture"}}`,
		`{"type":"codex","auth_kind":"api-key","access_token":"fixture"}`,
		`{"type":"codex","auth_kind":[],"access_token":"fixture"}`,
		`{"type":"codex"}`,
		`{"type":"codex","access_token":"fixture","codex_fingerprint":{"mode":"device","mode":"off"}}`,
		`{"type":"codex","access_token":"fixture","codex_fingerprint":{},"codex_fingerprint":null}`,
	} {
		if err := os.WriteFile(f.path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if rec := f.request("GET", "", ""); rec.Code != 200 || rec.Header().Get("ETag") != "" {
			t.Fatal("issued an editable version for ambiguous or ineligible data")
		}
		if rec := f.request("PATCH", `{"name":"fixture.json","codex_fingerprint.mode":"session"}`, tag); rec.Code != 412 {
			t.Fatalf("replacement edit returned %d", rec.Code)
		}
	}
}

func TestCodexFingerprintPanelConditionalWritesOnlyMode(t *testing.T) {
	f := newFingerprintPanelFixture(t, `{"type":"codex","access_token":"fixture","codex_fingerprint":{"mode":"device","installation_id":"preserve"}}`)
	tag := f.tag(t)
	for _, field := range []string{
		`"codex_fingerprint":{"mode":"full"}`,
		`"codex_fingerprint":null`,
		`"codex_fingerprint.installation_id":"unintended"`,
	} {
		rec := f.request("PATCH", `{"name":"fixture.json",`+field+`}`, tag)
		if rec.Code != http.StatusBadRequest || f.tag(t) != tag {
			t.Fatalf("conditional edit of a non-mode field returned %d", rec.Code)
		}
	}
	// Original programmatic edits are still supported without a panel version.
	rec := f.request("PATCH", `{"name":"fixture.json","codex_fingerprint":{"mode":"device","installation_id":"explicit"}}`, "")
	if rec.Code != http.StatusOK || f.tag(t) == tag {
		t.Fatalf("unconditional complete edit returned %d", rec.Code)
	}
}

func TestCodexFingerprintPanelV8Upload(t *testing.T) {
	f := newFingerprintPanelFixture(t, `{"type":"codex","access_token":"fixture"}`)
	upload := func(raw string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set(ConfigV8ContextKey, true)
		c.Request = httptest.NewRequest(http.MethodPost, "/?name=fixture.json", strings.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		f.handler.UploadAuthFileV8(c)
		return rec
	}
	tag := f.tag(t)
	for _, invalid := range []string{
		`{"mode":"FULL"}`, `{"mode":true}`, `{"mode":"off","\u006dode":"session"}`,
		`{"mode":"full","identity_profile":"unknown"}`, `{"mode":"full","seed":"private-value"}`,
	} {
		rec := upload(`{"type":"codex","access_token":"fixture","codex_fingerprint":` + invalid + `}`)
		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "private-value") || f.tag(t) != tag {
			t.Fatalf("invalid upload should be rejected before writing, status %d", rec.Code)
		}
	}
	const valid = `{"type":"codex","access_token":"fixture","codex_fingerprint":{"mode":"device","future":true}}`
	if rec := upload(valid); rec.Code != http.StatusOK {
		t.Fatalf("valid upload returned %d", rec.Code)
	}
	const patch = `{"name":"fixture.json","codex_fingerprint.mode":"full"}`
	if f.request("PATCH", patch, tag).Code != http.StatusPreconditionFailed {
		t.Fatal("stale edit changed the uploaded file")
	}
	if rec := f.request("PATCH", patch, f.tag(t)); rec.Code != http.StatusOK {
		t.Fatalf("fresh edit returned %d", rec.Code)
	}
	updated, _ := f.manager.GetByID("fixture.json")
	fp := updated.Metadata["codex_fingerprint"].(map[string]any)
	if fp["future"] != true || fp["mode"] != "full" || len(fp) != 2 {
		t.Fatal("mode switch lost an extension or provisioned identity")
	}
}

func TestCodexFingerprintPanelPreservesExactExtensions(t *testing.T) {
	const extra = `{"id":9007199254740993,"list":[-0,9007199254740995,1.234567890123456789e-32]}`
	const original = `{"type":"codex","access_token":"fixture","proxy-url":"direct","use_siwc":true,"siwc":{"access_token":"secondary","extra":` + extra + `},"extension":` + extra + `,"codex_fingerprint":{"identity_profile":"isolated-v2","future":` + extra + `}}`
	f := newFingerprintPanelFixture(t, original)
	for _, tc := range []struct{ fields, mode string }{
		{`"codex_fingerprint.mode":"device"`, `"device"`},
		{`"codex_fingerprint.mode":"off","note":"edited","priority":3`, `"off"`},
		{`"codex_fingerprint.mode":null`, "null"},
	} {
		tag := f.tag(t)
		rec := f.request("PATCH", `{"name":"fixture.json",`+tc.fields+`}`, tag)
		if rec.Code != http.StatusOK {
			t.Fatalf("exact mode edit returned %d", rec.Code)
		}
		if f.tag(t) == tag {
			t.Fatal("file version did not change")
		}
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"extension", "siwc.extra", "codex_fingerprint.future"} {
			if ojson.GetBytesNoCopy(data, path).Raw != extra {
				t.Errorf("changed numeric tokens in %s", path)
			}
		}
		if ojson.GetBytesNoCopy(data, "codex_fingerprint.mode").Raw != tc.mode || ojson.GetBytesNoCopy(data, "codex_fingerprint.seed").Exists() || !ojson.GetBytesNoCopy(data, "proxy-url").Exists() || ojson.GetBytesNoCopy(data, "disabled").Exists() {
			t.Fatal("changed an unrelated field or lost the mode")
		}
		if tc.mode != `"device"` && (ojson.GetBytesNoCopy(data, "note").Str != "edited" || ojson.GetBytesNoCopy(data, "priority").Raw != "3") {
			t.Fatal("lost a sibling edit")
		}
	}
}

// Interleave a replacement after the handler check and before the store locks the file.
type fingerprintPanelStore struct {
	*fileauth.FileTokenStore
	before func() error
}

func (s fingerprintPanelStore) Save(ctx context.Context, a *coreauth.Auth) (string, error) {
	if err := s.before(); err != nil {
		return "", err
	}
	return s.FileTokenStore.Save(ctx, a)
}

func TestCodexFingerprintPanelSaveBarrier(t *testing.T) {
	const original = `{"type":"codex","access_token":"fixture","codex_fingerprint":{"mode":"device"},"note":"old"}`
	const replacement = `{"type":"codex","access_token":"refreshed","codex_fingerprint":{"mode":"full"},"note":"new"}`
	for _, tc := range []struct {
		name       string
		wantStatus int
		wantFile   string
	}{
		{"replacement", http.StatusPreconditionFailed, replacement},
		{"write-error", http.StatusInternalServerError, original},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFingerprintPanelFixture(t, original)
			store := fileauth.NewFileTokenStore()
			store.SetBaseDir(filepath.Dir(f.path))
			f.manager.SetStore(fingerprintPanelStore{store, func() error {
				if tc.name == "replacement" {
					return os.WriteFile(f.path, []byte(replacement), 0600)
				}
				return os.ErrPermission
			}})
			resp := f.request("PATCH", `{"name":"fixture.json","codex_fingerprint.mode":"off","note":"draft"}`, f.tag(t))
			if resp.Code != tc.wantStatus {
				t.Errorf("write result = %d, want %d", resp.Code, tc.wantStatus)
			}
			data, err := os.ReadFile(f.path)
			if err != nil || string(data) != tc.wantFile {
				t.Error("changed the on-disk version")
			}
			current, _ := f.manager.GetByID("fixture.json")
			if current.Metadata["codex_fingerprint"].(map[string]any)["mode"] != "device" || current.Metadata["note"] != "old" {
				t.Error("published a rejected or unconfirmed draft")
			}
		})
	}
}

func TestCodexFingerprintPanelInvalidParent(t *testing.T) {
	for _, body := range []string{"true", "42", `"invalid"`, `[]`} {
		f := newFingerprintPanelFixture(t, `{"type":"codex","access_token":"fixture"}`)
		if err := os.WriteFile(f.path, []byte(`{"type":"codex","access_token":"fixture","codex_fingerprint":`+body+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		if f.request("GET", "", "").Header().Get("ETag") != "" {
			t.Errorf("issued an editable version for a malformed parent %s", body)
		}
	}
	// An absent or null override inherits and can receive a leaf edit.
	for _, body := range []string{"null", `{"mode":null}`} {
		f := newFingerprintPanelFixture(t, `{"type":"codex","access_token":"fixture","codex_fingerprint":`+body+`}`)
		rec := f.request("PATCH", `{"name":"fixture.json","codex_fingerprint.mode":"off"}`, f.tag(t))
		if rec.Code != 200 {
			t.Errorf("correctable leaf returned %d", rec.Code)
		}
	}
}

func TestCodexFingerprintPanelSkippedStore(t *testing.T) {
	const original = `{"type":"codex","access_token":"fixture","codex_fingerprint":{"mode":"device"}}`
	f := newFingerprintPanelFixture(t, original)
	f.manager.SetStore(nil)
	rec := f.request("PATCH", `{"name":"fixture.json","codex_fingerprint.mode":"off"}`, f.tag(t))
	if rec.Code == 200 {
		t.Error("reported a saved edit without a store")
	}
	if a, _ := f.manager.GetByID("fixture.json"); a.Metadata["codex_fingerprint"].(map[string]any)["mode"] != "device" {
		t.Error("published skipped edit")
	}
}

func TestCodexFingerprintPanelAliasScope(t *testing.T) {
	f := newFingerprintPanelFixture(t, `{"type":"codex","access_token":"fixture","disable-cooling":false,"using-api":"unknown","use-siwc":"extension","request-retry":2}`)
	const patch = `{"name":"fixture.json","codex_fingerprint.mode":"off","disable-cooling":true,"use_siwc":false,"using_api":false,"request_retry":null}`
	if rec := f.request("PATCH", patch, f.tag(t)); rec.Code != 200 {
		t.Fatalf("patch returned %d", rec.Code)
	}
	content, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"disable_cooling": "true", "disable-cooling": "", "request-retry": "", "request_retry": "", "using-api": `"unknown"`, "use-siwc": `"extension"`, "use_siwc": "false", "using_api": "false"} {
		if ojson.GetBytesNoCopy(content, key).Raw != want {
			t.Errorf("incorrect stored field %s", key)
		}
	}
}

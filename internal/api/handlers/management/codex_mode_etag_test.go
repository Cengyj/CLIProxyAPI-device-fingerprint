package management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	fileauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexConvergenceCredentialPrecondition(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "")
	dir := t.TempDir()
	store := fileauth.NewFileTokenStore()
	store.SetBaseDir(dir)
	manager := coreauth.NewManager(store, nil, nil)
	for _, provider := range []string{"codex", "other"} {
		name := provider + ".json"
		_, err := manager.Register(context.Background(), &coreauth.Auth{
			ID: name, FileName: name, Provider: provider,
			Attributes: map[string]string{"path": filepath.Join(dir, name)},
			Metadata:   map[string]any{"type": provider, "access_token": "fixture-only"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandlerWithoutConfigFilePath(&config.Config{AuthDir: dir}, manager)
	request := func(v8 bool, method, name, tag, fields string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set(ConfigV8ContextKey, v8)
		c.Request = httptest.NewRequest(method, "/?name="+name, strings.NewReader(fields))
		if tag != "" {
			c.Request.Header.Set("If-Match", tag)
		}
		if method == http.MethodGet {
			h.DownloadAuthFile(c)
		} else {
			h.PatchAuthFileFields(c)
		}
		return rec
	}
	read := func() string {
		rec := request(true, "GET", "codex.json", "", "")
		tag := rec.Header().Get("ETag")
		if rec.Code != 200 || len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' || strings.Contains(tag, "fixture") {
			t.Fatalf("missing or unsafe strong tag: status %d", rec.Code)
		}
		return tag
	}
	const enable = `{"name":"codex.json","codex_convergence_mode":"device","note":"a"}`
	const disable = `{"name":"codex.json","codex_convergence_mode":"off","note":"b"}`
	patch := func(tag, body string) int { return request(true, "PATCH", "", tag, body).Code }
	tag := read()
	if read() != tag {
		t.Fatal("read changed the tag")
	}
	for _, notMatching := range []string{`"stale"`, "W/" + tag, "malformed"} {
		if status := patch(notMatching, enable); status != 412 || read() != tag {
			t.Fatalf("stale edit: %d", status)
		}
	}
	start := make(chan struct{})
	replies := make(chan int, 2)
	for _, body := range []string{enable, disable} {
		go func() { <-start; replies <- patch(tag, body) }()
	}
	close(start)
	a, b := <-replies, <-replies
	if !(a == 200 && b == 412 || a == 412 && b == 200) {
		t.Fatalf("concurrent edits: %d, %d", a, b)
	}
	current, _ := manager.GetByID("codex.json")
	mode, note := current.Metadata["codex_convergence_mode"], current.Metadata["note"]
	if !(mode == "device" && note == "a" || mode == "off" && note == "b") {
		t.Fatal("mixed updates")
	}
	next := read()
	if next == tag || patch(next, `{"name":"codex.json","codex_convergence_mode":null}`) != 200 {
		t.Fatal("updated version did not allow inheritance")
	}
	if patch("", enable) != 200 || patch(tag, `{"name":"codex.json","note":"other"}`) != 200 {
		t.Fatal("unconditional or unrelated edit was blocked")
	}
	if request(false, "GET", "codex.json", "", "").Header().Get("ETag") != "" || request(false, "PATCH", "", tag, disable).Code != 200 {
		t.Fatal("changed legacy behavior")
	}
	if request(true, "GET", "other.json", "", "").Header().Get("ETag") != "" {
		t.Fatal("tag on a different provider")
	}
	filename := filepath.Join(dir, "codex.json")
	original := read()
	for _, body := range []string{
		`{"type":"codex","siwc":{"access_token":"test"}}`,
		`{"type":"codex","api_key":"test","access_token":"fixture"}`,
		`{"type":"codex","auth_kind":"apikey","access_token":"fixture"}`,
		`{"type":"codex"}`,
	} {
		if err := os.WriteFile(filename, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := request(true, "GET", "codex.json", "", "")
		if rec.Code != 200 || rec.Header().Get("ETag") != "" || patch(original, enable) != 412 {
			t.Fatal("non-OAuth replacement was versioned or overwritten")
		}
	}
	if err := os.WriteFile(filename, []byte(`{"type":"codex","access_token":"new-owner","codex_convergence_mode":"off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if patch(original, enable) != 412 || patch(read(), enable) != 412 {
		t.Fatal("disk replacement pending reload must not be overwritten")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if patch(original, enable) != 412 {
		t.Fatal("removed file was restored")
	}
}

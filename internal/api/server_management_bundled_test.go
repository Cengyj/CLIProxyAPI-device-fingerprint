package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/managementasset"
)

func TestManagementBundledPanelServedAndRevalidated(t *testing.T) {
	t.Setenv("MANAGEMENT_STATIC_PATH", "")
	s := newTestServerWithOptions(t)
	request := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/management.html?safe-mode=configure", nil)
		req.Header.Set("If-None-Match", etag)
		rr := httptest.NewRecorder()
		s.engine.ServeHTTP(rr, req)
		return rr
	}
	body, etag := managementasset.BundledPanel()
	first := request("")
	if first.Code != http.StatusOK || !bytes.Equal(first.Body.Bytes(), body) || first.Header().Get("ETag") != etag {
		t.Fatalf("bundle response: status=%d, ETag=%q", first.Code, first.Header().Get("ETag"))
	}
	if first.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("panel must revalidate after backend updates")
	}
	if cached := request(etag); cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
		t.Fatal("matching panel validator must return an empty 304")
	}
	if changed := request(`"older-panel"`); changed.Code != http.StatusOK || !bytes.Equal(changed.Body.Bytes(), body) {
		t.Fatal("older panel validator must receive the current bundle")
	}
}

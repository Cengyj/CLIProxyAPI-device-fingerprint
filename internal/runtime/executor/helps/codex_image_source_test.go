package helps

import (
	"context"
	"net/http"
	"testing"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestRestoreCodexImageSourceKeepsInterceptorChanges(t *testing.T) {
	raw, prepared := []byte("ingress bytes"), []byte("prepared bytes")
	ctx := codexrequest.WithMultipartSource(context.Background(), raw, "multipart/form-data; boundary=raw", prepared, "multipart/form-data; boundary=prepared")
	for _, tc := range []struct {
		name, body, original, contentType string
		restore                           bool
	}{
		{"unchanged", string(prepared), string(prepared), "multipart/form-data; boundary=prepared", true},
		{"separate original", string(prepared), "explicit plugin source", "multipart/form-data; boundary=prepared", false},
		{"changed body", "plugin body", "plugin body", "multipart/form-data; boundary=prepared", false},
		{"changed content type", string(prepared), string(prepared), "multipart/form-data; boundary=plugin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{"Content-Type": {tc.contentType}, "X-Plugin": {"preserved"}}
			req, opts := RestoreCodexImageSource(ctx, core.Request{Model: "aliased-model", Payload: []byte(tc.body)}, core.Options{OriginalRequest: []byte(tc.original), Headers: headers})
			wantBody, wantOriginal, wantType := tc.body, tc.original, tc.contentType
			if tc.restore {
				wantBody, wantOriginal, wantType = string(raw), string(raw), "multipart/form-data; boundary=raw"
			}
			if string(req.Payload) != wantBody || string(opts.OriginalRequest) != wantOriginal || opts.Headers.Get("Content-Type") != wantType || req.Model != "aliased-model" || opts.Headers.Get("X-Plugin") != "preserved" {
				t.Fatalf("unexpected restoration: request=%+v options=%+v", req, opts)
			}
			if headers.Get("Content-Type") != tc.contentType {
				t.Fatal("mutated caller headers")
			}
		})
	}
}

package codexrequest

import (
	"bytes"
	"context"
	"testing"
)

func TestMultipartSourceIsBoundAndOwned(t *testing.T) {
	raw, prepared := []byte("wire image[] then image"), []byte("rebuilt image then image[]")
	ctx := WithMultipartSource(context.Background(), raw, "multipart/form-data; boundary=wire", prepared, "multipart/form-data; boundary=rebuilt")
	raw[0] = 'X'
	ctx = CopyMultipartSource(context.Background(), ctx)
	for i := 0; i < 3; i++ {
		got, kind, ok := RestoreMultipartSource(ctx, prepared, "multipart/form-data; boundary=rebuilt")
		if !ok || string(got) != "wire image[] then image" || kind != "multipart/form-data; boundary=wire" {
			t.Fatalf("source changed across retries: %q %q %t", got, kind, ok)
		}
		got[0] = 'Y'
	}
	for _, tc := range []struct{ body, kind string }{{"edited", "multipart/form-data; boundary=rebuilt"}, {string(prepared), "multipart/form-data; boundary=plugin"}} {
		if _, _, ok := RestoreMultipartSource(ctx, []byte(tc.body), tc.kind); ok {
			t.Fatal("restored over a changed plugin request")
		}
	}
	if !bytes.Equal(prepared, []byte("rebuilt image then image[]")) {
		t.Fatal("prepared request was mutated")
	}
}

func TestDeferredImageValidationSurvivesPolicyChangesAndSourceReplacement(t *testing.T) {
	ctx := WithDeferredImageValidation(context.Background(), "Invalid request: image is required")
	ctx = WithMultipartSource(ctx, []byte("wire"), "original", []byte("prepared"), "rebuilt")
	ctx = CopyMultipartSource(context.Background(), ctx)
	if err := CheckDeferredImageValidation(ctx, true); err != nil {
		t.Fatalf("device rejected: %v", err)
	}
	// A changed payload invalidates restoration, but not the original admission
	// constraint. A later selection cannot obtain compatibility by retrying off.
	if _, _, ok := RestoreMultipartSource(ctx, []byte("plugin"), "rebuilt"); ok {
		t.Fatal("restored a replaced body")
	}
	err := CheckDeferredImageValidation(ctx, false)
	rejection, ok := err.(interface {
		StatusCode() int
		IsRequestScoped() bool
		IsRequestStop() bool
	})
	if !ok || rejection.StatusCode() != 400 || !rejection.IsRequestScoped() || !rejection.IsRequestStop() || err.Error() != "Invalid request: image is required" {
		t.Fatalf("excluded selection lost its original terminal validation: %v", err)
	}
	if err := CheckDeferredImageValidation(context.Background(), false); err != nil {
		t.Fatalf("unrelated request acquired validation: %v", err)
	}
}

func TestDeferredImageModelValidationKeepsOriginalErrorAndSelectedTarget(t *testing.T) {
	ctx := WithDeferredImageModelValidation(t.Context(), "original unsupported model")
	ctx = WithDeferredImageValidation(ctx, "later missing image")
	ctx = CopyMultipartSource(context.Background(), ctx)
	if err := CheckDeferredImageValidation(ctx, false); err == nil || err.Error() != "original unsupported model" {
		t.Fatalf("lost the original rejection priority: %v", err)
	}
	if err := CheckDeferredImageModelValidation(ctx, "gpt-5.4-mini"); err == nil || err.Error() != "original unsupported model" {
		t.Fatalf("an unrelated selected alias target bypassed validation: %v", err)
	}
	if err := CheckDeferredImageModelValidation(ctx, "prefix/gpt-image-2"); err != nil {
		t.Fatalf("image alias target rejected: %v", err)
	}
}

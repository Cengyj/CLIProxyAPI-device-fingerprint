package management

import (
	"bytes"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexImageBridgeV8CredentialValidation(t *testing.T) {
	for _, tc := range []struct {
		key   string
		raw   string
		valid bool
	}{
		{config.CodexImageBridgeMetadataKey, `true`, false},
		{config.CodexImageBridgeMetadataKey, `false`, false},
		{config.CodexImageBridgeMetadataKey, `null`, true},
		{config.CodexImageBridgeMetadataKey, `"true"`, false},
		{config.CodexImageBridgeMetadataKey, `1`, false},
		{config.CodexImageBridgeMetadataKey, `{}`, false},
		{config.CodexImageBridgeMetadataKey + ".nested", `true`, false},
		{config.CodexImageModelMetadataKey, `"gpt-image-2.5"`, true},
		{config.CodexImageModelMetadataKey, `null`, true},
		{config.CodexImageModelMetadataKey, `42`, false},
		{config.CodexImageModelMetadataKey, `"gpt-image-unknown"`, false},
		{config.CodexImageModelMetadataKey + ".nested", `"gpt-image-2"`, false},
	} {
		t.Run(tc.key+"/"+tc.raw, func(t *testing.T) {
			h, router, path := newCodexIdentityV8Credentials(t)
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, `"device"`), ""), http.StatusOK)
			before := codexIdentityV8Read(t, path)
			authBefore := codexIdentityV8Credential(t, h)
			doc := ojson.NewDocString(`{"name":"fixture.json"}`)
			if err := doc.SetRaw(strings.ReplaceAll(tc.key, ".", `\.`), tc.raw); err != nil {
				t.Fatal(err)
			}
			want := http.StatusBadRequest
			if tc.valid {
				want = http.StatusOK
			}
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", doc.String(), ""), want)
			auth := codexIdentityV8Credential(t, h)
			if !tc.valid {
				if !bytes.Equal(before, codexIdentityV8Read(t, path)) || !reflect.DeepEqual(authBefore, auth) {
					t.Fatal("invalid field changed file or live auth")
				}
				return
			}
			stored := ojson.NewDoc(codexIdentityV8Read(t, path))
			if !reflect.DeepEqual(auth.Metadata[tc.key], stored.Get(tc.key).Value()) {
				t.Fatal("live and persisted override disagree")
			}
			for _, key := range []string{"account_id", "chatgpt_user_id", "access_token", "refresh_token", "client_id", "priority", "weight", config.CodexConvergenceMetadataKey} {
				if !reflect.DeepEqual(authBefore.Metadata[key], auth.Metadata[key]) {
					t.Fatalf("unrelated field %s changed", key)
				}
			}
		})
	}
	for _, key := range []string{config.CodexImageModelMetadataKey} {
		t.Run("upload_reject_"+key, func(t *testing.T) {
			h, router, _ := newCodexIdentityV8Credentials(t)
			doc := ojson.NewDocString(codexIdentityV8Fixture(t, ""))
			if err := doc.Set(key, 42); err != nil {
				t.Fatal(err)
			}
			codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", doc.String(), ""), http.StatusBadRequest)
			if len(h.authManager.List()) != 0 {
				t.Fatal("invalid first upload published a credential")
			}
		})
	}
}

// Existing files keep retired metadata without treating it as an activation policy.
func TestCodexImageBridgeV8LegacyCredentialMigration(t *testing.T) {
	for _, mode := range []string{"", `"off"`, `"device"`} {
		for _, raw := range []string{`true`, `false`, `"dirty"`, `42`, `{}`, `[]`} {
			t.Run(mode+"/"+raw, func(t *testing.T) {
				h, router, path := newCodexIdentityV8Credentials(t)
				doc := ojson.NewDocString(codexIdentityV8Fixture(t, mode))
				if err := doc.SetRaw(config.CodexImageBridgeMetadataKey, raw); err != nil {
					t.Fatal(err)
				}
				codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", doc.String(), ""), http.StatusOK)
				auth := codexIdentityV8Credential(t, h)
				if !reflect.DeepEqual(auth.Metadata[config.CodexImageBridgeMetadataKey], ojson.Parse(raw).Value()) {
					t.Fatal("legacy upload changed retained opaque metadata")
				}
				wantMode, err := config.ParseCodexConvergenceMode(doc.Get(config.CodexConvergenceMetadataKey).Value())
				if err != nil {
					t.Fatal(err)
				}
				gotMode, err := config.ParseCodexConvergenceMode(auth.Metadata[config.CodexConvergenceMetadataKey])
				if err != nil || gotMode != wantMode {
					t.Fatal("retired boolean changed the uploaded mode")
				}
				before := auth.Clone()
				patch := `{"name":"fixture.json","codex_image_generation_bridge":null}`
				codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, "/v8/management/credentials/fields", patch, ""), http.StatusOK)
				auth = codexIdentityV8Credential(t, h)
				if _, exists := auth.Metadata[config.CodexImageBridgeMetadataKey]; exists || ojson.GetBytesNoCopy(codexIdentityV8Read(t, path), config.CodexImageBridgeMetadataKey).Exists() {
					t.Fatal("null did not physically remove the retired field")
				}
				delete(before.Metadata, config.CodexImageBridgeMetadataKey)
				// The original file store writes the current disabled state on every save.
				before.Metadata["disabled"] = before.Disabled
				if !reflect.DeepEqual(before.Metadata, auth.Metadata) {
					t.Fatal("legacy cleanup changed unrelated credential metadata")
				}
			})
		}
	}
}

func TestCodexImageBridgeLegacyEndpointContractUnchanged(t *testing.T) {
	h, router, path := newCodexIdentityV8Credentials(t)
	codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPost, "/v8/management/credentials?name=fixture.json", codexIdentityV8Fixture(t, `"off"`), ""), http.StatusOK)
	router.PATCH("/v0/management/auth-files/fields", h.PatchAuthFileFields)
	for _, raw := range []string{`true`, `false`, `null`} {
		patch := `{"name":"fixture.json","codex_image_generation_bridge":` + raw + `}`
		codexIdentityV8Status(t, codexIdentityV8Request(t, router, http.MethodPatch, "/v0/management/auth-files/fields", patch, ""), http.StatusOK)
		auth := codexIdentityV8Credential(t, h)
		if _, exists := auth.Metadata[config.CodexImageBridgeMetadataKey]; !exists {
			t.Fatal("v8-only physical deletion leaked into the legacy endpoint")
		}
		stored := ojson.GetBytesNoCopy(codexIdentityV8Read(t, path), config.CodexImageBridgeMetadataKey)
		if !stored.Exists() || !reflect.DeepEqual(stored.Value(), ojson.Parse(raw).Value()) {
			t.Fatal("legacy metadata PATCH no longer preserves its original null/value contract")
		}
	}
}

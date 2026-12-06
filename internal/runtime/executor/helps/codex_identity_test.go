package helps

import (
	"context"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func identityTestAuth() *coreauth.Auth {
	return &coreauth.Auth{ID: "fixture.json", Provider: "codex", Attributes: map[string]string{coreauth.AttributeAuthKind: coreauth.AuthKindOAuth}, Metadata: map[string]any{"account_id": "account-A", "chatgpt_user_id": "user-A", "access_token": "opaque-local-token"}}
}
func identityTestConfig() *config.Config {
	c := &config.Config{}
	c.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	return c
}
func identityTestJWT(account, user string) string {
	raw, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": account, "chatgpt_user_id": user}})
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".local"
}
func identityTestPrepare(t *testing.T, raw string, headers http.Header) (*CodexIdentitySnapshot, *ojson.Doc) {
	t.Helper()
	d := ojson.NewDocString(raw)
	s, err := PrepareCodexIdentity(context.Background(), identityTestConfig(), identityTestAuth(), false, headers, []byte(raw), d)
	if err != nil {
		t.Fatal(err)
	}
	if s == nil {
		t.Fatal("expected prepared identity")
	}
	return s, d
}

func TestCodexIdentityPolicyAndOffNoMutation(t *testing.T) {
	tests := []struct {
		name   string
		cfg    *config.Config
		edit   func(*coreauth.Auth)
		siwc   bool
		want   config.CodexConvergenceMode
		source string
	}{
		{name: "default", want: config.CodexConvergenceOff, source: "default"},
		{name: "global", cfg: identityTestConfig(), want: config.CodexConvergenceDevice, source: "global"},
		{name: "credential_on_global_off", edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = " DEVICE " }, want: config.CodexConvergenceDevice, source: "credential"},
		{name: "credential_off", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }, want: config.CodexConvergenceOff, source: "credential"},
		{name: "null_inherits", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = nil }, want: config.CodexConvergenceDevice, source: "global"},
		{name: "empty_inherits", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "  " }, want: config.CodexConvergenceDevice, source: "global"},
		{name: "invalid_safely_off", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = true }, want: config.CodexConvergenceOff, source: "invalid_credential_policy"},
		{name: "api_key_attribute", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Attributes["api_key"] = "test-api-key" }, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "api_key_kind", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Attributes[coreauth.AttributeAuthKind] = coreauth.AuthKindAPIKey }, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "blank_api_key_oauth_fallback", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			delete(a.Attributes, coreauth.AttributeAuthKind)
			a.Attributes["api_key"] = " \t "
		}, want: config.CodexConvergenceDevice, source: "global"},
		{name: "blank_api_key_explicit_kind", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Attributes[coreauth.AttributeAuthKind] = coreauth.AuthKindAPIKey
			a.Attributes["api_key"] = " \t "
		}, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "api_key_metadata_kind", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Attributes = nil
			a.Metadata[coreauth.AttributeAuthKind] = " API-KEY "
		}, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "oauth_metadata_kind", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Attributes = nil
			a.Metadata[coreauth.AttributeAuthKind] = " OAuth2 "
		}, want: config.CodexConvergenceDevice, source: "global"},
		{name: "invalid_metadata_kind_falls_back_to_oauth", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Attributes = nil
			a.Metadata[coreauth.AttributeAuthKind] = true
		}, want: config.CodexConvergenceDevice, source: "global"},
		{name: "metadata_api_key_is_not_runtime_key", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Metadata["api_key"] = "unused-metadata-field"
		}, want: config.CodexConvergenceDevice, source: "global"},
		{name: "provider_case", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Provider = "CoDeX" }, want: config.CodexConvergenceDevice, source: "global"},
		{name: "metadata_type_cannot_override_provider", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Provider = "claude"
			a.Metadata["type"] = "codex"
		}, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "other_provider", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Provider = "claude" }, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "actual_siwc", cfg: identityTestConfig(), siwc: true, want: config.CodexConvergenceOff, source: "outside_scope"},
		{name: "configured_siwc_actual_oauth", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) {
			a.Metadata["use_siwc"] = true
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
		}, want: config.CodexConvergenceDevice, source: "global"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := identityTestAuth()
			if tt.edit != nil {
				tt.edit(a)
			}
			before := a.Clone()
			mode, source := CodexIdentityPolicy(tt.cfg, a, tt.siwc)
			if mode != tt.want || source != tt.source {
				t.Fatalf("policy=(%s,%s), want (%s,%s)", mode, source, tt.want, tt.source)
			}
			if !reflect.DeepEqual(a, before) {
				t.Fatal("policy mutated auth")
			}
			if mode != config.CodexConvergenceOff {
				return
			}
			raw := `{"client_metadata":{"session_id":false,"session_id":"bad"},"input":"keep"}`
			d := ojson.NewDocString(raw)
			h := http.Header{"Session-Id": []string{"one", "two"}}
			hb := h.Clone()
			snap, err := PrepareCodexIdentity(context.Background(), tt.cfg, a, tt.siwc, h, []byte(raw), d)
			if err != nil || snap != nil || d.String() != raw || !reflect.DeepEqual(h, hb) {
				t.Fatalf("off path changed request: snapshot=%v err=%v", snap, err)
			}
		})
	}
	if mode, source := CodexIdentityPolicy(identityTestConfig(), nil, false); mode != config.CodexConvergenceOff || source != "outside_scope" {
		t.Fatal("nil auth not excluded")
	}
	c := identityTestConfig()
	c.Codex.IdentityConvergence.Mode = "not-valid"
	if mode, source := CodexIdentityPolicy(c, identityTestAuth(), false); mode != config.CodexConvergenceOff || source != "invalid_global_policy" {
		t.Fatal("invalid global policy enabled")
	}
}

func TestCodexIdentitySubjectLifecycle(t *testing.T) {
	tests := []struct {
		name    string
		edit    func(*coreauth.Auth)
		subject []string
		reason  string
	}{
		{name: "metadata", subject: []string{"account", "account-A", "user", "user-A"}, reason: "account_user"},
		{name: "access_claims", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			delete(a.Metadata, "chatgpt_user_id")
			a.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
		}, subject: []string{"account", "account-A", "user", "user-A"}, reason: "account_user"},
		{name: "id_claims", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			delete(a.Metadata, "chatgpt_user_id")
			a.Metadata["id_token"] = identityTestJWT("account-A", "user-A")
		}, subject: []string{"account", "account-A", "user", "user-A"}, reason: "account_user"},
		{name: "stale_metadata_user", edit: func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-A", "fresh-user") }, subject: []string{"account", "account-A", "user", "fresh-user"}, reason: "metadata_user_superseded"},
		{name: "account_conflict", edit: func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-B", "user-A") }, reason: "subject_conflict"},
		{name: "account_only", edit: func(a *coreauth.Auth) { delete(a.Metadata, "chatgpt_user_id") }, subject: []string{"account", "account-A"}, reason: "account_only"},
		{name: "credential_fallback", edit: func(a *coreauth.Auth) { delete(a.Metadata, "account_id") }, subject: []string{"credential", "fixture.json"}, reason: "credential_only"},
		{name: "missing", edit: func(a *coreauth.Auth) { delete(a.Metadata, "account_id"); a.ID = " " }, reason: "missing_subject"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := identityTestAuth()
			if tt.edit != nil {
				tt.edit(a)
			}
			got, reason := codexIdentitySubject(a)
			if !reflect.DeepEqual(got, tt.subject) || reason != tt.reason {
				t.Fatalf("subject=%v reason=%s, want %v/%s", got, reason, tt.subject, tt.reason)
			}
		})
	}
	base := identityTestAuth()
	subject, _ := codexIdentitySubject(base)
	for _, field := range []string{"access_token", "refresh_token", "client_id", "priority", "weight", "email"} {
		a := base.Clone()
		a.Metadata[field] = "rotated-value"
		a.ID = "renamed-file.json"
		got, _ := codexIdentitySubject(a)
		if !reflect.DeepEqual(got, subject) {
			t.Fatalf("stable subject depends on %s", field)
		}
	}
	for _, field := range []string{"account_id", "chatgpt_user_id"} {
		a := base.Clone()
		a.Metadata[field] = "different"
		got, _ := codexIdentitySubject(a)
		if reflect.DeepEqual(got, subject) {
			t.Fatalf("subject failed to isolate %s", field)
		}
	}
}

func TestCodexIdentityConflictingTokenUsersDiagnostic(t *testing.T) {
	a := identityTestAuth()
	a.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
	a.Metadata["id_token"] = identityTestJWT("account-A", "older-user")
	subject, reason := codexIdentitySubject(a)
	if !reflect.DeepEqual(subject, []string{"account", "account-A", "user", "user-A"}) || reason != "id_user_superseded" {
		t.Fatalf("access/id disagreement subject=%v reason=%s; field contract requires id_user_superseded", subject, reason)
	}
}

func TestCodexIdentityDeviceWireSubjectLifecycle(t *testing.T) {
	// These installation constants were computed with Python hashlib/uuid.
	// Wire metadata selection must not replace the separate trusted-owner checks.
	for _, tt := range []struct {
		name         string
		edit         func(*coreauth.Auth)
		installation string
	}{
		{name: "metadata", installation: "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
		{name: "access_claims_only", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			delete(a.Metadata, "chatgpt_user_id")
			a.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
		}, installation: "afdc06b4-9de6-4a6e-8aa2-87412174532f"},
		{name: "id_claims_only", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			delete(a.Metadata, "chatgpt_user_id")
			a.Metadata["id_token"] = identityTestJWT("account-A", "user-A")
		}, installation: "afdc06b4-9de6-4a6e-8aa2-87412174532f"},
		{name: "stale_metadata_user", edit: func(a *coreauth.Auth) {
			a.Metadata["access_token"] = identityTestJWT("account-A", "fresh-user")
		}, installation: "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
		{name: "account_conflict", edit: func(a *coreauth.Auth) {
			a.Metadata["access_token"] = identityTestJWT("account-B", "user-A")
		}, installation: "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
		{name: "account_only", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "chatgpt_user_id")
		}, installation: "2395e9b2-917a-46cc-bb20-d05c2414e3ca"},
		{name: "credential_fallback", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
		}, installation: "afdc06b4-9de6-4a6e-8aa2-87412174532f"},
		{name: "missing", edit: func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			a.ID = " "
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			auth := identityTestAuth()
			if tt.edit != nil {
				tt.edit(auth)
			}
			before := auth.Clone()
			snapshot, errPrepare := PrepareCodexIdentity(context.Background(), identityTestConfig(), auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
			if errPrepare != nil {
				t.Fatal(errPrepare)
			}
			if tt.installation == "" {
				if snapshot == nil || !snapshot.validationOnly || len(snapshot.values) != 0 {
					t.Fatal("missing wire subject must only retain duplicate-key validation")
				}
			} else if snapshot == nil || snapshot.values["installation"] != tt.installation {
				t.Fatalf("wire installation differs from independent metadata-subject vector %q", tt.installation)
			}
			if !reflect.DeepEqual(auth, before) {
				t.Fatal("wire preparation mutated trusted credential state")
			}
		})
	}
}

func TestCodexIdentityIndependentVectors(t *testing.T) {
	// Wire constants come from an independent Python implementation of the
	// reference subject/scoped-ID algorithms. The internal binding additionally
	// retains the independently recomputed trusted-owner digest.
	s, _ := identityTestPrepare(t, `{}`, nil)
	if got := s.values["installation"]; got != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
		t.Fatalf("installation vector = %s", got)
	}
	if got := s.Binding(); got != "4ecde28a6c5c0735259212af42e102bde92232ef19e0d9f8fa859cd3465a1239" {
		t.Fatalf("binding vector = %s", got)
	}
	for _, tt := range []struct{ raw, want string }{
		{"019b2000-1234-7abc-8def-0123456789ab", "019b2000-1234-71b7-9728-916009143667"},
		{"12345678-1234-4234-8234-123456789abc", "f2cbc092-9090-4f84-97f1-2e1b9b2f6184"},
		{"Opaque-session-A", "Opaque-session-A-12e4504015f76503"},
		{"会话甲", "会话甲-420479c1514618be"},
		{"019b2000-1234-7abc-8def-0123456789ab:0007", "019b2000-1234-71b7-9728-916009143667:0007"},
	} {
		if got := s.mapID(tt.raw); got != tt.want {
			t.Errorf("vector %q = %s, want %s", tt.raw, got, tt.want)
		}
	}
}

func TestCodexIdentityFixedSeedProperties2000(t *testing.T) {
	const seed int64 = 20261202
	rng := rand.New(rand.NewSource(seed))
	s, _ := identityTestPrepare(t, `{}`, nil)
	otherAuth := identityTestAuth()
	otherAuth.Metadata["account_id"] = "account-B"
	other, errPrepare := PrepareCodexIdentity(context.Background(), identityTestConfig(), otherAuth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
	if errPrepare != nil || other == nil {
		t.Fatalf("prepare other account: %v", errPrepare)
	}
	seen := make(map[string]string, 4000)
	for i := 0; i < 2000; i++ {
		var original uuid.UUID
		_, _ = rng.Read(original[:])
		original[6] = (original[6] & 15) | byte([]int{1, 4, 7}[i%3]<<4)
		original[8] = (original[8] & 63) | 128
		raw := original.String()
		mapped := s.mapID(raw)
		parsed, err := uuid.Parse(mapped)
		if err != nil {
			t.Fatalf("seed=%d i=%d invalid UUID", seed, i)
		}
		if parsed.Version() != original.Version() || parsed.Variant() != original.Variant() {
			t.Fatalf("seed=%d i=%d shape changed", seed, i)
		}
		if original.Version() == 7 && string(parsed[:6]) != string(original[:6]) {
			t.Fatalf("seed=%d i=%d v7 time changed", seed, i)
		}
		if mapped == raw || other.mapID(raw) == mapped {
			t.Fatalf("seed=%d i=%d identity not isolated", seed, i)
		}
		for _, variant := range []string{strings.ToUpper(raw), "urn:uuid:" + raw, "{" + raw + "}", strings.ReplaceAll(raw, "-", "")} {
			variantMapped := s.mapID(variant)
			variantUUID, errVariant := uuid.Parse(variantMapped)
			if errVariant != nil || variantUUID.Version() != original.Version() || variantUUID.Variant() != original.Variant() {
				t.Fatalf("seed=%d i=%d variant lost UUID shape", seed, i)
			}
			if variant != raw && variantMapped == mapped {
				t.Fatalf("seed=%d i=%d distinct raw UUID spellings were normalized before hashing", seed, i)
			}
			if original.Version() == 7 && string(variantUUID[:6]) != string(original[:6]) {
				t.Fatalf("seed=%d i=%d variant changed UUIDv7 time", seed, i)
			}
			if s.mapID(" "+variant+" ") != variantMapped || other.mapID(variant) == variantMapped {
				t.Fatalf("seed=%d i=%d variant trim or account isolation failed", seed, i)
			}
		}
		counter := fmt.Sprintf("%04d", rng.Intn(10000))
		if s.mapID(raw+":"+counter) != mapped+":"+counter {
			t.Fatalf("seed=%d i=%d window relation changed", seed, i)
		}
		opaque := fmt.Sprintf("opaque-%d-%016x", i, rng.Uint64())
		opaqueMapped := s.mapID(opaque)
		suffix, errSuffix := hex.DecodeString(strings.TrimPrefix(opaqueMapped, opaque+"-"))
		if !strings.HasPrefix(opaqueMapped, opaque+"-") || errSuffix != nil || len(suffix) != 8 {
			t.Fatalf("seed=%d i=%d opaque contract failed", seed, i)
		}
		for input, output := range map[string]string{raw: mapped, opaque: opaqueMapped} {
			if previous, ok := seen[output]; ok && previous != input {
				t.Fatalf("seed=%d i=%d observed collision", seed, i)
			}
			seen[output] = input
		}
		rawBody := fmt.Sprintf(`{"client_metadata":{"session_id":%q,"thread_id":%q,"x-client-request-id":%q,"x-codex-window-id":%q},"prompt_cache_key":"untouched"}`, raw, raw, raw, raw+":"+counter)
		headers := http.Header{"Session-Id": []string{raw}, "Thread-Id": []string{raw}, "X-Client-Request-Id": []string{raw}, "X-Codex-Window-Id": []string{raw + ":" + counter}}
		snapshot, d := identityTestPrepare(t, rawBody, headers)
		for _, field := range []string{"session_id", "thread_id"} {
			if d.Get("client_metadata."+field).String() != mapped {
				t.Fatalf("seed=%d i=%d relation %s", seed, i, field)
			}
		}
		if d.Get("client_metadata.x-client-request-id").String() != raw {
			t.Fatalf("seed=%d i=%d HTTP body request ID must remain the original value", seed, i)
		}
		if d.Get("prompt_cache_key").String() != "untouched" {
			t.Fatal("cache key changed")
		}
		req, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), snapshot), http.MethodPost, "http://example.invalid", nil)
		req.Header = headers.Clone()
		ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", d.Bytes())
		if req.Header.Get("Session-Id") != mapped || req.Header.Get("Thread-Id") != mapped || req.Header.Get("X-Codex-Window-Id") != mapped+":"+counter || req.Header.Get("X-Client-Request-Id") != mapped {
			t.Fatalf("seed=%d i=%d head/body relation", seed, i)
		}
		// A transport re-encoding call must restore the same snapshot rather than map a second time.
		ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", d.Bytes())
		if req.Header.Get("Session-Id") != mapped {
			t.Fatalf("seed=%d i=%d double mapping", seed, i)
		}
	}
	t.Logf("seed=%d cases=2000 distinct_identity_outputs=%d observed_collisions=0", seed, len(seen))
}

func TestCodexIdentityRejectsAmbiguousMetadata(t *testing.T) {
	for name, raw := range map[string]string{
		"outer_duplicate":          `{"client_metadata":{},"client_metadata":{"session_id":"secret"}}`,
		"escaped_outer_duplicate":  `{"client_metadata":{},"client_\u006detadata":{"session_id":"secret"}}`,
		"nested_duplicate":         `{"client_metadata":{"session_id":"a","session_id":"b"}}`,
		"escaped_nested_duplicate": `{"client_metadata":{"session_id":"a","session_\u0069d":"b"}}`,
		"metadata_array":           `{"client_metadata":[]}`, "metadata_number": `{"client_metadata":1}`, "metadata_bool": `{"client_metadata":true}`, "metadata_string": `{"client_metadata":"x"}`,
		"id_array": `{"client_metadata":{"session_id":[]}}`, "id_number": `{"client_metadata":{"session_id":1}}`, "id_bool": `{"client_metadata":{"session_id":false}}`, "id_object": `{"client_metadata":{"session_id":{}}}`,
		"bad_embedded":               `{"client_metadata":{"x-codex-turn-metadata":"{"}}`,
		"embedded_array":             `{"client_metadata":{"x-codex-turn-metadata":"[]"}}`,
		"embedded_duplicate":         `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"a\",\"session_id\":\"b\"}"}}`,
		"embedded_escaped_duplicate": `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"a\",\"session_\\u0069d\":\"b\"}"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			d := ojson.NewDocString(raw)
			snapshot, err := PrepareCodexIdentity(context.Background(), identityTestConfig(), identityTestAuth(), false, nil, []byte(raw), d)
			if strings.HasPrefix(name, "embedded_") && strings.Contains(name, "duplicate") {
				turn := d.Get("client_metadata.x-codex-turn-metadata").String()
				if err != nil || ojson.Get(turn, "session_id").String() != "a-2fa3998b9ba17566" || codexIdentityCheckTurnJSONKeys(turn) != nil {
					t.Fatalf("embedded identity was not reduced to the first mapped value: %s / %v", turn, err)
				}
				return
			}
			if !strings.Contains(name, "duplicate") {
				if err != nil || snapshot == nil || !strings.HasPrefix(name, "id_") && d.String() != raw {
					t.Fatalf("reference preserves non-object or invalid-turn input: %s / %v", d.String(), err)
				}
				if strings.HasPrefix(name, "id_") {
					want := map[string]string{"id_array": "[]-c692c32f417dbeec", "id_number": "1-11b590fc72490000", "id_bool": "false-a2a03137ba12ea71", "id_object": "{}-d4d5d9d70d1482cc"}[name]
					if d.Get("client_metadata.session_id").String() != want {
						t.Fatalf("body-only type was not scoped: %s", d.String())
					}
					_, withHeader := identityTestPrepare(t, raw, http.Header{"Session-Id": {"a"}})
					got := withHeader.Get("client_metadata.session_id")
					if !got.Exists() || got.Type != ojson.String || got.String() != "a-2fa3998b9ba17566" {
						t.Fatalf("existing non-string identity was not replaced from its header source: %s", withHeader.String())
					}
				}
				return
			}
			if err == nil {
				t.Fatal("duplicate identity accepted")
			}
			var e interface {
				StatusCode() int
				IsRequestScoped() bool
			}
			if candidate, ok := err.(interface {
				StatusCode() int
				IsRequestScoped() bool
			}); ok {
				e = candidate
			}
			if e == nil || e.StatusCode() != 400 || !e.IsRequestScoped() {
				t.Fatalf("wrong rejection class: %v", err)
			}
			if d.String() != raw {
				t.Fatal("rejection mutated business payload")
			}
		})
	}
}

func TestCodexIdentityFinalDocOuterDuplicate(t *testing.T) {
	raw := `{"client_metadata":{},"client_metadata":{"session_id":"secret"}}`
	d := ojson.NewDocString(raw)
	snapshot, err := PrepareCodexIdentity(context.Background(), identityTestConfig(), identityTestAuth(), false, nil, []byte(`{}`), d)
	if err != nil {
		t.Fatal(err)
	}
	// Validate after the only final serialization, before any transport send.
	final := d.Bytes()
	if err = CheckCodexIdentityFinal(snapshot, final); err == nil {
		t.Fatal("built-in final doc contains duplicate identity container but final pipeline accepted it")
	}
}

func TestCodexIdentityPreservesOptionalAndBusinessFields(t *testing.T) {
	for _, raw := range []string{`{"input":"keep"}`, `{"client_metadata":null}`, `{"client_metadata":{}}`, `{"client_metadata":{"session_id":null,"thread_id":"","x-codex-turn-metadata":null}}`, `{"client_metadata":{"session_id":" ","x-codex-turn-metadata":""}}`} {
		_, d := identityTestPrepare(t, raw, nil)
		if d.String() != raw {
			t.Fatalf("optional identity created or changed: got %s want %s", d.String(), raw)
		}
	}
	raw := `{"input":[{"role":"user","content":"private message"}],"tools":[{"type":"function","name":"fn","parameters":{"session_id":"tool-data"}}],"prompt_cache_key":"explicit-cache","client_metadata":{"session_id":"opaque","turn_id":"client-turn","turn_started_at_unix_ms":123,"unknown":{"session_id":"keep"},"x-codex-turn-metadata":"{\"session_id\":\"opaque\",\"turn_id\":\"old-turn\",\"turn_started_at_unix_ms\":123,\"unknown\":true}"}}`
	_, d := identityTestPrepare(t, raw, nil)
	for _, path := range []string{"input", "tools", "prompt_cache_key", "client_metadata.turn_id", "client_metadata.turn_started_at_unix_ms", "client_metadata.unknown"} {
		if d.Get(path).Raw != ojson.Get(raw, path).Raw {
			t.Fatalf("non-target %s changed", path)
		}
	}
	turn := ojson.Parse(d.Get("client_metadata.x-codex-turn-metadata").String())
	if turn.Get("session_id").String() != "opaque-9fc383a9b105f8d5" || turn.Get("turn_id").String() != "old-turn" || turn.Get("turn_started_at_unix_ms").Int() != 123 || !turn.Get("unknown").Bool() {
		t.Fatal("embedded projection damaged turn/business metadata")
	}
}

func TestCodexIdentityHeaderConflictAndOverrides(t *testing.T) {
	for name, h := range map[string]http.Header{"duplicate_values": {"Session-Id": []string{"a", "b"}}, "case_duplicate": {"Session-Id": []string{"a"}, "session-id": []string{"b"}}, "body_conflict": {"Session-Id": []string{"b"}}, "bad_turn": {"X-Codex-Turn-Metadata": []string{"{"}}} {
		t.Run(name, func(t *testing.T) {
			raw := `{"client_metadata":{"session_id":"a"}}`
			before := h.Clone()
			snapshot, doc := identityTestPrepare(t, raw, h)
			want := "a-2fa3998b9ba17566"
			if name == "body_conflict" {
				want = "b-258d78c50ef883d0"

			}
			if got := doc.Get("client_metadata.session_id"); !got.Exists() || got.String() != want {
				t.Fatalf("reference header precedence = %s, want %q", got.Raw, want)
			}
			request := (&http.Request{Header: h.Clone()}).WithContext(WithCodexIdentity(context.Background(), snapshot))
			ApplyCodexIdentityHeaders(request, identityTestAuth(), h, "", doc.Bytes())
			if name == "bad_turn" {
				if request.Header.Get("X-Codex-Turn-Metadata") != "{" {
					t.Fatal("invalid turn header was discarded or repaired")
				}
			} else if request.Header.Get("Session-Id") != want || len(request.Header.Values("Session-Id")) != 1 {
				t.Fatal("reference source precedence did not normalize emitted header values")
			}
			if !reflect.DeepEqual(h, before) {
				t.Fatal("projection mutated original headers")
			}
		})
	}
	headers := http.Header{"Session-Id": []string{"a"}, "Thread-Id": []string{"thread"}, "X-Codex-Installation-Id": []string{"install"}, "User-Agent": []string{"unchanged"}}
	raw := `{"client_metadata":{"session_id":"a","thread_id":"thread","x-codex-installation-id":"install"},"prompt_cache_key":"cache"}`
	s, d := identityTestPrepare(t, raw, headers)
	if err := d.Set("client_metadata.session_id", "user-rule"); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete("client_metadata.thread_id"); err != nil {
		t.Fatal(err)
	}
	finalized := d.String()
	a := identityTestAuth()
	a.Attributes["header:Session-Id"] = "operator-session"
	req, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), s), http.MethodPost, "http://example.invalid", nil)
	req.Header = headers.Clone()
	req.Header.Set("Session-Id", "operator-session")
	ApplyCodexIdentityHeaders(req, a, headers, "", d.Bytes())
	if req.Header.Get("Session-Id") != "operator-session" || req.Header.Get("User-Agent") != "unchanged" {
		t.Fatal("explicit operator or business header changed")
	}
	if d.String() != finalized || d.Get("client_metadata.thread_id").Exists() {
		t.Fatal("header final check changed/resurrected user-finalized body")
	}
	req.Header.Set("Session-Id", "late-retry-value")
	ApplyCodexIdentityHeaders(req, a, headers, "", d.Bytes())
	if req.Header.Get("Session-Id") != "operator-session" {
		t.Fatal("retry failed to restore prepared operator value")
	}

}

func BenchmarkCodexIdentityOff(b *testing.B) {
	c := &config.Config{}
	a := identityTestAuth()
	raw := []byte(`{"client_metadata":{"session_id":"opaque"}}`)
	d := ojson.NewDoc(raw)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := PrepareCodexIdentity(ctx, c, a, false, nil, raw, d)
		if err != nil || s != nil {
			b.Fatal("off preparation changed")
		}
	}
}
func BenchmarkCodexIdentityPrepare(b *testing.B) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		b.Run(string(mode), func(b *testing.B) {
			c := identityTestConfig()
			c.Codex.IdentityConvergence.Mode = mode
			a := identityTestAuth()
			raw := []byte(`{"client_metadata":{"session_id":"019b2000-1234-7abc-8def-0123456789ab","thread_id":"019b2000-1234-7abc-8def-0123456789ab","x-codex-window-id":"019b2000-1234-7abc-8def-0123456789ab:0","turn_id":"old","turn_started_at_unix_ms":1}}`)
			headers := http.Header{"Session-Id": {"019b2000-1234-7abc-8def-0123456789ab"}}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s, err := PrepareCodexIdentity(ctx, c, a, false, headers, raw, ojson.NewDoc(raw))
				if err != nil || (s == nil) != (mode == config.CodexConvergenceOff) {
					b.Fatal("identity preparation failed")
				}
			}
		})
	}
}

func TestCodexIdentityModelOverridePrecedence(t *testing.T) {
	const client = "codex-identity-override-unit-client"
	const model = "codex-identity-override-unit-model"
	r := registry.GetGlobalRegistry()
	r.RegisterClient(client, "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"session-id": "model-session", "Thread-Id": "model-thread"}}}})
	defer r.UnregisterClient(client)
	if len(registry.ModelOverrideHeaders(model)) != 2 {
		t.Fatal("model override fixture did not register")
	}
	original := http.Header{"Session-Id": []string{"client-session"}, "Thread-Id": []string{"client-thread"}}
	s, d := identityTestPrepare(t, `{"client_metadata":{"session_id":"client-session","thread_id":"client-thread"}}`, original)
	req, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), s), http.MethodPost, "http://example.invalid", nil)
	req.Header.Set("Session-Id", "model-session")
	req.Header.Set("Thread-Id", "model-thread")
	ApplyCodexIdentityHeaders(req, identityTestAuth(), original, model, d.Bytes())
	if req.Header.Get("Session-Id") != "model-session" || req.Header.Get("Thread-Id") != "model-thread" {
		t.Fatal("model operator identity overrides lost priority")
	}
}

func TestCodexIdentityUserPayloadFinalBarrier(t *testing.T) {
	for _, removeWhole := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove_whole_%t", removeWhole), func(t *testing.T) {
			raw := []byte(`{"model":"test","client_metadata":{"session_id":"original","thread_id":"thread","x-codex-turn-metadata":"{\"session_id\":\"original\",\"thread_id\":\"thread\"}"},"prompt_cache_key":"cache"}`)
			cfg := identityTestConfig()
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata.session_id": "configured-user"}}}
			filters := []string{"client_metadata.thread_id", "client_metadata.x-codex-turn-metadata", "prompt_cache_key"}
			if removeWhole {
				filters = append(filters, "client_metadata")
			}
			cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: filters}}
			headers := http.Header{"Session-Id": []string{"original"}, "Thread-Id": []string{"thread"}}
			finalizer := NewPayloadFinalizer(cfg, "codex", "test", "openai-response", "", raw, cliproxyexecutor.Request{Model: "test", Payload: raw}, cliproxyexecutor.Options{Headers: headers})
			d := ojson.NewDoc(raw)
			s, err := PrepareCodexIdentity(context.Background(), cfg, identityTestAuth(), false, headers, raw, d)
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithCodexIdentity(WithPayloadFinalizer(context.Background(), finalizer), s)
			FinalizePayloadDoc(ctx, d)
			if d.Get("client_metadata.thread_id").Exists() || d.Get("client_metadata.x-codex-turn-metadata").Exists() || d.Get("prompt_cache_key").Exists() {
				t.Fatal("payload filters did not remove configured fields")
			}
			if removeWhole {
				if d.Get("client_metadata").Exists() {
					t.Fatal("entire metadata restored")
				}
			} else if d.Get("client_metadata.session_id").String() != "configured-user" {
				t.Fatal("user override lost")
			}
			final := d.Bytes()
			before := string(final)
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.invalid", nil)
			req.Header = headers.Clone()
			ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", final)
			ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", final)
			if string(final) != before || d.String() != before {
				t.Fatal("header/encoding retry mutated finalized business body")
			}
		})
	}
}

func TestCodexIdentityNonIdempotentFinalizerNotRepeatedByHeaders(t *testing.T) {
	raw := []byte(`{"client_metadata":{"session_id":"original"},"counter":0}`)
	d := ojson.NewDoc(raw)
	h := http.Header{"Session-Id": []string{"original"}}
	calls := 0
	finalizer := PayloadFinalizer(func(raw []byte) []byte {
		calls++
		doc := ojson.NewDoc(raw)
		if err := doc.Set("counter", doc.Get("counter").Int()+1); err != nil {
			t.Fatal(err)
		}
		return doc.Bytes()
	})
	s, err := PrepareCodexIdentity(context.Background(), identityTestConfig(), identityTestAuth(), false, h, raw, d)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithCodexIdentity(WithPayloadFinalizer(context.Background(), finalizer), s)
	FinalizePayloadDoc(ctx, d)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.invalid", nil)
	req.Header = h.Clone()
	for i := 0; i < 5; i++ {
		ApplyCodexIdentityHeaders(req, identityTestAuth(), h, "", d.Bytes())
	}
	if calls != 1 || d.Get("counter").Int() != 1 {
		t.Fatalf("final rules executed %d times", calls)
	}
}

func TestCodexIdentityWhitespaceEmbeddedPreserved(t *testing.T) {
	raw := `{"client_metadata":{"x-codex-turn-metadata":"   "}}`
	_, d := identityTestPrepare(t, raw, nil)
	if d.String() != raw {
		t.Fatal("blank embedded turn metadata was rewritten")
	}
}

func TestCodexIdentityFinalCheckRejectsRawOverrideDuplicates(t *testing.T) {
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	for name, raw := range map[string]string{
		"outer":          `{"client_metadata":{},"client_metadata":{"session_id":"hidden"}}`,
		"escaped_outer":  `{"client_metadata":{},"client_\u006detadata":{}}`,
		"nested":         `{"client_metadata":{"session_id":"visible","session_id":"hidden"}}`,
		"escaped_nested": `{"client_metadata":{"session_id":"visible","session_\u0069d":"hidden"}}`,
		"embedded":       `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"a\",\"session_id\":\"b\"}"}}`,
		"unknown_outer":  `{"other":1,"other":2}`,
		"unknown_nested": `{"client_metadata":{"unknown":1,"unknown":2}}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := []byte(raw)
			if err := CheckCodexIdentityFinal(snapshot, body); err == nil {
				t.Fatal("ambiguous raw user override accepted")
			}
			if string(body) != raw {
				t.Fatal("final validation mutated body")
			}
			if err := CheckCodexIdentityFinal(nil, body); err != nil {
				t.Fatal("off final check changed baseline")
			}
		})
	}
	for _, raw := range []string{`{}`, `{"client_metadata":null}`, `{"client_metadata":{"session_id":"operator"}}`, `{"other":1,"nested":{"other":2}}`} {
		if err := CheckCodexIdentityFinal(snapshot, []byte(raw)); err != nil {
			t.Fatalf("non-conflicting final payload rejected: %v", err)
		}
	}
}

func TestCodexIdentityBindingAndConcurrentSnapshot(t *testing.T) {
	headers := http.Header{"Session-Id": []string{"session"}, "Thread-Id": []string{"thread"}, "X-Codex-Installation-Id": []string{"installation"}}
	snapshot, d := identityTestPrepare(t, `{"client_metadata":{"session_id":"session","thread_id":"thread"}}`, headers)
	binding := snapshot.ConnectionBinding(headers)
	for _, field := range []string{"Session-Id", "Thread-Id", "X-Codex-Installation-Id"} {
		changed := headers.Clone()
		changed.Set(field, "different")
		if snapshot.ConnectionBinding(changed) == binding {
			t.Fatalf("connection failed to distinguish %s", field)
		}
	}
	clone := headers.Clone()
	if snapshot.ConnectionBinding(clone) != binding {
		t.Fatal("binding depends on header map identity")
	}
	changed := *snapshot
	changed.subject = []string{"account", "other", "user", "user-A"}
	if changed.ConnectionBinding(headers) == binding {
		t.Fatal("same Auth.ID replacement subject not isolated")
	}
	body := d.Bytes()
	beforeValues := make(map[string]string, len(snapshot.values))
	for k, v := range snapshot.values {
		beforeValues[k] = v
	}
	beforeHeaders := headers.Clone()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				req, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), snapshot), http.MethodPost, "http://example.invalid", nil)
				req.Header = headers.Clone()
				ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", body)
				if req.Header.Get("Session-Id") != beforeValues["session"] {
					t.Error("shared immutable snapshot produced inconsistent header")
				}
				if err := CheckCodexIdentityFinal(snapshot, body); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if !reflect.DeepEqual(snapshot.values, beforeValues) || !reflect.DeepEqual(headers, beforeHeaders) {
		t.Fatal("header adapter mutated shared snapshot or original input")
	}
}

func TestCodexIdentityTokenUserDiagnosticUsesNormalizedValues(t *testing.T) {
	a := identityTestAuth()
	a.Metadata["access_token"] = identityTestJWT("account-A", " user-A ")
	a.Metadata["id_token"] = identityTestJWT("account-A", "user-A")
	subject, reason := codexIdentitySubject(a)
	if !reflect.DeepEqual(subject, []string{"account", "account-A", "user", "user-A"}) || reason != "account_user" {
		t.Fatalf("equal normalized token users wrongly diagnosed: subject=%v reason=%s", subject, reason)
	}
}

func TestCodexIdentityHeaderAliasesAndInstallationStability(t *testing.T) {
	headers := http.Header{"Session-Id": []string{"preferred", "preferred"}, "Session_id": []string{"secondary"}, "X-Codex-Installation-Id": []string{"installation-one"}}
	s, d := identityTestPrepare(t, `{"client_metadata":{"session_id":"preferred","x-codex-installation-id":"installation-two"}}`, headers)
	req, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), s), http.MethodPost, "http://example.invalid", nil)
	req.Header = headers.Clone()
	ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", d.Bytes())
	if req.Header.Get("Session-Id") != req.Header.Get("Session_id") || len(req.Header.Values("Session-Id")) != 1 {
		t.Fatal("hyphen session precedence or duplicate normalization failed")
	}
	if req.Header.Get("X-Codex-Installation-Id") != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" || d.Get("client_metadata.x-codex-installation-id").String() != req.Header.Get("X-Codex-Installation-Id") {
		t.Fatal("installation depends on raw client installation")
	}
	missing, doc := identityTestPrepare(t, `{"client_metadata":{"session_id":"body-only"}}`, nil)
	emptyReq, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), missing), http.MethodPost, "http://example.invalid", nil)
	ApplyCodexIdentityHeaders(emptyReq, identityTestAuth(), nil, "", doc.Bytes())
	if len(emptyReq.Header) != 0 || doc.Get("client_metadata.session_id").String() != "body-only-34ba06d4d7f0732e" {
		t.Fatal("device created optional headers absent from outbound request")
	}
}

func TestCodexIdentityMissingOrConflictingSubjectSkipsUnchanged(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict_%t", conflict), func(t *testing.T) {
			a := identityTestAuth()
			if conflict {
				a.Metadata["access_token"] = identityTestJWT("different-account", "user-A")
			} else {
				a.ID = ""
				delete(a.Metadata, "account_id")
			}
			raw := `{"client_metadata":{"session_id":"unchanged"}}`
			d := ojson.NewDocString(raw)
			headers := http.Header{"Session-Id": []string{"unchanged"}}
			snapshot, err := PrepareCodexIdentity(context.Background(), identityTestConfig(), a, false, headers, []byte(raw), d)
			if err != nil || headers.Get("Session-Id") != "unchanged" {
				t.Fatalf("preparation changed source or failed: %v", err)
			}
			if conflict {
				if snapshot == nil || snapshot.values["installation"] != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" || d.Get("client_metadata.session_id").String() != "unchanged-b24f6bbb551c4ebf" {
					t.Fatal("wire identity did not retain the reference metadata subject")
				}
				internal, reason := codexIdentitySubject(a)
				if len(internal) != 0 || reason != "subject_conflict" {
					t.Fatal("wire metadata choice weakened internal subject-conflict protection")
				}
			} else if snapshot == nil || !snapshot.validationOnly || len(snapshot.values) != 0 || d.String() != raw {
				t.Fatal("missing subject must leave wire input unchanged")
			}
		})
	}
}

func TestCodexIdentityUUIDVariantsAndOpaqueWindows(t *testing.T) {
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	for _, raw := range []string{"12345678-1234-4234-0234-123456789abc", "12345678-1234-4234-c234-123456789abc", "12345678-1234-4234-e234-123456789abc"} {
		original, err := uuid.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		mapped, err := uuid.Parse(snapshot.mapID(raw))
		if err != nil {
			t.Fatal(err)
		}
		if mapped.Version() != original.Version() || mapped[8]&0xc0 != original[8]&0xc0 {
			t.Fatalf("reference UUID version/high-two variant bits not retained for %s", raw)
		}
	}
	for _, raw := range []string{"12345678-1234-4234-8234-123456789abc:", "12345678-1234-4234-8234-123456789abc:-1", "12345678-1234-4234-8234-123456789abc:x", "opaque:0"} {
		got := snapshot.mapID(raw)
		suffix, errSuffix := hex.DecodeString(strings.TrimPrefix(got, raw+"-"))
		if !strings.HasPrefix(got, raw+"-") || errSuffix != nil || len(suffix) != 8 {
			t.Fatalf("invalid window %q not treated as opaque: %s", raw, got)
		}
	}
	// Internal ownership digests still use length-prefix encoding and purpose separation.
	if codexIdentityDigest([]string{"ab", "c"}, "purpose", "value") == codexIdentityDigest([]string{"a", "bc"}, "purpose", "value") {
		t.Fatal("subject segment boundaries collapsed")
	}
	if codexIdentityDigest([]string{"account", "a"}, "installation", "") == codexIdentityDigest([]string{"account", "a"}, "client-opaque", "") {
		t.Fatal("derivation purposes not separated")
	}
}

func TestCodexIdentityWindowSourceNormalization(t *testing.T) {
	const canonical = "019ad750-1234-7abc-8def-0123456789ab"
	for _, form := range []string{strings.ToUpper(canonical), "{" + canonical + "}", "urn:uuid:" + canonical} {
		t.Run(form, func(t *testing.T) {
			raw := `{"client_metadata":{"thread_id":"` + canonical + `","x-codex-window-id":"` + canonical + `:0001"}}`
			headers := http.Header{"Thread-Id": []string{form}, "X-Codex-Window-Id": []string{form + ":0001"}}
			snapshot, doc := identityTestPrepare(t, raw, headers)
			request, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), snapshot), http.MethodPost, "http://example.invalid", nil)
			request.Header = headers.Clone()
			ApplyCodexIdentityHeaders(request, identityTestAuth(), headers, "", doc.Bytes())
			window := doc.Get("client_metadata.x-codex-window-id").String()
			if window != doc.Get("client_metadata.thread_id").String()+":0001" || request.Header.Get("X-Codex-Window-Id") != window {
				t.Fatal("equivalent UUID spellings lost the window relation or counter")
			}
		})
	}
	// The source header wins a body counter conflict, keeping its own literal counter.
	raw := `{"client_metadata":{"x-codex-window-id":"` + canonical + `:0001"}}`
	_, doc := identityTestPrepare(t, raw, http.Header{"X-Codex-Window-Id": {canonical + ":1"}})
	if doc.Get("client_metadata.x-codex-window-id").String() != "019ad750-1234-7ae6-970d-5775e25e78e6:1" {
		t.Fatal("source header counter did not take precedence over the body")
	}
}

func TestCodexIdentityAccountOnlyHistoryPrecision(t *testing.T) {
	first := identityTestAuth()
	delete(first.Metadata, "chatgpt_user_id")
	second := first.Clone()
	second.ID = "other-file.json"
	firstContext := WithCodexIdentityOwner(context.Background(), identityTestConfig(), first, false)
	secondContext := WithCodexIdentityOwner(context.Background(), identityTestConfig(), second, false)
	if CodexIdentityOwnedSession(firstContext, "same-session") == CodexIdentityOwnedSession(secondContext, "same-session") {
		t.Fatal("workspace-only identity shared history between unknown users")
	}
	if !reflect.DeepEqual(firstContext.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState).subject, secondContext.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState).subject) {
		t.Fatal("history precision changed the outbound workspace subject")
	}
	first.ID = ""
	missingID := WithCodexIdentityOwner(context.Background(), identityTestConfig(), first, false)
	state := missingID.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
	if CodexIdentityOwnedSession(missingID, "same-session") != "" || len(state.historySubject) != 0 || len(state.subject) == 0 {
		t.Fatal("workspace without stable credential ID must disable history while retaining its outbound subject")
	}
}

func TestCodexIdentityLiveCredentialBinding(t *testing.T) {
	captured := identityTestAuth()
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	for _, tt := range []struct {
		name string
		edit func(*coreauth.Auth)
		want bool
	}{
		{name: "unchanged", want: true},
		{name: "token_rotation", edit: func(a *coreauth.Auth) { a.Metadata["access_token"] = "rotated-token" }, want: true},
		{name: "same_claims_new_token", edit: func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-A", "user-A") }, want: true},
		{name: "scheduling_changed", edit: func(a *coreauth.Auth) {
			a.Metadata["client_id"] = "other-client"
			a.Metadata["priority"] = 4
			a.Metadata["weight"] = 2
		}, want: true},
		{name: "override_same_mode", edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = " DEVICE " }, want: true},
		{name: "override_inherits", edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = nil }, want: true},
		{name: "account_replaced", edit: func(a *coreauth.Auth) { a.Metadata["account_id"] = "account-B" }},
		{name: "user_replaced", edit: func(a *coreauth.Auth) { a.Metadata["chatgpt_user_id"] = "user-B" }},
		{name: "token_subject_replaced", edit: func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-A", "user-B") }},
		{name: "token_account_conflict", edit: func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-B", "user-A") }},
		{name: "subject_resolution_changed", edit: func(a *coreauth.Auth) { delete(a.Metadata, "account_id") }},
		{name: "override_off", edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }},
		{name: "invalid_override", edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = false }},
		{name: "disabled_flag", edit: func(a *coreauth.Auth) { a.Disabled = true }},
		{name: "disabled_status", edit: func(a *coreauth.Auth) { a.Status = coreauth.StatusDisabled }},
		{name: "changed_to_api_key", edit: func(a *coreauth.Auth) { a.Attributes[coreauth.AttributeAuthKind] = coreauth.AuthKindAPIKey }},
		{name: "changed_to_siwc", edit: func(a *coreauth.Auth) { a.Metadata["use_siwc"] = true }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			current := captured.Clone()
			if tt.edit != nil {
				tt.edit(current)
			}
			before := current.Clone()
			lookups := 0
			ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(id string) (*coreauth.Auth, bool) {
				lookups++
				if id != captured.ID {
					t.Fatalf("lookup uses %q, want captured credential ID", id)
				}
				return current, true
			})
			if got := MatchesLiveCodexIdentity(ctx, identityTestConfig(), captured, nil, snapshot); got != tt.want {
				t.Fatalf("live binding match=%t, want %t", got, tt.want)
			}
			if lookups != 1 || !reflect.DeepEqual(before, current) || !reflect.DeepEqual(captured, identityTestAuth()) {
				t.Fatal("live binding did not perform one read-only credential lookup")
			}
		})
	}
	for _, found := range []bool{false, true} {
		ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(string) (*coreauth.Auth, bool) { return nil, found })
		if MatchesLiveCodexIdentity(ctx, identityTestConfig(), captured, nil, snapshot) {
			t.Fatalf("nil/removed live credential matched; found=%t", found)
		}
	}
	if !MatchesLiveCodexIdentity(context.Background(), identityTestConfig(), captured, nil, snapshot) ||
		!MatchesLiveCodexIdentity(nil, identityTestConfig(), captured, nil, snapshot) {
		t.Fatal("an absent lookup must preserve the existing connection behavior")
	}
	if !MatchesLiveCodexIdentity(context.Background(), identityTestConfig(), nil, nil, nil) ||
		MatchesLiveCodexIdentity(context.Background(), identityTestConfig(), nil, nil, snapshot) {
		t.Fatal("nil captured auth binding is inconsistent")
	}
}

func TestCodexIdentityLiveCredentialActualRequestScope(t *testing.T) {
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	for _, tt := range []struct {
		name     string
		edit     func(*coreauth.Auth)
		cfg      *config.Config
		headers  http.Header
		codexCtx bool
		identity *CodexIdentitySnapshot
		want     bool
	}{
		{name: "off_stays_off", cfg: &config.Config{}, want: true},
		{name: "credential_enables_from_off", cfg: &config.Config{}, edit: func(a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "device" }},
		{name: "enabled_requires_snapshot", cfg: identityTestConfig()},
		{name: "api_key_excluded", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Attributes["api_key"] = "local-key" }, want: true},
		{name: "siwc_excluded", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata["use_siwc"] = true }, want: true},
		{name: "siwc_codex_header_uses_oauth", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata["use_siwc"] = true }, headers: http.Header{"User-Agent": []string{"codex_cli_rs/test"}}, identity: snapshot, want: true},
		{name: "siwc_codex_context_uses_oauth", cfg: identityTestConfig(), edit: func(a *coreauth.Auth) { a.Metadata["use_siwc"] = true }, codexCtx: true, identity: snapshot, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			auth := identityTestAuth()
			if tt.edit != nil {
				tt.edit(auth)
			}
			ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(string) (*coreauth.Auth, bool) { return auth.Clone(), true })
			ctx = coreauth.WithCodexClientRequest(ctx, tt.codexCtx)
			if got := MatchesLiveCodexIdentity(ctx, tt.cfg, auth, tt.headers, tt.identity); got != tt.want {
				t.Fatalf("actual-request scope match=%t, want %t", got, tt.want)
			}
		})
	}
}

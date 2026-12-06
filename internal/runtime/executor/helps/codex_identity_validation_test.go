package helps

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func assertIdentityValidationRejection(t *testing.T, err error, reason string) {
	t.Helper()
	var scoped interface {
		StatusCode() int
		IsRequestScoped() bool
	}
	if !errors.As(err, &scoped) || scoped.StatusCode() != http.StatusBadRequest || !scoped.IsRequestScoped() || !strings.Contains(err.Error(), reason) {
		t.Fatalf("expected request-scoped 400 %q, got %v", reason, err)
	}
}

func TestCodexIdentitySubjectSeparatorEncodedIsolation(t *testing.T) {
	// Values are independently computed from the versioned length encoding.
	for _, tc := range []struct {
		name, account, user, authID, installation string
	}{
		{"ambiguous_account", "a\x1fb", "c", "fixture", "70a86f55-5f51-4a31-8ca7-1745b432f72d"},
		{"ambiguous_user", "a", "b\x1fc", "fixture", "d51060d9-18af-43e3-9dfd-f21bda53bc6f"},
		{"account_only", "a\x1fb", "", "fixture", "75f771fa-6130-4d3c-a2da-b9792a4673e4"},
		{"credential_fallback", "", "", "a\x1fb", "481b6aa7-032c-43ee-9e0a-f6a0f2834f9b"},
		{"leading_separator", "\x1faccount", "user", "fixture", "d4dbfd2f-30dd-406e-93a8-b12cfcd288af"},
		{"trailing_separator", "account", "user\x1f", "fixture", "a4458545-f50a-4c52-b3b0-8fc041fbd409"},
	} {
		for _, websocket := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/websocket=%t", tc.name, websocket), func(t *testing.T) {
				auth := &coreauth.Auth{ID: tc.authID, Provider: "codex", Metadata: map[string]any{"account_id": tc.account, "chatgpt_user_id": tc.user}}
				before := auth.Clone()
				raw := []byte(`{"input":"preserved","client_metadata":{"session_id":"original"}}`)
				doc := ojson.NewDoc(raw)
				prepare := PrepareCodexIdentity
				if websocket {
					prepare = PrepareCodexWebsocketIdentity
				}
				snapshot, errPrepare := prepare(t.Context(), identityTestConfig(), auth, false, nil, raw, doc)
				if errPrepare != nil || snapshot == nil || snapshot.values["installation"] != tc.installation || !reflect.DeepEqual(auth, before) {
					t.Fatalf("encoded subject changed or mutated auth: snapshot=%#v err=%v", snapshot, errPrepare)
				}
				auth.Metadata["access_token"], auth.Metadata["client_id"] = "rotated", "another-client"
				auth.Metadata["priority"], auth.Metadata["weight"] = 9, 7
				again, errAgain := prepare(t.Context(), identityTestConfig(), auth, false, nil, raw, ojson.NewDoc(raw))
				if errAgain != nil || again.values["installation"] != tc.installation {
					t.Fatalf("encoded subject depends on token or scheduling metadata: %v", errAgain)
				}
				owner := WithCodexIdentityOwner(t.Context(), identityTestConfig(), auth, false)
				if CodexIdentityOwnedSession(owner, "original-session") == "" {
					t.Fatal("unambiguous internal owner was unnecessarily disabled")
				}
			})
		}
	}
}

func TestCodexIdentitySubjectSeparatorValidVectorsUnchanged(t *testing.T) {
	// These are independently recomputed vectors from the preserved B07 report.
	for _, tc := range []struct{ name, account, user, installation string }{
		{"unicode", "账号", "用户", "d528fbd7-3cc6-4adf-8a55-67905e5f5475"},
		{"trim", " 账号 ", " 用户 ", "d528fbd7-3cc6-4adf-8a55-67905e5f5475"},
		{"case_upper", "Account", "User", "9fef4546-f542-4a69-a5ab-67b7f236dd2a"},
		{"case_lower", "account", "user", "7c3a1f55-a191-413d-b204-7b97191be73e"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := &coreauth.Auth{ID: "unused\x1fid", Provider: "codex", Metadata: map[string]any{"account_id": tc.account, "chatgpt_user_id": tc.user}}
			snapshot, errPrepare := PrepareCodexIdentity(t.Context(), identityTestConfig(), auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
			if errPrepare != nil || snapshot == nil || snapshot.values["installation"] != tc.installation {
				t.Fatalf("valid subject vector changed: snapshot=%#v err=%v", snapshot, errPrepare)
			}
		})
	}
	for _, tc := range []struct{ accountKey, userKey string }{{"accountId", "chatgptUserId"}, {"chatgpt_account_id", "chatgpt_user_id"}} {
		auth := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{tc.accountKey: "account", tc.userKey: "bad\x1fuser"}}
		snapshot, errPrepare := PrepareCodexIdentity(t.Context(), identityTestConfig(), auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
		canonical := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account", "chatgpt_user_id": "bad\x1fuser"}}
		other, errOther := PrepareCodexIdentity(t.Context(), identityTestConfig(), canonical, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
		if errPrepare != nil || errOther != nil || snapshot.values["installation"] != other.values["installation"] {
			t.Fatalf("metadata aliases changed encoded identity: %v / %v", errPrepare, errOther)
		}
	}
}

func TestCodexIdentityRequestObjectDuplicateKeysRejected(t *testing.T) {
	cases := map[string]string{
		"unknown_outer":          `{"unknown":1,"unknown":2}`,
		"unknown_escaped_outer":  `{"unknown":1,"unkn\u006fwn":2}`,
		"unknown_metadata":       `{"client_metadata":{"unknown":1,"unknown":2}}`,
		"nested_tool_parameters": `{"tools":[{"type":"function","parameters":{"properties":{"unknown":{"type":"string","type":"number"}}}}]}`,
		"array_object":           `{"input":[{"content":[{"text":"first","text":"second"}]}]}`,
		"empty_key":              `{"":1,"":2}`,
		"case_sensitive_control": `{"x":{"key":1,"key":2},"X":{"key":3}}`,
	}
	for name, raw := range cases {
		for _, websocket := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/websocket=%t", name, websocket), func(t *testing.T) {
				prepare := PrepareCodexIdentity
				if websocket {
					prepare = PrepareCodexWebsocketIdentity
				}
				doc := ojson.NewDocString(raw)
				snapshot, errPrepare := prepare(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, []byte(raw), doc)
				assertIdentityValidationRejection(t, errPrepare, "duplicate JSON key")
				if snapshot != nil || doc.String() != raw {
					t.Fatal("duplicate rejection generated an identity or changed the raw document")
				}
				clean, errClean := prepare(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
				if errClean != nil {
					t.Fatal(errClean)
				}
				assertIdentityValidationRejection(t, CheckCodexIdentityFinal(clean, []byte(raw)), "duplicate JSON key")
			})
		}
	}
}

func TestCodexIdentityJSONKeyValidationPreservesNonTargets(t *testing.T) {
	for _, raw := range []string{
		`{"key":1,"Key":2,"nested":{"key":3}}`,
		`{"input":[{"text":"{\"unknown\":1,\"unknown\":2}"}]}`,
		`{"input":[{"type":"function_call","arguments":"{\"unknown\":1,\"unknown\":2}"}]}`,
		`{"input":[{"x-codex-turn-metadata":"{\"unknown\":1,\"unknown\":2}"}]}`,
		`{"tools":[{"parameters":{"x-codex-turn-metadata":"{\"unknown\":1,\"unknown\":2}"}}]}`,
		`{"other":{"client_metadata":{"x-codex-turn-metadata":"{\"unknown\":1,\"unknown\":2}"}}}`,
		`{"client_metadata":{"x-codex-turn-metadata":"{invalid"}}`,
		`{"client_metadata":{"x-codex-turn-metadata":"null"}}`,
		`{"client_metadata":{"x-codex-turn-metadata":"[1,2,{\"value\":3}]"}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			doc := ojson.NewDocString(raw)
			snapshot, errPrepare := PrepareCodexIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, []byte(raw), doc)
			if errPrepare != nil || snapshot == nil || doc.String() != raw {
				t.Fatalf("unambiguous/non-protocol text changed: %s / %v", doc.String(), errPrepare)
			}
			if errFinal := CheckCodexIdentityFinal(snapshot, []byte(raw)); errFinal != nil {
				t.Fatal(errFinal)
			}
		})
	}
	if errKeys := codexIdentityCheckTurnJSONKeys(`{"client_metadata":{"x-codex-turn-metadata":"{\"unknown\":1,\"unknown\":2}"}}`); errKeys != nil {
		t.Fatalf("header turn payload reinterpreted a nested business string: %v", errKeys)
	}
}

func TestCodexIdentityValidationScopeAndMissingSubject(t *testing.T) {
	for _, scope := range []string{"off", "api_key", "siwc", "non_codex", "siwc_credential_oauth"} {
		t.Run(scope, func(t *testing.T) {
			cfg, auth := identityTestConfig(), identityTestAuth()
			auth.Metadata["account_id"] = "bad\x1faccount"
			switch scope {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "synthetic"}
			case "non_codex":
				auth.Provider = "openai"
			case "siwc_credential_oauth":
				auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic"}
			}
			raw := `{"unknown":1,"unknown":2}`
			doc := ojson.NewDocString(raw)
			snapshot, errPrepare := PrepareCodexIdentity(t.Context(), cfg, auth, scope == "siwc", nil, []byte(raw), doc)
			if scope == "siwc_credential_oauth" {
				assertIdentityValidationRejection(t, errPrepare, "duplicate JSON key")
				return
			}
			if errPrepare != nil || snapshot != nil || doc.String() != raw || CheckCodexIdentityFinal(snapshot, []byte(raw)) != nil {
				t.Fatalf("validation escaped actual OAuth scope: %v", errPrepare)
			}
		})
	}

	auth := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{}}
	raw := `{"client_metadata":{"session_id":"original"}}`
	doc := ojson.NewDocString(raw)
	headers := http.Header{"Session-Id": []string{"original"}}
	snapshot, errPrepare := PrepareCodexIdentity(t.Context(), identityTestConfig(), auth, false, headers, []byte(raw), doc)
	if errPrepare != nil || snapshot == nil || !snapshot.validationOnly || len(snapshot.values) != 0 || doc.String() != raw {
		t.Fatalf("missing subject should validate without projection: %#v / %v", snapshot, errPrepare)
	}
	request := (&http.Request{Header: headers.Clone()}).WithContext(WithCodexIdentity(context.Background(), snapshot))
	ApplyCodexIdentityHeaders(request, auth, headers, "", []byte(raw))
	if !reflect.DeepEqual(request.Header, headers) || snapshot.Binding() != "" || snapshot.ConnectionBinding(headers) != "" || snapshot.UsesReferenceProjection() {
		t.Fatal("validation-only snapshot changed headers or connection/cache identity")
	}
	assertIdentityValidationRejection(t, CheckCodexIdentityFinal(snapshot, []byte(`{"unknown":1,"unknown":2}`)), "duplicate JSON key")
}

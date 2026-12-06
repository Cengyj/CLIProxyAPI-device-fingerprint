package helps

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentityAllModesWireSubjectSources(t *testing.T) {
	// Constants are independently derived in the retained Python vectors. Claims
	// protect internal ownership, but do not replace reference wire metadata.
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, websocket := range []bool{false, true} {
			for _, tc := range []struct {
				name, installation string
				edit               func(*coreauth.Auth)
			}{
				{"canonical_metadata", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137", nil},
				{"metadata_aliases", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137", func(a *coreauth.Auth) {
					a.Metadata["accountId"], a.Metadata["chatgptUserId"] = a.Metadata["account_id"], a.Metadata["chatgpt_user_id"]
					delete(a.Metadata, "account_id")
					delete(a.Metadata, "chatgpt_user_id")
				}},
				{"canonical_before_aliases", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137", func(a *coreauth.Auth) {
					a.Metadata["accountId"], a.Metadata["chatgptUserId"] = "other-account", "other-user"
				}},
				{"changed_tokens_and_scheduling", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137", func(a *coreauth.Auth) {
					a.ID = "renamed.json"
					a.Metadata["access_token"], a.Metadata["refresh_token"] = "new-token", "new-refresh"
					a.Metadata["client_id"], a.Metadata["priority"], a.Metadata["weight"] = "new-client", 7, 11
				}},
				{"conflicting_claims_keep_wire_metadata", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137", func(a *coreauth.Auth) {
					a.Metadata["access_token"] = identityTestJWT("other-account", "other-user")
				}},
				{"claims_only_use_credential_fallback", "afdc06b4-9de6-4a6e-8aa2-87412174532f", func(a *coreauth.Auth) {
					delete(a.Metadata, "account_id")
					delete(a.Metadata, "chatgpt_user_id")
					a.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
				}},
				{"no_subject_skips_projection", "", func(a *coreauth.Auth) {
					a.ID, a.Metadata = "", map[string]any{}
				}},
			} {
				path := string(mode) + "/http/" + tc.name
				if websocket {
					path = string(mode) + "/websocket/" + tc.name
				}
				t.Run(path, func(t *testing.T) {
					cfg, auth := identityTestConfig(), identityTestAuth()
					cfg.Codex.IdentityConvergence.Mode = mode
					if tc.edit != nil {
						tc.edit(auth)
					}
					before := auth.Clone()
					original := `{"client_metadata":{"x-codex-installation-id":"client"}}`
					doc := ojson.NewDocString(original)
					headers := http.Header{"X-Codex-Installation-Id": {"client"}, "Chatgpt-Account-Id": {"untrusted-client-account"}}
					prepare := PrepareCodexIdentity
					if websocket {
						prepare = PrepareCodexWebsocketIdentity
					}
					snapshot, err := prepare(t.Context(), cfg, auth, false, headers, []byte(original), doc)
					if err != nil || snapshot == nil || !reflect.DeepEqual(auth, before) {
						t.Fatalf("subject preparation failed or mutated auth: %v", err)
					}
					if tc.installation == "" {
						if !snapshot.validationOnly || len(snapshot.values) != 0 || doc.String() != original {
							t.Fatal("missing subject created an outbound identity")
						}
						return
					}
					if snapshot.values["installation"] != tc.installation {
						t.Fatalf("unexpected installation: %s", snapshot.values["installation"])
					}
					if doc.Get("client_metadata.x-codex-installation-id").String() != tc.installation {
						t.Fatal("HTTP or websocket frame did not project its existing installation carrier")
					}
					request, errRequest := http.NewRequestWithContext(WithCodexIdentity(t.Context(), snapshot), http.MethodPost, "http://localhost", nil)
					if errRequest != nil {
						t.Fatal(errRequest)
					}
					ApplyCodexIdentityHeaders(request, auth, headers, "", doc.Bytes())
					if request.Header.Get("X-Codex-Installation-Id") != tc.installation {
						t.Fatal("header adapter did not use the selected subject")
					}
				})
			}
		}
	}
}

func TestCodexIdentityAliasHistoryOwnership(t *testing.T) {
	canonical := identityTestAuth()
	for _, tc := range []struct {
		name    string
		edit    func(*coreauth.Auth)
		same    bool
		reason  string
		subject []string
	}{
		{"equivalent_aliases", func(a *coreauth.Auth) {}, true, "account_user", []string{"account", "account-A", "user", "user-A"}},
		{"changed_account_alias", func(a *coreauth.Auth) { a.Metadata["accountId"] = "account-B" }, false, "account_user", []string{"account", "account-B", "user", "user-A"}},
		{"changed_user_alias", func(a *coreauth.Auth) { a.Metadata["chatgptUserId"] = "user-B" }, false, "account_user", []string{"account", "account-A", "user", "user-B"}},
		{"alias_claims_conflict", func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-B", "user-A") }, false, "subject_conflict", nil},
		{"alias_user_superseded", func(a *coreauth.Auth) {
			a.Metadata["chatgptUserId"] = "stale-user"
			a.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
		}, true, "metadata_user_superseded", []string{"account", "account-A", "user", "user-A"}},
		{"id_token_fallback", func(a *coreauth.Auth) {
			delete(a.Metadata, "accountId")
			delete(a.Metadata, "chatgptUserId")
			a.Metadata["id_token"] = identityTestJWT("account-A", "user-A")
		}, true, "account_user", []string{"account", "account-A", "user", "user-A"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := canonical.Clone()
			candidate.Metadata["accountId"], candidate.Metadata["chatgptUserId"] = " account-A ", " user-A "
			delete(candidate.Metadata, "account_id")
			delete(candidate.Metadata, "chatgpt_user_id")
			tc.edit(candidate)
			got, reason := codexIdentitySubject(candidate)
			if !reflect.DeepEqual(got, tc.subject) || reason != tc.reason {
				t.Fatalf("subject=%v reason=%q, want %v %q", got, reason, tc.subject, tc.reason)
			}
			for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
				cfg := identityTestConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				original := "original-client-session"
				before := CodexIdentityOwnedSession(WithCodexIdentityOwner(t.Context(), cfg, canonical, false), original)
				after := CodexIdentityOwnedSession(WithCodexIdentityOwner(t.Context(), cfg, candidate, false), original)
				if mode == config.CodexConvergenceOff {
					if before != original || after != original {
						t.Fatal("off changed the original reasoning session")
					}
				} else if (before == after) != tc.same {
					t.Fatalf("owner relation equal=%t, want %t; before=%q after=%q", before == after, tc.same, before, after)
				}
			}
		})
	}
}

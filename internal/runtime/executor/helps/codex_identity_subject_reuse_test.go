package helps

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentitySubjectOwnerSameObjectReentry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		initial    func(*coreauth.Auth)
		change     func(*coreauth.Auth)
		want       []string
		wantReason string
		sameOwner  bool
	}{
		{"unchanged", nil, func(*coreauth.Auth) {}, []string{"account", "account-A", "user", "user-A"}, "account_user", true},
		{"token_rotation_same_subject", nil, func(a *coreauth.Auth) {
			a.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
			a.Metadata["id_token"] = identityTestJWT("account-A", "user-A")
		}, []string{"account", "account-A", "user", "user-A"}, "account_user", true},
		{"metadata_account", nil, func(a *coreauth.Auth) { a.Metadata["account_id"] = "account-B" }, []string{"account", "account-B", "user", "user-A"}, "account_user", false},
		{"metadata_user", nil, func(a *coreauth.Auth) { a.Metadata["chatgpt_user_id"] = "user-B" }, []string{"account", "account-A", "user", "user-B"}, "account_user", false},
		{"access_user", nil, func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-A", "user-B") }, []string{"account", "account-A", "user", "user-B"}, "metadata_user_superseded", false},
		{"id_user", nil, func(a *coreauth.Auth) { a.Metadata["id_token"] = identityTestJWT("account-A", "user-B") }, []string{"account", "account-A", "user", "user-B"}, "metadata_user_superseded", false},
		{"access_account_conflict", nil, func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-B", "user-A") }, nil, "subject_conflict", false},
		{"id_account_conflict", nil, func(a *coreauth.Auth) { a.Metadata["id_token"] = identityTestJWT("account-B", "user-A") }, nil, "subject_conflict", false},
		{"alias_change", func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			a.Metadata["accountId"] = "account-A"
		}, func(a *coreauth.Auth) { a.Metadata["accountId"] = " account-B " }, []string{"account", "account-B", "user", "user-A"}, "account_user", false},
		{"alias_fallback", nil, func(a *coreauth.Auth) {
			a.Metadata["account_id"] = nil
			a.Metadata["accountId"] = 42
			a.Metadata["chatgpt_account_id"] = "account-B"
		}, []string{"account", "account-B", "user", "user-A"}, "account_user", false},
		{"canonical_alias_wins", nil, func(a *coreauth.Auth) {
			a.Metadata["accountId"] = "account-B"
			a.Metadata["chatgptUserId"] = "user-B"
		}, []string{"account", "account-A", "user", "user-A"}, "account_user", true},
		{"equivalent_aliases", nil, func(a *coreauth.Auth) {
			delete(a.Metadata, "account_id")
			delete(a.Metadata, "chatgpt_user_id")
			a.Metadata["accountId"], a.Metadata["chatgptUserId"] = " account-A ", " user-A "
		}, []string{"account", "account-A", "user", "user-A"}, "account_user", true},
		{"credential_fallback", func(a *coreauth.Auth) { a.Metadata = nil }, func(a *coreauth.Auth) { a.ID = "other.json" }, []string{"credential", "other.json"}, "credential_only", false},
		{"account_only_credential", func(a *coreauth.Auth) { delete(a.Metadata, "chatgpt_user_id") }, func(a *coreauth.Auth) { a.ID = "other.json" }, []string{"account", "account-A"}, "account_only", false},
		{"missing_subject", nil, func(a *coreauth.Auth) { a.ID, a.Metadata = "", nil }, nil, "missing_subject", false},
		{"missing_becomes_trusted", func(a *coreauth.Auth) { a.ID, a.Metadata = "", nil }, func(a *coreauth.Auth) {
			a.Metadata = map[string]any{"account_id": "account-B", "chatgpt_user_id": "user-B"}
		}, []string{"account", "account-B", "user", "user-B"}, "account_user", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, cfg := identityTestAuth(), identityTestConfig()
			if tc.initial != nil {
				tc.initial(auth)
			}
			first := WithCodexIdentityOwner(t.Context(), cfg, auth, false)
			firstState := first.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
			beforeSubject := append([]string(nil), firstState.subject...)
			beforeReason := firstState.reason
			beforeOwner := CodexIdentityOwnedSession(first, "client-session")
			tc.change(auth)
			beforeAuth := auth.Clone()
			next := WithCodexIdentityOwner(first, cfg, auth, false)
			state := next.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
			if !reflect.DeepEqual(state.subject, tc.want) || state.reason != tc.wantReason {
				t.Fatalf("reentry used stale subject: got=%v reason=%s, want=%v reason=%s", state.subject, state.reason, tc.want, tc.wantReason)
			}
			if same := CodexIdentityOwnedSession(next, "client-session") == beforeOwner; same != tc.sameOwner {
				t.Errorf("history owner retained=%t, want=%t", same, tc.sameOwner)
			}
			if !reflect.DeepEqual(firstState.subject, beforeSubject) || firstState.reason != beforeReason || CodexIdentityOwnedSession(first, "client-session") != beforeOwner {
				t.Error("reentry mutated an earlier attempt's immutable owner facts")
			}
			if !reflect.DeepEqual(auth, beforeAuth) {
				t.Error("subject preparation mutated credential inputs")
			}
		})
	}
}

func TestCodexIdentitySubjectOwnerReentryScope(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*config.Config, *coreauth.Auth)
		useSIWC bool
		device  bool
	}{
		{"global_off", func(c *config.Config, _ *coreauth.Auth) {
			c.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
		}, false, false},
		{"credential_off", func(_ *config.Config, a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = "off" }, false, false},
		{"credential_override", func(c *config.Config, a *coreauth.Auth) {
			c.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			a.Metadata[config.CodexConvergenceMetadataKey] = "device"
		}, false, true},
		{"null_inherits", func(_ *config.Config, a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = nil }, false, true},
		{"empty_inherits", func(_ *config.Config, a *coreauth.Auth) { a.Metadata[config.CodexConvergenceMetadataKey] = " " }, false, true},
		{"api_key", func(_ *config.Config, a *coreauth.Auth) { a.Attributes["api_key"] = "synthetic-api-key" }, false, false},
		{"other_provider", func(_ *config.Config, a *coreauth.Auth) { a.Provider = "claude" }, false, false},
		{"actual_siwc", func(*config.Config, *coreauth.Auth) {}, true, false},
		{"siwc_data_outer_oauth", func(_ *config.Config, a *coreauth.Auth) {
			a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
		}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, cfg := identityTestAuth(), identityTestConfig()
			first := WithCodexIdentityOwner(t.Context(), cfg, auth, false)
			tc.change(cfg, auth)
			next := WithCodexIdentityOwner(first, cfg, auth, tc.useSIWC)
			state, _ := next.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
			if (state != nil) != tc.device {
				t.Fatalf("owner retained outside the actual device branch: present=%t, device=%t", state != nil, tc.device)
			}
			if !tc.device {
				if got := CodexIdentityOwnedSession(next, "client-session"); got != "client-session" {
					t.Fatalf("off rewrote the original session: %q", got)
				}
				fresh := WithCodexIdentityOwner(t.Context(), cfg, auth, tc.useSIWC)
				if fresh != t.Context() {
					t.Fatal("fresh excluded request allocated owner context")
				}
			}
		})
	}
}

func TestCodexIdentitySubjectPreparedWireFreshness(t *testing.T) {
	for _, tc := range []struct {
		name        string
		conflict    bool
		change      func(*coreauth.Auth)
		sameBinding bool
		sameWire    bool
	}{
		{"same_claims_rotated_access", false, func(a *coreauth.Auth) {
			a.Metadata["access_token"] = identityTestJWT("account-A", "user-A") + "-rotated"
		}, true, true},
		{"new_token_user", false, func(a *coreauth.Auth) { a.Metadata["access_token"] = identityTestJWT("account-A", "user-B") }, false, true},
		{"new_metadata_user", false, func(a *coreauth.Auth) { a.Metadata["chatgpt_user_id"] = "user-B" }, false, false},
		{"conflicting_id", false, func(a *coreauth.Auth) { a.Metadata["id_token"] = identityTestJWT("account-B", "user-B") }, false, true},
		{"conflict_refresh_grant", true, func(a *coreauth.Auth) { a.Metadata["refresh_token"] = "new-refresh" }, false, true},
		{"conflict_email", true, func(a *coreauth.Auth) { a.Metadata["email"] = "changed@example.invalid" }, false, true},
		{"conflict_attribute_email", true, func(a *coreauth.Auth) { a.Attributes["email"] = "changed@example.invalid" }, false, true},
		{"conflict_refresh_alias", true, func(a *coreauth.Auth) { a.Metadata["refreshToken"] = "alias-refresh" }, false, true},
		{"conflict_nested_refresh_ignored", true, func(a *coreauth.Auth) { a.Metadata["siwc"] = map[string]any{"refresh_token": "nested-refresh"} }, true, true},
		{"conflict_id_changed_without_grant_change", true, func(a *coreauth.Auth) { a.Metadata["id_token"] = identityTestJWT("account-C", "user-C") }, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, cfg := identityTestAuth(), identityTestConfig()
			if tc.conflict {
				auth.Metadata["id_token"] = identityTestJWT("account-B", "user-B")
			}
			ctx := WithCodexIdentityOwner(t.Context(), cfg, auth, false)
			prepare := func(ctx context.Context) *CodexIdentitySnapshot {
				t.Helper()
				snapshot, err := PrepareCodexWebsocketIdentity(ctx, cfg, auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
				if err != nil || snapshot == nil {
					t.Fatalf("prepare: snapshot=%v error=%v", snapshot, err)
				}
				return snapshot
			}
			first := prepare(ctx)
			beforeBinding := first.Binding()
			tc.change(auth)
			// Wire preparation can be entered without repeating owner setup. Its
			// cached parsing facts must therefore validate the current scalars.
			next, standalone := prepare(ctx), prepare(t.Context())
			if got := next.Binding() == beforeBinding; got != tc.sameBinding {
				t.Errorf("binding retained=%t, want=%t", got, tc.sameBinding)
			}
			if got := reflect.DeepEqual(next.values, first.values); got != tc.sameWire {
				t.Errorf("metadata wire values retained=%t, want=%t", got, tc.sameWire)
			}
			if next.Binding() != standalone.Binding() || !reflect.DeepEqual(next.values, standalone.values) {
				t.Error("context facts changed standalone preparation semantics")
			}
			live := coreauth.WithWebsocketAuthSnapshot(ctx, func(string) (*coreauth.Auth, bool) { return auth, true })
			if got := MatchesLiveCodexIdentity(live, cfg, auth, nil, first); got != tc.sameBinding {
				t.Errorf("live lookup reused stale owner facts: match=%t, want=%t", got, tc.sameBinding)
			}
			if first.Binding() != beforeBinding {
				t.Error("later frame changed an earlier snapshot")
			}
		})
	}
}

func TestCodexIdentitySubjectReuseConcurrentAttempts(t *testing.T) {
	auth, cfg := identityTestAuth(), identityTestConfig()
	ctx := WithCodexIdentityOwner(t.Context(), cfg, auth, false)
	first := CodexIdentityOwnedSession(ctx, "session")
	var group sync.WaitGroup
	errors := make(chan string, 16)
	for index := range 16 {
		group.Go(func() {
			current := auth.Clone()
			user := fmt.Sprintf("user-%d", index)
			current.Metadata["chatgpt_user_id"] = user
			attempt := WithCodexIdentityOwner(ctx, cfg, current, false)
			state := attempt.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
			if !reflect.DeepEqual(state.subject, []string{"account", "account-A", "user", user}) || CodexIdentityOwnedSession(attempt, "session") == first {
				errors <- user
			}
		})
	}
	group.Wait()
	close(errors)
	for user := range errors {
		t.Errorf("attempt borrowed another subject: %s", user)
	}
	if CodexIdentityOwnedSession(ctx, "session") != first || auth.Metadata["chatgpt_user_id"] != "user-A" {
		t.Fatal("concurrent derived contexts modified their source")
	}
}

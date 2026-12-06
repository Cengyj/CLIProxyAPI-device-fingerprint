package auth

import (
	"context"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexMetadataSubject(t *testing.T) {
	for _, tc := range []struct {
		name     string
		metadata map[string]any
		account  string
		user     string
	}{
		{"missing", nil, "", ""},
		{"canonical", map[string]any{"account_id": " account-A ", "chatgpt_user_id": " user-A "}, "account-A", "user-A"},
		{"aliases", map[string]any{"accountId": " account-A ", "chatgptUserId": " user-A "}, "account-A", "user-A"},
		{"last_account_alias", map[string]any{"chatgpt_account_id": " account-A "}, "account-A", ""},
		{"canonical_priority", map[string]any{"account_id": "account-A", "accountId": "account-B", "chatgpt_account_id": "account-C", "chatgpt_user_id": "user-A", "chatgptUserId": "user-B"}, "account-A", "user-A"},
		{"alias_priority", map[string]any{"accountId": "account-B", "chatgpt_account_id": "account-C"}, "account-B", ""},
		{"empty_fallback", map[string]any{"account_id": " \t", "accountId": "", "chatgpt_account_id": "account-C", "chatgpt_user_id": "", "chatgptUserId": "user-A"}, "account-C", "user-A"},
		{"type_fallback", map[string]any{"account_id": nil, "accountId": 123, "chatgpt_account_id": "account-C", "chatgpt_user_id": []string{"user-B"}, "chatgptUserId": "user-A"}, "account-C", "user-A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := &Auth{Metadata: tc.metadata}
			before := auth.Clone()
			account, user := CodexMetadataSubject(auth)
			if account != tc.account || user != tc.user {
				t.Fatalf("subject=(%q,%q), want (%q,%q)", account, user, tc.account, tc.user)
			}
			if !reflect.DeepEqual(auth, before) {
				t.Fatal("subject lookup mutated credential metadata")
			}
		})
	}
	if account, user := CodexMetadataSubject(nil); account != "" || user != "" {
		t.Fatal("nil credential acquired a subject")
	}
}

func TestCodexRequestSubjectCapturesResolvedAliases(t *testing.T) {
	auth := &Auth{ID: "same.json", Provider: "codex", Metadata: map[string]any{"accountId": " account-A ", "chatgptUserId": " user-A ", "access_token": "opaque-A", "id_token": "id-A"}}
	manager := NewManager(nil, nil, nil)
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		cfg := &config.Config{}
		cfg.Codex.IdentityConvergence.Mode = mode
		manager.SetConfig(cfg)
		ctx := manager.withCodexConvergenceSubject(t.Context(), auth, nil, nil)
		baseline := CodexRequestSubjectFromContext(ctx)
		if mode == config.CodexConvergenceOff {
			if baseline != nil || ctx != t.Context() {
				t.Fatal("off added a subject snapshot")
			}
			continue
		}
		want := &CodexRequestSubject{AuthID: "same.json", AccountID: "account-A", ChatgptUserID: "user-A", AccessToken: "opaque-A", IDToken: "id-A"}
		if !reflect.DeepEqual(baseline, want) {
			t.Fatalf("baseline=%+v, want %+v", baseline, want)
		}
		auth.Metadata["accountId"] = "account-B"
		auth.Metadata["chatgptUserId"] = "user-B"
		auth.Metadata["access_token"] = "opaque-B"
		if !reflect.DeepEqual(baseline, want) {
			t.Fatal("refresh mutated the previously captured subject")
		}
		reselected := manager.withCodexConvergenceSubject(ctx, auth, nil, nil)
		if got := CodexRequestSubjectFromContext(reselected); got.AccountID != "account-B" || got.ChatgptUserID != "user-B" || got.AccessToken != "opaque-B" {
			t.Fatalf("new selection retained old alias snapshot: %+v", got)
		}
	}
}

func BenchmarkCodexRequestSubjectCapture(b *testing.B) {
	auth := &Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account-A", "chatgpt_user_id": "user-A", "access_token": "opaque-fixture", "id_token": "id-fixture"}}
	ctx := context.Background()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		captured := withCodexRequestSubject(ctx, auth)
		if CodexRequestSubjectFromContext(captured).AccountID != "account-A" {
			b.Fatal("missing baseline")
		}
	}
}

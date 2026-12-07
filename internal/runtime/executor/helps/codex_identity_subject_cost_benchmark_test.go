package helps

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// These fixtures are synthetic. The JWTs include the claims and collection
// shapes decoded by real credentials; their signatures are deliberately fake.
func codexSubjectCostJWT(account, user, tokenID string) string {
	doc := ojson.NewDocString(`{"iss":"https://auth.openai.com","aud":["synthetic-codex-client","https://api.openai.com/v1"],"sub":"synthetic-subject","iat":1796500000,"exp":1796503600,"auth_time":1796499000,"email":"benchmark@example.invalid","email_verified":true,"auth_provider":"auth0","sid":"synthetic-session","jti":"","https://api.openai.com/auth":{"chatgpt_account_id":"","chatgpt_user_id":"","chatgpt_plan_type":"plus","user_id":"synthetic-user","chatgpt_subscription_active_start":"2026-01-01T00:00:00Z","chatgpt_subscription_active_until":"2027-01-01T00:00:00Z","chatgpt_subscription_last_checked":"2026-12-06T00:00:00Z","groups":["subscriber"],"organizations":[{"id":"synthetic-org","is_default":true,"role":"owner","title":"Synthetic organization"}]}}`)
	_ = doc.Set("jti", tokenID)
	_ = doc.Set("https://api\\.openai\\.com/auth.chatgpt_account_id", account)
	_ = doc.Set("https://api\\.openai\\.com/auth.chatgpt_user_id", user)
	return "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".synthetic-signature"
}

func codexSubjectCostAuth(kind string) *coreauth.Auth {
	auth := &coreauth.Auth{
		ID: "subject-cost-fixture", Provider: "codex",
		Attributes: map[string]string{coreauth.AttributeAuthKind: coreauth.AuthKindOAuth},
		Metadata: map[string]any{
			"account_id": "synthetic-account-A", "chatgpt_user_id": "synthetic-user-A",
			"access_token": "opaque-synthetic-token",
		},
	}
	if kind == "metadata" {
		return auth
	}
	account, user := "synthetic-account-A", "synthetic-user-A"
	if kind == "conflict" {
		account = "synthetic-account-B"
	} else if kind == "missing" {
		auth.ID = ""
		delete(auth.Metadata, "account_id")
		delete(auth.Metadata, "chatgpt_user_id")
		account, user = "", ""
	}
	auth.Metadata["access_token"] = codexSubjectCostJWT(account, user, "synthetic-access")
	auth.Metadata["id_token"] = codexSubjectCostJWT(account, user, "synthetic-id")
	auth.Metadata["refresh_token"] = "synthetic-refresh"
	return auth
}

func codexSubjectCostLogging(b *testing.B) {
	b.Helper()
	logger := log.StandardLogger()
	level, output := logger.GetLevel(), logger.Out
	logger.SetLevel(log.InfoLevel)
	logger.SetOutput(io.Discard)
	b.Cleanup(func() {
		logger.SetLevel(level)
		logger.SetOutput(output)
	})
}

func BenchmarkCodexIdentitySubjectCost(b *testing.B) {
	for _, kind := range []string{"metadata", "jwt", "conflict", "missing"} {
		b.Run(kind, func(b *testing.B) {
			auth := codexSubjectCostAuth(kind)
			wantReason := "account_user"
			if kind == "conflict" {
				wantReason = "subject_conflict"
			} else if kind == "missing" {
				wantReason = "missing_subject"
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				subject, reason := codexIdentitySubject(auth)
				if reason != wantReason || (len(subject) == 0) != (kind == "conflict" || kind == "missing") {
					b.Fatalf("unexpected synthetic subject: reason=%s subject=%v", reason, subject)
				}
			}
		})
	}
}

// Each iteration starts a new attempt context and a fresh business Doc. This
// measures owner preparation followed by wire preparation, without HTTP, cache,
// final payload rules or final header handling. Missing-subject Warn preparation
// is included at Info level, with output discarded identically in both versions.
func BenchmarkCodexIdentityOwnerPreparationCost(b *testing.B) {
	codexSubjectCostLogging(b)
	for _, test := range []struct {
		name string
		kind string
		mode config.CodexConvergenceMode
	}{
		{"off_jwt", "jwt", config.CodexConvergenceOff},
		{"device_metadata", "metadata", config.CodexConvergenceDevice},
		{"device_jwt", "jwt", config.CodexConvergenceDevice},
		{"device_conflict", "conflict", config.CodexConvergenceDevice},
		{"device_missing", "missing", config.CodexConvergenceDevice},
	} {
		b.Run(test.name, func(b *testing.B) {
			auth := codexSubjectCostAuth(test.kind)
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = test.mode
			raw := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"Hello"}],"client_metadata":{"session_id":"019b2000-1234-7abc-8def-0123456789ab","thread_id":"synthetic-thread","x-codex-window-id":"synthetic-window:2"}}`)
			headers := http.Header{"Session-Id": {"019b2000-1234-7abc-8def-0123456789ab"}, "Thread-Id": {"synthetic-thread"}}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ctx := WithCodexIdentityOwner(context.Background(), cfg, auth, false)
				snapshot, err := PrepareCodexIdentity(ctx, cfg, auth, false, headers, raw, ojson.NewDoc(raw))
				if err != nil || (snapshot == nil) != (test.mode == config.CodexConvergenceOff) {
					b.Fatalf("prepare synthetic identity: %v", err)
				}
				if snapshot != nil && snapshot.validationOnly != (test.kind == "missing") {
					b.Fatal("unexpected projection availability")
				}
			}
		})
	}
}

// A binding is a read-only operation over one immutable prepared snapshot.
// Snapshot setup is intentionally outside the timer; no live-auth lookup or
// credential refresh is included in this isolated measurement.
func BenchmarkCodexIdentityBindingCost(b *testing.B) {
	codexSubjectCostLogging(b)
	for _, kind := range []string{"jwt", "conflict", "missing"} {
		b.Run(kind, func(b *testing.B) {
			auth := codexSubjectCostAuth(kind)
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			headers := http.Header{
				"Session-Id": {"019b2000-1234-7abc-8def-0123456789ab"}, "Thread-Id": {"synthetic-thread"},
				"X-Codex-Installation-Id": {"synthetic-installation"}, "Version": {"0.777.0"},
				"Originator": {"codex_cli_rs"}, "User-Agent": {"codex_cli_rs/0.777.0 (Mac OS 15.0; arm64)"},
				"OpenAI-Beta": {"responses_websockets=2026-02-06"}, "X-Codex-Beta-Features": {"responses_websockets"},
			}
			raw := []byte(`{}`)
			snapshot, err := PrepareCodexWebsocketIdentity(context.Background(), cfg, auth, false, headers, raw, ojson.NewDoc(raw))
			if err != nil || snapshot == nil {
				b.Fatalf("prepare binding fixture: %v", err)
			}
			for _, operation := range []struct {
				name string
				bind func() string
			}{
				{"policy_subject", snapshot.Binding},
				{"handshake", func() string { return snapshot.ConnectionBinding(headers) }},
				{"websocket_source", func() string { return snapshot.WebsocketSourceBinding("synthetic-caller") }},
			} {
				b.Run(operation.name, func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						binding := operation.bind()
						if (binding == "") != (kind == "missing") {
							b.Fatal("unexpected binding presence")
						}
					}
				})
			}
		})
	}
}

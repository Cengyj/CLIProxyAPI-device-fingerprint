package helps

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityCredentialSource(t *testing.T) {
	// Vectors are fixed independently for account-A alone and each explicit member.
	owners := make(map[string]string)
	for _, tc := range []struct{ source, member, install string }{
		{"login", "user-A", "2395e9b2-917a-46cc-bb20-d05c2414e3ca"},
		{"login", "user-B", "2395e9b2-917a-46cc-bb20-d05c2414e3ca"},
		{"import", "user-A", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
		{"import", "user-B", "4a66ec6a-3001-46c7-a023-5ea9d42d8b37"},
	} {
		t.Run(tc.source+"/"+tc.member, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "grant.json")
			token := func(serial string) codexauth.CodexTokenData {
				claims := ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"account-A"}}`)
				if err := claims.Set(`https://api\.openai\.com/auth.chatgpt_user_id`, tc.member); err != nil {
					t.Fatal(err)
				}
				if err := claims.Set("jti", serial); err != nil {
					t.Fatal(err)
				}
				return codexauth.CodexTokenData{AccountID: "account-A", Email: "test@example.invalid", IDToken: "fixture." + base64.RawURLEncoding.EncodeToString(claims.Bytes()) + ".local", AccessToken: "synthetic-" + serial}
			}
			service := new(codexauth.CodexAuth)
			store := service.CreateTokenStorage(&codexauth.CodexAuthBundle{TokenData: token("one")})
			if tc.source == "import" {
				store.SetMetadata(map[string]any{"chatgpt_user_id": tc.member})
			}
			if err := store.SaveTokenToFile(path); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = "device"
			opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Codex-Installation-Id": {"local"}}, Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: "same-client"}}
			var owner string
			var previous map[string]any
			var manager *coreauth.Manager
			ctx := coreauth.WithSkipPersist(t.Context())
			for _, step := range []string{"initial", "restart", "refresh"} {
				if step == "refresh" {
					next := token("two")
					service.UpdateTokenStorage(store, &next)
					// A non-refresh save intentionally preserves credentials already on disk.
					refreshed := map[string]any{"access_token": next.AccessToken, "id_token": next.IDToken, "account_id": next.AccountID}
					store.RefreshPatch = codexauth.NewCredentialRefreshPatch(previous, refreshed, true, false)
					if err := store.SaveTokenToFile(path); err != nil {
						t.Fatal(err)
					}
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				a := &coreauth.Auth{ID: "same", Provider: "codex", Status: coreauth.StatusActive}
				if errDecode := json.Unmarshal(raw, &a.Metadata); errDecode != nil {
					t.Fatal(errDecode)
				}
				account, member := coreauth.CodexMetadataSubject(a)
				if account != "account-A" || tc.source == "login" && member != "" || tc.source == "import" && member != tc.member {
					t.Fatalf("%s: unexpected saved subject", step)
				}
				if step == "refresh" {
					if a.Metadata["access_token"] != "synthetic-two" {
						t.Fatal("rotation not persisted")
					}
					a, err = manager.Update(ctx, a)
				} else {
					manager = coreauth.NewManager(nil, nil, nil)
					manager.SetConfig(cfg)
					a, err = manager.Register(ctx, a)
				}
				if err != nil {
					t.Fatal(err)
				}
				req := coreexecutor.Request{Model: "gpt-5.5", Payload: []byte(`{"input":"hello"}`)}
				attempt, errAttempt := WithCodexIdentity(ctx, cfg, a, false, &req, &opts, true)
				if errAttempt != nil {
					t.Fatal(errAttempt)
				}
				s := CodexIdentity(attempt)
				headers := make(http.Header)
				s.ApplyHeaders(headers, opts.Headers)
				if headers.Get("X-Codex-Installation-Id") != tc.install {
					t.Fatalf("%s: wrong installation", step)
				}
				key := s.HistoryKey("shared")
				if key == "" || step == "refresh" && key != owner {
					t.Fatalf("%s: incorrect history ownership", step)
				}
				owner = key
				previous = a.Metadata
			}
			if prior, exists := owners[owner]; exists {
				t.Fatalf("history merged with %s", prior)
			}
			owners[owner] = tc.source + "/" + tc.member
		})
	}
}

package auth

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func convergenceTestJWT(member, nonce string) string {
	doc := ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"org"}}`)
	_ = doc.Set(`https://api\.openai\.com/auth.chatgpt_user_id`, member)
	_ = doc.Set("jti", nonce)
	return "fixture." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".end"
}

func TestCodexOAuthClaimSnapshot(t *testing.T) {
	old := convergenceTestJWT("one", "old")
	next := convergenceTestJWT("two", "new")
	if len(old) != len(next) {
		t.Fatal("test requires equal sizes")
	}
	backing := old + ".extra"
	a := &Auth{Provider: "codex", Metadata: map[string]any{"account_id": "org", "access_token": backing[:len(old)], "id_token": "static.e30.fixture"}}
	a.prepareCodexClaims()
	if a.codexClaims == nil {
		t.Fatal("missing prepared claims")
	}
	clone := a.Clone()
	owned := clone.Metadata["access_token"].(string)
	clone.Metadata["access_token"] = owned[:len(owned)-5]
	if clone.CodexClaimOwners()[0] != [2]string{} {
		t.Fatal("truncated token reused its original claims")
	}
	clone.Metadata["access_token"] = owned
	runtime.GC()
	if clone.codexClaims != a.codexClaims || clone.CodexClaimOwners()[0][1] != "one" {
		t.Fatal("immutable snapshot not preserved")
	}
	for _, tc := range []struct{ token, want string }{
		{backing, ""}, {next, "two"}, {strings.Clone(old), "one"}, {"opaque", ""}, {"", ""},
	} {
		clone.Metadata["access_token"] = tc.token
		if got := clone.CodexClaimOwners()[0][1]; got != tc.want {
			t.Fatal("stale result on mutated clone")
		}
	}
	clone.Metadata["access_token"] = old
	clone.Metadata["chatgpt_user_id"] = "one"
	if clone.CodexClaimOwners()[0] != [2]string{} || a.CodexClaimOwners()[0][1] != "one" {
		t.Fatal("claims overrode current metadata")
	}
}

// A metadata-only update can replace just the ID token. Neither the access
// token nor the account fields need to change for the owner to change.
func TestCodexOAuthClaimPublication(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, change := range []string{"same", "member", "restore", "account", "opaque"} {
			for _, success := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/%t", mode, change, success), func(t *testing.T) {
					ctx := WithSkipPersist(t.Context())
					cfg := &config.Config{}
					cfg.Codex.IdentityConvergence.Mode = mode
					m := NewManager(nil, nil, nil)
					m.SetConfig(cfg)
					a, err := m.Register(ctx, &Auth{ID: "test", Provider: "codex", Status: StatusActive, Metadata: map[string]any{
						"account_id": "org", "access_token": "same-token", "id_token": convergenceTestJWT("one", "a"),
					}})
					if err != nil {
						t.Fatal(err)
					}
					publish := func(next *Auth) {
						t.Helper()
						if _, errUpdate := m.Update(ctx, next); errUpdate != nil {
							t.Fatal(errUpdate)
						}
						if live, ok := m.GetByID(a.ID); !ok || live.Metadata["id_token"] != next.Metadata["id_token"] {
							t.Fatal("ID token update not published")
						}
					}
					next := a.Clone()
					next.Metadata["id_token"] = convergenceTestJWT("two", "b")
					switch change {
					case "same":
						next.Metadata["id_token"] = convergenceTestJWT("one", "b")
					case "opaque":
						next.Metadata["id_token"] = "opaque"
					case "account":
						next.Metadata["account_id"] = "different"
					}
					publish(next)
					if change == "restore" {
						publish(a.Clone())
					}
					before, _ := m.GetByID(a.ID)
					if changed := before.CodexContinuityGeneration() != a.CodexContinuityGeneration(); changed != (change != "same") {
						t.Error("publication lost the effective owner transition")
					}
					r := Result{AuthID: a.ID, Provider: "codex", Model: "gpt-5.5", Success: success}
					if !success {
						r.Error = &Error{Code: "unauthorized", HTTPStatus: 401}
					}
					m.recordExecutionResult(ctx, r, a, false)
					after, _ := m.GetByID(a.ID)
					if change == "same" {
						if after.Success+after.Failed != before.Success+before.Failed+1 {
							t.Error("same member result was discarded")
						}
					} else if before.Success != after.Success || before.Failed != after.Failed || before.RejectedAccessToken != after.RejectedAccessToken || before.Status != after.Status || before.Generation != after.Generation {
						t.Error("late result changed the current owner")
					}
				})
			}
		}
	}
}

package executor

import (
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexSessionPersonalBearerPlanOnWire(t *testing.T) {
	peer, captured, _ := newCodexHostedImageTestServer(t, "http")
	type observation struct{ session, device string }
	var devices = map[string]string{}
	token := func(account, member, plan string) string {
		claims, err := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{
			"chatgpt_account_id": account, "chatgpt_user_id": member, "chatgpt_plan_type": plan,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
	}
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &config.Config{AuthDir: dir, Codex: config.CodexConfig{DeviceFingerprintMode: mode}}
			exec := NewCodexExecutor(cfg)
			synthesis := &synthesizer.SynthesisContext{Config: cfg, AuthDir: dir, IDGenerator: synthesizer.NewStableIDGenerator()}
			send := func(label string, metadata map[string]any) observation {
				t.Helper()
				metadata["type"] = "codex"
				raw, err := json.Marshal(metadata)
				if err != nil {
					t.Fatal(err)
				}
				auths, err := synthesizer.SynthesizeAuthFile(synthesis, filepath.Join(dir, label+".json"), raw)
				if err != nil || len(auths) != 1 {
					t.Fatalf("file synthesis %s: count=%d err=%v", label, len(auths), err)
				}
				auth := auths[0]
				auth.Attributes["base_url"] = peer.URL
				opts := managedInstructionsOptions(t)
				req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"hello","client_metadata":{"session_id":"original"}}`)}
				if _, err := exec.Execute(t.Context(), auth, req, opts); err != nil {
					t.Fatal(err)
				}
				sent := <-captured
				meta := ojson.GetBytes(sent.body, "client_metadata")
				got := observation{meta.Get("session_id").Str, meta.Get("x-codex-installation-id").Str}
				t.Logf("selected=%s session=%s installation=%s", label, got.session, got.device)
				switch mode {
				case "off":
					if got.session != "original" || got.device != "" {
						t.Errorf("off wrote identity for %s", label)
					}
				case "device":
					devices[label] = got.device
					if got.session != "original" || got.device == "" {
						t.Errorf("device modified session for %s", label)
					}
				default:
					if got.device != devices[label] || got.device != sent.headers.Get("X-Codex-Installation-Id") {
						t.Errorf("%s changed the device path for %s", mode, label)
					}
				}
				return got
			}
			personal := send("metadata", map[string]any{"account_id": "personal", "plan_type": "PLUS", "access_token": "opaque"})
			sparse := send("bearer-only", map[string]any{"access_token": token("personal", "user", "plus")})
			other := send("other-account", map[string]any{"access_token": token("other", "user", "plus")})
			accountConflict := send("account-conflict", map[string]any{"account_id": "first", "plan_type": "plus", "access_token": token("second", "user", "plus")})
			planConflict := send("plan-conflict", map[string]any{"account_id": "personal", "plan_type": "plus", "access_token": token("personal", "user", "team")})
			cleared := send("stale-id-after-clear", map[string]any{"account_id": "new-workspace", "chatgpt_user_id": "",
				"access_token": "unidentified", "id_token": token("old-account", "old-member", "plus")})
			sameAccount := send("stale-id-same-account", map[string]any{"account_id": "old-account", "chatgpt_user_id": "",
				"access_token": "opaque-first-grant", "id_token": token("old-account", "first-old-member", "plus")})
			noAccount := send("stale-id-no-account", map[string]any{"chatgpt_user_id": "",
				"access_token": "opaque-second-grant", "id_token": token("old-account", "second-old-member", "plus")})
			knownMember := send("current-workspace-member", map[string]any{"account_id": "old-account", "chatgpt_user_id": "current-member",
				"plan_type": "team", "access_token": "opaque-workspace"})
			currentGrant := send("cleared-hint-current-member", map[string]any{"account_id": "old-account", "chatgpt_user_id": "",
				"access_token": token("old-account", "current-member", "team"), "id_token": token("old-account", "old-member", "plus")})
			aliasConflict := send("plan-alias-conflict", map[string]any{"account_id": "old-account", "chatgpt_user_id": "current-member",
				"plan_type": "plus", "chatgpt_plan_type": "team", "access_token": "opaque-conflict"})
			defaultedPlan := send("cleared-plan-retained-id", map[string]any{"account_id": "personal", "plan_type": "free",
				"chatgpt_plan_type": "", "plan_type_defaulted": true, "access_token": "opaque", "id_token": token("personal", "", "plus")})
			idPlan := send("id-plan-on-cold-synthesis", map[string]any{"access_token": "opaque", "id_token": token("personal", "user", "plus")})

			staleAccount := send("cleared-account-retained-id", map[string]any{"account_id": nil,
				"access_token": "opaque", "id_token": token("personal", "old-user", "plus")})
			reprovedAccount := send("cleared-account-new-bearer", map[string]any{"account_id": "",
				"access_token": token("other", "new-user", "plus"), "id_token": token("personal", "old-user", "plus")})
			stalePlan := send("empty-plan-retained-id", map[string]any{"account_id": "personal", "plan_type": "",
				"access_token": "opaque", "id_token": token("personal", "", "plus")})

			if mode == "session" || mode == "full" {
				if sparse.session == "original" || sparse.session != personal.session || idPlan.session != personal.session || sparse.session == other.session {
					t.Error("same proven personal account split across files, or distinct accounts merged")
				}
				if accountConflict.session != "original" || planConflict.session != "original" || cleared.session != "original" ||
					sameAccount.session != "original" || noAccount.session != "original" || aliasConflict.session != "original" || defaultedPlan.session != "original" {
					t.Error("conflicting identity evidence asserted a public session")
				}
				if staleAccount.session != "original" || stalePlan.session != "original" || reprovedAccount.session != other.session {
					t.Error("a cleared account or plan remained bound to a retained ID token")
				}
				if knownMember.session == "original" || currentGrant.session != knownMember.session {
					t.Error("current bearer failed to prove the selected workspace member")
				}
			}
		})
	}
}

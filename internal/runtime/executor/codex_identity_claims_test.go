package executor

import (
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexOAuthClaimRestoreOnWire(t *testing.T) {
	claim := func(member, nonce string) string {
		doc := ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"account-A"}}`)
		_ = doc.Set(`https://api\.openai\.com/auth.chatgpt_user_id`, member)
		_ = doc.Set("jti", nonce)
		return "local." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".fixture"
	}
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, field := range []string{"access_token", "id_token"} {
			t.Run(string(mode)+"/"+field, func(t *testing.T) {
				server, wire := codexIdentityServer(t)
				a, req, opts := codexIdentityFixture(server)
				a.Metadata[field] = claim("one", "initial")
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name(), coreexecutor.CallerScopeMetadataKey: "one"}
				cfg := identityConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.IdentityConvergence.InstallationID = "fixed"
				m := coreauth.NewManager(nil, nil, nil)
				m.SetConfig(cfg)
				ctx := m.WithCodexWebsocketLookup(coreauth.WithSkipPersist(t.Context()), m.GetByID)
				e := NewCodexWebsocketsExecutor(cfg)
				defer e.CloseExecutionSession(t.Name())
				current, err := m.Register(ctx, a)
				if err != nil {
					t.Fatal(err)
				}
				update := func(member, nonce string) {
					t.Helper()
					next := current.Clone()
					next.Metadata[field] = claim(member, nonce)
					if _, errUpdate := m.Update(ctx, next); errUpdate != nil {
						t.Fatal(errUpdate)
					}
					var ok bool
					current, ok = m.GetByID(a.ID)
					if !ok || current.Metadata[field] != next.Metadata[field] {
						t.Fatal("unpublished grant")
					}
				}
				send := func(request coreexecutor.Request) codexIdentityWire {
					t.Helper()
					response, errExecute := e.Execute(ctx, current, request, opts)
					if errExecute != nil || ojson.GetBytes(response.Payload, "id").String() != "resp_1" || len(wire) != 1 {
						t.Fatalf("invalid turn: err=%v receipts=%d", errExecute, len(wire))
					}
					return <-wire
				}
				first := send(req)
				follow := req
				doc := ojson.NewDoc(req.Payload)
				_ = doc.Set("previous_response_id", "resp_1")
				follow.Payload = doc.Bytes()
				update("one", "rotated")
				if got := send(follow); got.conn != first.conn || ojson.GetBytes(got.body, "previous_response_id").String() != "resp_1" {
					t.Fatal("rotation lost valid continuation")
				}
				update("two", "replaced")
				update("one", "restored")
				if _, errOld := e.Execute(ctx, current, follow, opts); len(wire) != 0 {
					t.Fatalf("old continuation reached upstream after member restore, arrivals=%d", len(wire))
				} else {
					requireCodexContextReset(t, errOld)
				}
				restored := send(req)
				if restored.conn == first.conn || ojson.GetBytes(restored.body, "previous_response_id").Exists() {
					t.Fatal("did not bind new context")
				}
				for range 2 {
					if got := send(follow); got.conn != restored.conn || ojson.GetBytes(got.body, "previous_response_id").String() != "resp_1" {
						t.Fatal("lost rebuilt continuation")
					}
				}
			})
		}
	}
}

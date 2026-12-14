package auth

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestDownstreamWebsocketFallbackRequestStripsGenerateWithDoc(t *testing.T) {
	original := []byte(`{"model":"gpt-5.5","generate":true,"input":[{"type":"message","role":"user","content":"hello"}]}`)
	req := cliproxyexecutor.Request{Payload: bytes.Clone(original)}
	ctx := cliproxyexecutor.WithDownstreamWebsocket(context.Background())
	got := sanitizeDownstreamWebsocketFallbackRequest(ctx, &Auth{}, req)
	if gotDoc := got.Payload; bytes.Equal(gotDoc, req.Payload) {
		t.Fatal("fallback request did not remove generate")
	}
	if got := string(original); got != `{"model":"gpt-5.5","generate":true,"input":[{"type":"message","role":"user","content":"hello"}]}` {
		t.Fatalf("original request changed: %s", got)
	}
	if ojson.GetBytes(got.Payload, "generate").Exists() {
		t.Fatalf("fallback request still has generate: %s", got.Payload)
	}
	if ojson.GetBytes(got.Payload, "model").String() != "gpt-5.5" || ojson.GetBytes(got.Payload, "input.0.content").String() != "hello" {
		t.Fatalf("fallback request changed business fields: %s", got.Payload)
	}
}

// Deliver a result only after the manager has published the replacement.
// Keep the token and credential ID identical to isolate ownership from rotation.
func TestCodexOAuthLateResult(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, change := range []string{"unchanged", "account", "member", "disabled", "reregister", "disable-enable", "restore", "mode-back"} {
			for _, success := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/success=%t", mode, change, success), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						ctx := WithSkipPersist(t.Context())
						cfg := &config.Config{}
						cfg.Codex.IdentityConvergence.Mode = mode
						m := NewManager(nil, nil, nil)
						m.SetConfig(cfg)
						a, err := m.Register(ctx, &Auth{ID: "test", Provider: "codex", Status: StatusActive, Metadata: map[string]any{"access_token": "synthetic", "account_id": "A", "chatgpt_user_id": "one"}})
						if err != nil {
							t.Fatal(err)
						}
						release := make(chan struct{})
						go func() {
							<-release
							r := Result{Provider: "codex", AuthID: a.ID, Model: "gpt-5.5", Success: success}
							if !success {
								r.Error = &Error{Code: "unauthorized", HTTPStatus: 401, Message: "test"}
							}
							m.recordExecutionResult(ctx, r, a, false)
						}()
						synctest.Wait()
						next := a.Clone()
						switch change {
						case "account", "restore":
							next.Metadata["account_id"] = "B"
						case "member":
							next.Metadata["chatgpt_user_id"] = "two"
						case "disabled", "disable-enable":
							next.Disabled = true
							next.Status = StatusDisabled
						case "unchanged":
							next.Label = "current"
						case "mode-back":
							changed := *cfg
							if mode == "off" {
								changed.Codex.IdentityConvergence.Mode = "device"
							} else {
								changed.Codex.IdentityConvergence.Mode = "off"
							}
							m.SetConfig(&changed)
							m.SetConfig(cfg)
						}
						if change == "reregister" {
							m.Remove(ctx, a.ID)
							next.RegistrationEpoch = 0
							_, err = m.Register(ctx, next)
						} else if change != "mode-back" {
							_, err = m.Update(ctx, next)
							if err == nil && (change == "restore" || change == "disable-enable") {
								_, err = m.Update(ctx, a.Clone())
							}
						}
						if err != nil {
							t.Fatal(err)
						}
						before, ok := m.GetByID(a.ID)
						if !ok {
							t.Fatal("missing published credential")
						}
						close(release)
						synctest.Wait()
						after, _ := m.GetByID(a.ID)
						if change == "unchanged" {
							if after.Success+after.Failed != before.Success+before.Failed+1 {
								t.Fatal("current result not counted")
							}
						} else if before.Success != after.Success || before.Failed != after.Failed || before.RejectedAccessToken != after.RejectedAccessToken || before.Status != after.Status || before.Generation != after.Generation {
							t.Fatal("late result changed replacement state")
						}
					})
				})
			}
		}
	}
}

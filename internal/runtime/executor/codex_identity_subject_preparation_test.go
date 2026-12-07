package executor

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexSubjectPreparationProbe struct {
	coreauth.ProviderExecutor
	cfg       *config.Config
	prepare   string
	change    string
	calls     int
	refreshes int
	baseline  *coreauth.CodexRequestSubject
	retained  bool
}

func (p *codexSubjectPreparationProbe) Execute(ctx context.Context, auth *coreauth.Auth, req core.Request, opts core.Options) (core.Response, error) {
	p.calls++
	initial := coreauth.CodexRequestSubjectFromContext(ctx)
	if initial != nil {
		captured := *initial
		p.baseline = &captured
	}
	if p.prepare != "standalone" {
		ctx = helps.WithCodexIdentityOwner(ctx, p.cfg, auth, false)
	}
	switch p.change {
	case "same_subject_token":
		auth.Metadata["access_token"] = codexSubjectPreparationToken("account-A", "user-A")
	case "changed_access_user":
		auth.Metadata["access_token"] = codexSubjectPreparationToken("account-A", "user-B")
	case "changed_id_account":
		auth.Metadata["id_token"] = codexSubjectPreparationToken("account-B", "user-A")
	case "changed_alias":
		delete(auth.Metadata, "account_id")
		auth.Metadata["accountId"] = "account-B"
	case "missing_metadata":
		auth.Metadata = nil
	}
	if p.prepare == "reentered" {
		ctx = helps.WithCodexIdentityOwner(ctx, p.cfg, auth, false)
	}
	p.retained = reflect.DeepEqual(coreauth.CodexRequestSubjectFromContext(ctx), p.baseline)
	doc := ojson.NewDoc(req.Payload)
	err := helps.ApplyCodexIdentityHistoryBoundaryDoc(ctx, p.cfg, auth, false, req, opts, doc)
	return core.Response{Payload: doc.Bytes()}, err
}

func (p *codexSubjectPreparationProbe) Refresh(context.Context, *coreauth.Auth) (*coreauth.Auth, error) {
	p.refreshes++
	return nil, errors.New("local history validation must not refresh credentials")
}

func codexSubjectPreparationToken(account, user string) string {
	doc := ojson.NewDocString(`{"https://api.openai.com/auth":{}}`)
	_ = doc.Set("https://api\\.openai\\.com/auth.chatgpt_account_id", account)
	_ = doc.Set("https://api\\.openai\\.com/auth.chatgpt_user_id", user)
	return "e30." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".synthetic"
}

// The Manager captures the real selected-credential baseline. The probe then
// mutates that attempt's clone between owner preparation and history validation,
// exercising the same-object case without changing stored credentials or doing
// network I/O. Existing refresh integration tests cover actual 401 retry paths.
func TestCodexIdentitySubjectPreparationHistoryBaseline(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, prepare := range []string{"standalone", "prepared", "reentered"} {
			for _, change := range []string{"same_subject_token", "changed_access_user", "changed_id_account", "changed_alias", "missing_metadata"} {
				t.Run(string(mode)+"/"+prepare+"/"+change, func(t *testing.T) {
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					probe := &codexSubjectPreparationProbe{ProviderExecutor: NewCodexExecutor(cfg), cfg: cfg, prepare: prepare, change: change}
					manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
					manager.SetConfig(cfg)
					manager.SetRetryConfig(0, 0, 1)
					manager.RegisterExecutor(probe)
					auth := codexIdentityIntegrationAuth("https://unused.example.invalid")
					auth.ID = t.Name()
					codexIdentityIsolationRegister(t, manager, auth, "gpt-5.4")
					raw := []byte(`{"model":"gpt-5.4","previous_response_id":"owner-parent","input":[{"role":"user","content":"continue"}]}`)
					_, err := manager.Execute(t.Context(), []string{"codex"}, core.Request{Model: "gpt-5.4", Payload: raw}, core.Options{})
					wantRejected := mode == config.CodexConvergenceDevice && change != "same_subject_token"
					if (err != nil) != wantRejected {
						t.Fatalf("history boundary error=%v, rejected=%t", err, wantRejected)
					}
					if err != nil {
						var local interface{ IsLocalRequestValidation() bool }
						var stop interface{ IsRequestStop() bool }
						var status interface{ StatusCode() int }
						if !errors.As(err, &local) || !local.IsLocalRequestValidation() || !errors.As(err, &stop) || !stop.IsRequestStop() || !errors.As(err, &status) || status.StatusCode() != 400 {
							t.Fatalf("history rejection lost its local request-stop classification: %v", err)
						}
					}
					if probe.calls != 1 || probe.refreshes != 0 || !probe.retained || (probe.baseline != nil) != (mode == config.CodexConvergenceDevice) {
						t.Fatalf("baseline/lifecycle mismatch: calls=%d refreshes=%d baseline=%+v retained=%t", probe.calls, probe.refreshes, probe.baseline, probe.retained)
					}
					if probe.baseline != nil && (probe.baseline.AccountID != "account-A" || probe.baseline.ChatgptUserID != "user-A" || probe.baseline.AccessToken != "oauth-fixture-A") {
						t.Fatalf("current attempt replaced the historical refresh baseline: %+v", probe.baseline)
					}
				})
			}
		}
	}
}

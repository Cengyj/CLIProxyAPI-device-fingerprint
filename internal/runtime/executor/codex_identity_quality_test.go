package executor

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func TestCodexIdentityRequestPreparationPolicyBoundary(t *testing.T) {
	logger := log.StandardLogger()
	oldLevel, oldHooks := logger.GetLevel(), logger.ReplaceHooks(make(log.LevelHooks))
	hook := logtest.NewGlobal()
	logger.SetLevel(log.WarnLevel)
	defer func() { logger.SetLevel(oldLevel); logger.ReplaceHooks(oldHooks) }()

	cfg := &config.Config{}
	executor := NewCodexExecutor(cfg)
	auth := &cliproxyauth.Auth{}
	raw := []byte(`{"model":"gpt-5.4","input":[{"type":"message","id":"wire.item","role":"user","content":"hello"}],"prompt_cache_key":"explicit-cache","client_metadata":{"session_id":"` + codexIdentityOriginalUUID + `","thread_id":"` + codexIdentityOriginalUUID + `"}}`)
	original := bytes.Clone(raw)
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {codexIdentityOriginalUUID}}}
	req := core.Request{Model: "gpt-5.4", Payload: raw}
	tests := []struct {
		name          string
		global        config.CodexConvergenceMode
		credential    any
		missing       bool
		outside       string
		wantMode      config.CodexConvergenceMode
		wantReason    string
		wantProjected bool
	}{
		{name: "default", wantMode: config.CodexConvergenceOff},
		{name: "global_device", global: config.CodexConvergenceDevice, wantMode: config.CodexConvergenceDevice, wantProjected: true},
		{name: "credential_off", global: config.CodexConvergenceDevice, credential: "off", wantMode: config.CodexConvergenceOff},
		{name: "credential_device_global_off", global: config.CodexConvergenceOff, credential: "device", wantMode: config.CodexConvergenceDevice, wantProjected: true},
		{name: "null_inherits", global: config.CodexConvergenceDevice, wantMode: config.CodexConvergenceDevice, wantProjected: true},
		{name: "empty_inherits", global: config.CodexConvergenceDevice, credential: " ", wantMode: config.CodexConvergenceDevice, wantProjected: true},
		{name: "missing_subject_device", global: config.CodexConvergenceDevice, missing: true, wantMode: config.CodexConvergenceDevice, wantReason: "missing_subject"},
		{name: "invalid_credential", global: config.CodexConvergenceDevice, credential: true, wantMode: config.CodexConvergenceOff, wantReason: "invalid_credential_policy"},
		{name: "invalid_global", global: config.CodexConvergenceMode("invalid"), wantMode: config.CodexConvergenceOff, wantReason: "invalid_global_policy"},
		{name: "api_key", global: config.CodexConvergenceDevice, outside: "api_key", wantMode: config.CodexConvergenceOff},
		{name: "actual_siwc", global: config.CodexConvergenceDevice, outside: "siwc", wantMode: config.CodexConvergenceOff},
		{name: "other_provider", global: config.CodexConvergenceDevice, outside: "provider", wantMode: config.CodexConvergenceOff},
		{name: "device_after_other_attempts", global: config.CodexConvergenceDevice, wantMode: config.CodexConvergenceDevice, wantProjected: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Reuse the executor and credential allocation, but resolve every attempt.
			*auth = *codexIdentityIntegrationAuth("http://unused.invalid")
			cfg.Codex.IdentityConvergence.Mode = test.global
			auth.Metadata[config.CodexConvergenceMetadataKey] = test.credential
			if test.name == "default" {
				delete(auth.Metadata, config.CodexConvergenceMetadataKey)
			}
			if test.missing {
				auth.ID = ""
				auth.Metadata = map[string]any{"access_token": "fixture"}
			}
			ctx := t.Context()
			switch test.outside {
			case "api_key":
				auth.Attributes["api_key"] = "fixture"
			case "siwc":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-fixture", "client_id": "oaiapp_fixture"}
				ctx = cliproxyauth.WithCodexClientRequest(ctx, false)
				if !cliproxyauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers) {
					t.Fatal("fixture did not select actual SIWC")
				}
			case "provider":
				auth.Provider = "openai"
			}
			wantPrepared := codexIdentityOriginalUUID
			if test.wantProjected {
				wantPrepared = codexIdentityDeviceMappedUUID
			}
			cfg.Payload = config.PayloadConfig{
				Override: []config.PayloadRule{
					{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"client_metadata.session_id": wantPrepared}}}}, Params: map[string]any{"prepared_observed": true}},
					{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata.session_id": "operator-final", "audit.-1": "once"}},
				},
				Filter: []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"prompt_cache_key", "client_metadata.thread_id"}}},
			}
			ctx = helps.WithPayloadFinalizer(ctx, helps.NewPayloadFinalizer(cfg, "codex", req.Model, "codex", "", raw, req, opts))
			hook.Reset()
			beforeRules := helps.PayloadConfigEvaluationCount()
			request, body, err := executor.cacheHelperDocWithOptions(ctx, opts.SourceFormat, "http://unused.invalid/responses", req, ojson.NewDoc(raw), auth, opts)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := helps.CodexIdentityFromContext(request.Context())
			if snapshot.Mode() != test.wantMode || snapshot.UsesReferenceProjection() != test.wantProjected {
				t.Fatalf("attempt policy/projection = %s/%t, want %s/%t", snapshot.Mode(), snapshot.UsesReferenceProjection(), test.wantMode, test.wantProjected)
			}
			if test.missing && (snapshot == nil || snapshot.Binding() != "") {
				t.Fatal("missing subject lost validation policy or gained an owner")
			}
			if !ojson.GetBytes(body, "prepared_observed").Bool() || ojson.GetBytes(body, "client_metadata.session_id").String() != "operator-final" || ojson.GetBytes(body, "audit").Raw != `["once"]` || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
				t.Fatalf("preparation/final-rule boundary changed: %s", body)
			}
			if ojson.GetBytes(body, "prompt_cache_key").Exists() || ojson.GetBytes(body, "client_metadata.thread_id").Exists() {
				t.Fatalf("final deletion restored: %s", body)
			}
			wantID := "wire.item"
			if test.wantMode == config.CodexConvergenceOff {
				wantID = "msg_wire_item"
			}
			if ojson.GetBytes(body, "input.0.id").String() != wantID || !bytes.Equal(raw, original) {
				t.Fatalf("sanitizer scope or original input changed: %s", body)
			}
			diagnostics := 0
			for _, entry := range hook.AllEntries() {
				if entry.Message == "codex identity convergence skipped" {
					diagnostics++
					if entry.Data["identity_reason"] != test.wantReason {
						t.Fatalf("unexpected diagnostic reason: %v", entry.Data)
					}
				}
			}
			wantDiagnostics := 0
			if test.wantReason != "" {
				wantDiagnostics = 1
			}
			if diagnostics != wantDiagnostics {
				t.Fatalf("diagnostics = %d, want %d", diagnostics, wantDiagnostics)
			}
		})
	}
}

func TestCodexIdentityMissingSubjectKeepsFinalValidation(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = mode
			cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata": `{"session_id":"first","session_id":"second"}`}}}
			auth := &cliproxyauth.Auth{Provider: "codex", Metadata: map[string]any{}}
			raw := []byte(`{"model":"gpt-5.4","prompt_cache_key":"explicit-cache","input":"hello"}`)
			req := core.Request{Model: "gpt-5.4", Payload: raw}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
			ctx := helps.WithPayloadFinalizer(t.Context(), helps.NewPayloadFinalizer(cfg, "codex", req.Model, "codex", "", raw, req, opts))
			request, body, err := NewCodexExecutor(cfg).cacheHelperDocWithOptions(ctx, opts.SourceFormat, "http://unused.invalid/responses", req, ojson.NewDoc(raw), auth, opts)
			if mode == config.CodexConvergenceOff {
				if err != nil || request == nil || !strings.Contains(string(body), `"session_id":"first","session_id":"second"`) {
					t.Fatalf("off final raw override changed: %s / %v", body, err)
				}
				return
			}
			if err == nil || request != nil || body != nil || !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("subjectless device lost final duplicate check: request=%v body=%s error=%v", request, body, err)
			}
			local, ok := err.(interface{ IsLocalRequestValidation() bool })
			if !ok || !local.IsLocalRequestValidation() {
				t.Fatalf("final duplicate check lost local error attribution: %T", err)
			}
		})
	}
}

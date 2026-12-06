package helps

import (
	"context"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexReferenceInputProvenanceScopeAndRetry(t *testing.T) {
	const original = `[{"type":"function_call_output","output":"ORPHAN","number":9007199254740993}]`
	const repaired = `[{"type":"message","role":"user","content":"ORPHAN"}]`
	for _, scope := range []string{"oauth", "off", "credential_off", "api_key", "siwc", "other_source", "interceptor_input", "interceptor_other_field", "derived"} {
		t.Run(scope, func(t *testing.T) {
			cfg, auth := identityTestConfig(), identityTestAuth()
			doc := ojson.NewDocString(`{"model":"fixture","input":` + repaired + `}`)
			ctx := translatorcommon.WithResponsesInputCompatibility(t.Context(), original, repaired)
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
			switch scope {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "credential_off":
				auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "synthetic"}
			case "siwc":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc"}
			case "other_source":
				opts.SourceFormat = sdktranslator.FormatClaude
			case "interceptor_input":
				_ = doc.Set("input.0.content", "PLUGIN")
			case "interceptor_other_field":
				_ = doc.Set("model", "PLUGIN")
			}
			raw := doc.Bytes()
			opts.OriginalRequest = raw
			req := core.Request{Payload: raw}
			preparedCtx, working, matching, err := PrepareCodexReferenceInput(ctx, cfg, auth, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			want := doc.Get("input").Raw
			if scope == "oauth" || scope == "interceptor_other_field" || scope == "derived" {
				want = original
			}
			if ojson.GetBytes(working.Payload, "input").Raw != want || ojson.GetBytes(matching.OriginalRequest, "input").Raw != want {
				t.Fatalf("scope/matching mismatch: working=%s original=%s", working.Payload, matching.OriginalRequest)
			}
			if ojson.GetBytes(working.Payload, "model").Raw != doc.Get("model").Raw || string(req.Payload) != string(raw) {
				t.Fatal("restoration changed other fields or manager input")
			}
			if scope == "derived" {
				_, derived, _, err := PrepareCodexReferenceInput(preparedCtx, cfg, auth, req, opts)
				if err != nil || string(derived.Payload) != string(raw) {
					t.Fatal("derived request inherited original public provenance")
				}
			}
			// A later off attempt uses the manager's unchanged request/context.
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			_, retry, _, err := PrepareCodexReferenceInput(ctx, cfg, auth, req, opts)
			if err != nil || string(retry.Payload) != string(raw) {
				t.Fatal("off retry reused an enabled attempt's input")
			}
		})
	}
}

func TestCodexReferenceRequestPolicyScopes(t *testing.T) {
	for _, scope := range []string{"oauth", "off", "api_key", "siwc", "other_provider"} {
		t.Run(scope, func(t *testing.T) {
			cfg, auth := identityTestConfig(), identityTestAuth()
			switch scope {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "synthetic"}
			case "other_provider":
				auth.Provider = "other"
			}
			ctx := translatorcommon.WithCodexRequestPath(context.Background(), translatorcommon.CodexReferenceHTTP)
			ctx, enabled := WithCodexReferenceRequest(ctx, cfg, auth, scope == "siwc", translatorcommon.CodexReferenceWebsocketStream)
			want := translatorcommon.CodexOriginalRequest
			if scope == "oauth" {
				want = translatorcommon.CodexReferenceWebsocketStream
			}
			if enabled != (scope == "oauth") || translatorcommon.CodexRequestPathFromContext(ctx) != want {
				t.Fatalf("scope leaked reference policy: enabled=%t path=%d", enabled, translatorcommon.CodexRequestPathFromContext(ctx))
			}
		})
	}
}

func TestCodexReferenceTranslatedSummaryDefault(t *testing.T) {
	for _, path := range []translatorcommon.CodexRequestPath{translatorcommon.CodexOriginalRequest, translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceCompact, translatorcommon.CodexReferenceWebsocketExecute, translatorcommon.CodexReferenceWebsocketStream} {
		for _, format := range []sdktranslator.Format{sdktranslator.FormatOpenAI, sdktranslator.FormatClaude, sdktranslator.FormatOpenAIResponse} {
			for _, raw := range []string{`{}`, `{"reasoning":{"effort":"none"}}`, `{"reasoning":{"effort":"high","summary":null}}`, `{"reasoning":{"effort":"medium","summary":"detailed"}}`} {
				t.Run(fmt.Sprintf("%d/%s/%s", path, format, raw), func(t *testing.T) {
					doc := ojson.NewDocString(raw)
					beforeEffort, beforeSummary := doc.Get("reasoning.effort").Raw, doc.Get("reasoning.summary").Raw
					ctx := translatorcommon.WithCodexRequestPath(t.Context(), path)
					if err := PrepareCodexReferenceRequestDoc(ctx, doc, []byte(`{}`), format); err != nil {
						t.Fatal(err)
					}
					want := beforeSummary
					if path != translatorcommon.CodexOriginalRequest && path != translatorcommon.CodexReferenceCompact && format != sdktranslator.FormatOpenAIResponse {
						want = `"auto"`
					}
					if doc.Get("reasoning.summary").Raw != want || doc.Get("reasoning.effort").Raw != beforeEffort {
						t.Fatalf("reference wire default changed effort or summary: %s", doc.String())
					}
				})
			}
		}
	}
}

func TestCodexReferenceReasoningTargetAndCiphertext(t *testing.T) {
	for _, target := range []struct {
		url       string
		stripText bool
		dropOther bool
	}{
		{"", true, true}, {"https://chatgpt.com/backend-api/codex", true, true},
		{"https://CHATGPT.com/custom-path", true, true}, {"https://api.openai.com/v1", true, false},
		{"http://127.0.0.1/backend-api/codex", false, false}, {"https://chatgpt.com.evil.test/", false, false},
		{"https://chatgpt.com@other.test/", false, false}, {"%bad-url", false, false},
	} {
		for _, cipher := range []string{"", `"foreign"`, `"gAAAA"`, `" gAAAA"`, `"gAAAA "`, `""`, "null", "42", "{}"} {
			t.Run(fmt.Sprintf("%s/%s", target.url, cipher), func(t *testing.T) {
				doc := ojson.NewDocString(`{"store":false,"input":[{"type":"message","id":"user-id","content":"keep"},{"type":"reasoning","id":"reasoning-id","content":[{"type":"reasoning_text","text":"private"}],"summary":[],"opaque":9007199254740993}]}`)
				if cipher != "" {
					_ = doc.SetRaw("input.1.encrypted_content", cipher)
				}
				if err := PrepareCodexReferenceReasoningDoc(doc, target.url); err != nil {
					t.Fatal(err)
				}
				dropped := target.dropOther && (cipher == `"foreign"` || cipher == `" gAAAA"`)
				if dropped {
					if len(doc.Get("input").Array()) != 1 {
						t.Fatalf("foreign reasoning item retained: %s", doc.String())
					}
					return
				}
				item := doc.Get("input.1")
				if !item.Exists() || item.Get("content").Exists() == target.stripText || item.Get("summary").Raw != "[]" || item.Get("opaque").Raw != "9007199254740993" || item.Get("id").String() != "reasoning-id" || item.Get("encrypted_content").Raw != cipher {
					t.Fatalf("reference reasoning field contract differs: %s", doc.String())
				}
				if doc.Get("input.0.id").String() != "user-id" {
					t.Fatalf("unrelated input was changed: %s", doc.String())
				}
			})
		}
	}
}

func TestCodexReferenceInstructionPresence(t *testing.T) {
	for _, path := range []translatorcommon.CodexRequestPath{translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceCompact, translatorcommon.CodexReferenceWebsocketExecute, translatorcommon.CodexReferenceWebsocketStream} {
		for _, value := range []string{"", "null", `""`, "false", "{}", "[]", "5"} {
			doc := ojson.NewDocString(`{}`)
			if value != "" {
				_ = doc.SetRaw("instructions", value)
			}
			ctx := translatorcommon.WithCodexRequestPath(context.Background(), path)
			PrepareCodexReferenceInstructionsDoc(ctx, doc, []byte(`{"messages":[{"role":"system","content":" first "},{"role":"SYSTEM","content":"second"},{"role":"user","content":"ignore"}]}`))
			want := value
			if value == "" && path == translatorcommon.CodexReferenceHTTP {
				want = `"first\nsecond"`
			} else if value == "" && path == translatorcommon.CodexReferenceWebsocketExecute {
				want = `""`
			}
			if got := doc.Get("instructions"); got.Raw != want || got.Exists() != (want != "") {
				t.Errorf("path=%d input=%s instructions=%s want=%s", path, value, got.Raw, want)
			}
		}
	}
}

package helps

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func requireWebsocketCallerValidation(t *testing.T, err error, status int) {
	t.Helper()
	var validation *core.WebsocketRequestValidationError
	if !errors.As(err, &validation) || validation.StatusCode() != status || !validation.IsRequestScoped() {
		t.Fatalf("error = %v, want request-scoped websocket validation with status %d", err, status)
	}
}

func TestCodexReferenceWebsocketCallerScope(t *testing.T) {
	for _, scope := range []string{"oauth", "off", "credential_off", "api_key", "actual_siwc", "siwc_codex_header", "siwc_codex_context", "siwc_metadata_only", "other_source", "not_websocket", "no_caller"} {
		t.Run(scope, func(t *testing.T) {
			cfg, auth := identityTestConfig(), identityTestAuth()
			raw := []byte(`{"type":"response.create","input":[]}`)
			payload := []byte(`{"model":"working-model","input":[],"stream":true}`)
			ctx := core.WithWebsocketCallerRequest(t.Context(), raw)
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: payload}
			wantValidation := scope == "oauth" || scope == "siwc_codex_header" || scope == "siwc_codex_context" || scope == "siwc_metadata_only"
			switch scope {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "credential_off":
				auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "local-test-key"}
			case "actual_siwc", "siwc_codex_header", "siwc_codex_context":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "local-test-siwc"}
				if scope == "siwc_codex_header" {
					opts.Headers = http.Header{"User-Agent": {"codex_cli_rs/test"}}
				} else if scope == "siwc_codex_context" {
					ctx = coreauth.WithCodexClientRequest(ctx, true)
				}
				if got := coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers); got != (scope == "actual_siwc") {
					t.Fatalf("actual SIWC fixture branch = %t", got)
				}
			case "siwc_metadata_only":
				auth.Metadata["siwc"] = map[string]any{"access_token": "local-test-siwc"}
			case "other_source":
				opts.SourceFormat = sdktranslator.FormatClaude
			case "no_caller":
				ctx = t.Context()
			}
			if scope != "not_websocket" {
				ctx = core.WithDownstreamWebsocket(ctx)
			}
			prepared, preparedOpts, err := PrepareCodexReferenceWebsocketCaller(ctx, cfg, auth, core.Request{Model: "working-model", Payload: payload}, opts)
			if wantValidation {
				requireWebsocketCallerValidation(t, err, http.StatusBadRequest)
			} else if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(prepared.Payload, payload) || !bytes.Equal(preparedOpts.OriginalRequest, payload) || string(raw) != `{"type":"response.create","input":[]}` {
				t.Fatal("scope check mutated the caller, working payload, or rule source")
			}
		})
	}
}

func TestCodexReferenceWebsocketCallerRootModel(t *testing.T) {
	for _, model := range []struct{ name, raw string }{{"missing", ""}, {"empty", `""`}, {"whitespace", `"  "`}, {"null", "null"}} {
		t.Run(model.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"type":"response.create","input":[]}`)
			if model.raw != "" {
				_ = doc.SetRaw("model", model.raw)
			}
			raw := doc.Bytes()
			before := bytes.Clone(raw)
			payload := []byte(`{"model":"prior-valid-model","input":[],"stream":true}`)
			ctx := core.WithWebsocketCallerRequest(core.WithDownstreamWebsocket(t.Context()), raw)
			prepared, opts, err := PrepareCodexReferenceWebsocketCaller(ctx, identityTestConfig(), identityTestAuth(), core.Request{Payload: payload}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: payload})
			requireWebsocketCallerValidation(t, err, http.StatusBadRequest)
			if !bytes.Equal(raw, before) || !bytes.Equal(prepared.Payload, payload) || !bytes.Equal(opts.OriginalRequest, payload) {
				t.Fatal("rejected root mutated request state")
			}
		})
	}
}

func TestCodexReferenceWebsocketCallerRootInput(t *testing.T) {
	for _, input := range []struct{ name, raw string }{{"missing", ""}, {"null", "null"}, {"string", `"caller text"`}, {"object", `{"opaque":9007199254740993}`}, {"array", "[]"}, {"number", "42"}, {"boolean", "false"}} {
		t.Run(input.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"type":"response.create","model":"working-model","instructions":null,"metadata":{"opaque":9007199254740993}}`)
			if input.raw != "" {
				_ = doc.SetRaw("input", input.raw)
			}
			raw := doc.Bytes()
			before := bytes.Clone(raw)
			workingDoc := ojson.NewDoc(raw)
			_ = workingDoc.Delete("type")
			_ = workingDoc.Set("stream", true)
			payload := workingDoc.Bytes()
			payloadBefore := bytes.Clone(payload)
			ctx := core.WithWebsocketCallerRequest(core.WithDownstreamWebsocket(t.Context()), raw)
			prepared, opts, err := PrepareCodexReferenceWebsocketCaller(ctx, identityTestConfig(), identityTestAuth(), core.Request{Payload: payload}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: payload})
			if err != nil {
				t.Fatal(err)
			}
			want := input.raw
			if want == "" {
				want = "[]"
			}
			if got := ojson.GetBytes(prepared.Payload, "input").Raw; got != want {
				t.Fatalf("input = %s, want %s", got, want)
			}
			if !bytes.Equal(opts.OriginalRequest, prepared.Payload) || !bytes.Equal(raw, before) || !bytes.Equal(payload, payloadBefore) {
				t.Fatal("rule source is not synchronized or caller/manager input was mutated")
			}
			if ojson.GetBytes(prepared.Payload, "metadata.opaque").Raw != "9007199254740993" || ojson.GetBytes(prepared.Payload, "instructions").Raw != "null" || !ojson.GetBytes(prepared.Payload, "stream").Bool() {
				t.Fatal("unrelated fields changed")
			}
		})
	}
}

func TestCodexReferenceWebsocketCallerSuccessorInput(t *testing.T) {
	for _, kind := range []string{"previous", "append"} {
		for _, input := range []struct{ name, raw string }{{"missing", ""}, {"null", "null"}, {"string", `"text"`}, {"object", "{}"}, {"number", "42"}, {"boolean", "false"}, {"array", "[]"}} {
			t.Run(kind+"/"+input.name, func(t *testing.T) {
				doc := ojson.NewDocString(`{"type":"response.create"}`)
				if kind == "previous" {
					_ = doc.Set("previous_response_id", "resp-owner")
				} else {
					_ = doc.Set("type", "response.append")
				}
				if input.raw != "" {
					_ = doc.SetRaw("input", input.raw)
				}
				raw := doc.Bytes()
				before := bytes.Clone(raw)
				working := ojson.NewDoc(raw)
				_ = working.Delete("type")
				_ = working.Set("model", "inherited-working-model")
				payload := working.Bytes()
				ctx := core.WithWebsocketCallerRequest(core.WithDownstreamWebsocket(t.Context()), raw)
				prepared, opts, err := PrepareCodexReferenceWebsocketCaller(ctx, identityTestConfig(), identityTestAuth(), core.Request{Payload: payload}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: payload})
				if input.raw == "[]" {
					if err != nil || ojson.GetBytes(prepared.Payload, "model").String() != "inherited-working-model" {
						t.Fatalf("missing successor model did not retain working inheritance: %s, %v", prepared.Payload, err)
					}
				} else {
					requireWebsocketCallerValidation(t, err, http.StatusBadRequest)
				}
				if !bytes.Equal(raw, before) || !bytes.Equal(prepared.Payload, payload) || !bytes.Equal(opts.OriginalRequest, payload) {
					t.Fatal("successor validation mutated caller or rule source")
				}
			})
		}
	}
}

func TestCodexReferenceWebsocketCallerEmptySuccessorModel(t *testing.T) {
	for _, source := range []string{"explicit", "inherited"} {
		for _, model := range []struct{ name, raw string }{{"empty", `""`}, {"whitespace", `"  "`}, {"null", "null"}} {
			for _, generation := range []struct{ name, raw string }{{"missing", ""}, {"true", "true"}, {"prewarm", "false"}} {
				t.Run(source+"/"+model.name+"/"+generation.name, func(t *testing.T) {
					doc := ojson.NewDocString(`{"type":"response.create","previous_response_id":"resp-owner","input":[]}`)
					if source == "explicit" {
						_ = doc.SetRaw("model", model.raw)
					}
					if generation.raw != "" {
						_ = doc.SetRaw("generate", generation.raw)
					}
					raw := doc.Bytes()
					before := bytes.Clone(raw)
					working := ojson.NewDoc(raw)
					_ = working.Delete("type")
					_ = working.Set("model", "prior-valid-model")
					payload := working.Bytes()
					payloadBefore := bytes.Clone(payload)
					ctx := core.WithDownstreamWebsocket(t.Context())
					if source == "inherited" {
						ctx = core.WithWebsocketCallerRequest(ctx, raw, model.raw)
					} else {
						ctx = core.WithWebsocketCallerRequest(ctx, raw)
					}
					prepared, opts, err := PrepareCodexReferenceWebsocketCaller(ctx, identityTestConfig(), identityTestAuth(), core.Request{Payload: payload}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: payload})
					if generation.raw != "false" {
						requireWebsocketCallerValidation(t, err, http.StatusBadGateway)
					} else {
						if err != nil || ojson.GetBytes(prepared.Payload, "model").Raw != model.raw || !bytes.Equal(opts.OriginalRequest, prepared.Payload) {
							t.Fatalf("prewarm did not retain empty model and rule source: %s / %s, %v", prepared.Payload, opts.OriginalRequest, err)
						}
						events, errEvents := codexrequest.BuildResponsesPrewarmEvents(prepared.Payload)
						if errEvents != nil || len(events) != 2 {
							t.Fatalf("prewarm events = %q, error = %v", events, errEvents)
						}
						for _, event := range events {
							if ojson.GetBytes(event, "response.model").Exists() {
								t.Fatalf("empty prewarm model was synthesized: %s", event)
							}
						}
						if ojson.GetBytes(events[1], "type").String() != "response.completed" || ojson.GetBytes(events[1], "response.status").String() != "completed" {
							t.Fatalf("prewarm lacks completed terminal: %s", events[1])
						}
					}
					if !bytes.Equal(raw, before) || !bytes.Equal(payload, payloadBefore) {
						t.Fatal("caller or manager payload was mutated")
					}
				})
			}
		}
	}
}

func TestCodexReferenceWebsocketCallerRuleSourceAndInterceptor(t *testing.T) {
	for _, scenario := range []string{"distinct_rule_source", "interceptor_input", "explicit_model_overrides_inherited"} {
		t.Run(scenario, func(t *testing.T) {
			raw := []byte(`{"type":"response.create","model":"working-model"}`)
			payload := []byte(`{"model":"working-model","stream":true}`)
			original := []byte(`{"model":"caller-original","metadata":{"marker":"keep"}}`)
			if scenario == "interceptor_input" {
				payload = []byte(`{"model":"working-model","input":[{"role":"user","content":"interceptor"}]}`)
			} else if scenario == "explicit_model_overrides_inherited" {
				raw = []byte(`{"type":"response.create","model":"explicit-model","previous_response_id":"resp-owner","input":[]}`)
				payload = []byte(`{"model":"explicit-model","previous_response_id":"resp-owner","input":[]}`)
			}
			before, originalBefore := bytes.Clone(raw), bytes.Clone(original)
			ctx := core.WithWebsocketCallerRequest(core.WithDownstreamWebsocket(t.Context()), raw, "null")
			prepared, opts, err := PrepareCodexReferenceWebsocketCaller(ctx, identityTestConfig(), identityTestAuth(), core.Request{Payload: payload}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: original})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(opts.OriginalRequest, originalBefore) || !bytes.Equal(original, originalBefore) || !bytes.Equal(raw, before) {
				t.Fatal("distinct rule source or borrowed caller bytes were mutated")
			}
			if scenario == "distinct_rule_source" {
				if got := ojson.GetBytes(prepared.Payload, "input").Raw; got != "[]" {
					t.Fatalf("missing root input = %s, want []", got)
				}
			} else if !bytes.Equal(prepared.Payload, payload) {
				t.Fatalf("explicit current request field was overwritten: %s", prepared.Payload)
			}
		})
	}
}

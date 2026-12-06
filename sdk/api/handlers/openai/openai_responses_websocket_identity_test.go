package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

const identityHistoryCall = `{"type":"function_call","call_id":"shared-call","name":"lookup","arguments":"{}"}`

func identityHistoryPayload(output string) []byte {
	if output == "" {
		return []byte(`{"model":"gpt-5.4","input":[` + identityHistoryCall + `]}`)
	}
	return []byte(fmt.Sprintf(`{"model":"gpt-5.4","input":[%s,{"type":"function_call_output","call_id":"shared-call","output":%q}]}`, identityHistoryCall, output))
}

func identityHistoryRetain(t *testing.T, key string) {
	t.Helper()
	retainResponsesWebsocketToolCaches(key)
	t.Cleanup(func() { releaseResponsesWebsocketToolCaches(key) })
}

func identityHistorySeed(key, output string) {
	_, turn := prepareResponsesWebsocketFallbackTurn(key, identityHistoryPayload(output))
	turn.commit()
}

func TestCodexIdentityWebsocketHistoryPluginBoundary(t *testing.T) {
	for _, tc := range []struct {
		name          string
		legacyOutput  string
		scopedOutput  string
		original      []byte
		mutation      string
		wantConflict  bool
		wantOwnOutput bool
	}{
		{name: "legacy_insert_non_input_plugin", legacyOutput: "PRIVATE_LEGACY", original: identityHistoryPayload(""), mutation: "other"},
		{name: "legacy_drop_restores_scoped_call", scopedOutput: "OWN_SCOPED", original: identityHistoryPayload(""), mutation: "other", wantOwnOutput: true},
		{name: "legacy_insert_plugin_changes_input", legacyOutput: "PRIVATE_LEGACY", original: identityHistoryPayload(""), mutation: "append", wantConflict: true},
		{name: "legacy_drop_plugin_changes_input", original: identityHistoryPayload(""), mutation: "append", wantConflict: true},
		{name: "legacy_insert_plugin_deletes_input", legacyOutput: "PRIVATE_LEGACY", original: identityHistoryPayload(""), mutation: "delete", wantConflict: true},
		{name: "legacy_unchanged_plugin_changes_input", original: identityHistoryPayload("OWN_SCOPED"), mutation: "append", wantOwnOutput: true},
		{name: "legacy_unchanged_plugin_deletes_input", original: identityHistoryPayload("OWN_SCOPED"), mutation: "delete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := t.Name()
			identityHistoryRetain(t, session)
			if tc.legacyOutput != "" {
				identityHistorySeed(session, tc.legacyOutput)
			}
			history := &websocketIdentityHistorySlot{}
			defer history.close()
			key := "codex-owner:fixture-owner:" + session
			history.activate().retain(key)
			if tc.scopedOutput != "" {
				identityHistorySeed(key, tc.scopedOutput)
			}
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, tc.original)
			prepare, turn := history.preparation(session, tc.original, legacy, legacyTurn)
			doc := ojson.NewDoc(legacy)
			var errMutation error
			switch tc.mutation {
			case "other":
				errMutation = doc.Set("metadata.plugin_marker", "preserve-plugin-value")
			case "append":
				errMutation = doc.SetRaw("input.-1", `{"role":"user","content":"PLUGIN_MESSAGE"}`)
			case "delete":
				errMutation = doc.Delete("input")
			}
			if errMutation != nil {
				t.Fatal(errMutation)
			}
			result, errPrepare := prepare("fixture-owner", doc.Bytes(), false)
			if tc.wantConflict {
				var conflict *websocketHistoryConflictError
				if !errors.As(errPrepare, &conflict) || conflict.StatusCode() != http.StatusBadRequest || !conflict.IsRequestScoped() || result != nil {
					t.Fatalf("expected request-scoped pre-send conflict, result=%s err=%v", result, errPrepare)
				}
				t.Log("expected_rejection: post-auth plugin changed already repaired input; no transport involved")
				return
			}
			if errPrepare != nil {
				t.Fatal(errPrepare)
			}
			if bytes.Contains(result, []byte("PRIVATE_LEGACY")) {
				t.Fatalf("unscoped cached data survived scoped preparation: %s", result)
			}
			if bytes.Contains(result, []byte("OWN_SCOPED")) != tc.wantOwnOutput {
				t.Fatalf("scoped tool data mismatch: %s", result)
			}
			if tc.mutation == "other" && ojson.GetBytes(result, "metadata.plugin_marker").String() != "preserve-plugin-value" {
				t.Fatalf("plugin field was lost while restoring only input: %s", result)
			}
			if tc.mutation == "append" && !bytes.Contains(result, []byte("PLUGIN_MESSAGE")) {
				t.Fatalf("unchanged legacy input caused plugin input to be discarded: %s", result)
			}
			if tc.mutation == "delete" && ojson.GetBytes(result, "input").Exists() {
				t.Fatalf("deleted plugin input was restored: %s", result)
			}
			continuation, errContinuation := turn.identityPreparedRequest(legacy)
			if errContinuation != nil || ojson.GetBytes(continuation, "input").Raw != ojson.GetBytes(result, "input").Raw {
				t.Fatalf("continuation input differs from scoped preparation: %s err=%v", continuation, errContinuation)
			}
			if ojson.GetBytes(continuation, "metadata.plugin_marker").Exists() {
				t.Fatal("continuation copied non-input plugin fields into internal history")
			}
		})
	}
}

func TestCodexIdentityWebsocketHistoryReentry(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) { testCodexIdentityWebsocketHistoryReentry(t, mode) })
	}
}

func testCodexIdentityWebsocketHistoryReentry(t *testing.T, mode config.CodexConvergenceMode) {
	for _, changedSubject := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed_subject_%t", changedSubject), func(t *testing.T) {
			session := t.Name()
			identityHistoryRetain(t, session)
			identityHistorySeed(session, "PRIVATE_LEGACY")
			history := &websocketIdentityHistorySlot{}
			defer history.close()
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = mode
			authA := &coreauth.Auth{ID: "stable-file", Provider: "codex", Metadata: map[string]any{"account_id": "account-A", "chatgpt_user_id": "user-A", "access_token": "token-A"}}
			authNext := authA.Clone()
			authNext.Metadata["access_token"] = "rotated-token"
			if changedSubject {
				authNext.Metadata["account_id"] = "account-B"
			}
			opts := core.Options{Metadata: map[string]any{core.CallerScopeMetadataKey: "verified-caller"}}
			ownerOf := func(auth *coreauth.Auth) string {
				t.Helper()
				owner := ""
				ctx := core.WithWebsocketHistoryPreparation(t.Context(), func(value string, payload []byte, _ bool) ([]byte, error) {
					owner = value
					return payload, nil
				})
				_, _, _, errPrepare := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, auth, core.Request{Payload: []byte(`{"input":[]}`)}, opts)
				if errPrepare != nil || owner == "" {
					t.Fatalf("missing component owner: %q %v", owner, errPrepare)
				}
				return owner
			}
			ownerA, ownerNext := ownerOf(authA), ownerOf(authNext)
			if (ownerA != ownerNext) != changedSubject {
				t.Fatal("owner changed for token-only rotation or failed to change with account")
			}
			history.activate().retain("codex-owner:" + ownerA + ":" + session)
			identityHistorySeed("codex-owner:"+ownerA+":"+session, "PRIVATE_A")
			if changedSubject {
				history.activate().retain("codex-owner:" + ownerNext + ":" + session)
				identityHistorySeed("codex-owner:"+ownerNext+":"+session, "PRIVATE_B")
			}
			original := identityHistoryPayload("")
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
			prepare, holder := history.preparation(session, original, legacy, legacyTurn)
			calls := 0
			ctx := core.WithWebsocketHistoryPreparation(t.Context(), func(owner string, payload []byte, native bool) ([]byte, error) {
				calls++
				return prepare(owner, payload, native)
			})
			request := core.Request{Payload: legacy}
			inner, preparedA, preparedOpts, errPrepare := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, authA, request, opts)
			if errPrepare != nil || !bytes.Contains(preparedA.Payload, []byte("PRIVATE_A")) {
				t.Fatalf("first owner was not prepared: %s %v", preparedA.Payload, errPrepare)
			}
			if core.WebsocketHistoryPreparationFromContext(inner) != nil || !bytes.Equal(preparedA.Payload, preparedOpts.OriginalRequest) {
				t.Fatal("local callback was not cleared or original request did not match prepared base")
			}
			_, nested, _, errNested := helps.PrepareCodexIdentityWebsocketHistory(inner, cfg, authA, preparedA, preparedOpts)
			if errNested != nil || calls != 1 || !bytes.Equal(nested.Payload, preparedA.Payload) {
				t.Fatal("recursive executor preparation reran the callback")
			}
			// The manager re-enters with its original context and pre-preparation request after a refresh.
			_, preparedNext, _, errNext := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, authNext, request, opts)
			if errNext != nil || calls != 2 || bytes.Contains(preparedNext.Payload, []byte("PRIVATE_LEGACY")) {
				t.Fatalf("reentry did not rebuild from original provenance: %s %v", preparedNext.Payload, errNext)
			}
			want := "PRIVATE_A"
			if changedSubject {
				want = "PRIVATE_B"
				if bytes.Contains(preparedNext.Payload, []byte("PRIVATE_A")) {
					t.Fatal("changed subject retained first owner's cached tool output")
				}
			}
			if !bytes.Contains(preparedNext.Payload, []byte(want)) || !bytes.Contains(request.Payload, []byte("PRIVATE_LEGACY")) {
				t.Fatalf("owner-scoped reentry or immutable base mismatch: %s", preparedNext.Payload)
			}
			holder.recordResponse([]byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"next-call","name":"lookup","arguments":"{}"}}`))
			holder.commit()
			if _, exists := defaultWebsocketToolCallCache.get("codex-owner:"+ownerNext+":"+session, "next-call"); !exists {
				t.Fatal("response and commit did not follow the final prepared owner")
			}
			if changedSubject {
				if _, exists := defaultWebsocketToolCallCache.get("codex-owner:"+ownerA+":"+session, "next-call"); exists {
					t.Fatal("final response committed into the abandoned owner's cache")
				}
			}
			t.Logf("component_reentry callback_calls=%d changed_subject=%t same_file=true transport_requests=0", calls, changedSubject)
		})
	}
}

func TestCodexIdentityWebsocketHistoryDuplicateInputBoundary(t *testing.T) {
	for _, spelling := range []struct{ name, key string }{{"exact", `"input"`}, {"case", `"INPUT"`}, {"escaped", `"i\u006eput"`}} {
		for _, stage := range []string{"original_and_legacy", "original", "legacy", "current"} {
			t.Run(spelling.name+"/"+stage, func(t *testing.T) {
				session := t.Name()
				identityHistoryRetain(t, session)
				identityHistorySeed(session, "PRIVATE_LEGACY")
				history := &websocketIdentityHistorySlot{}
				defer history.close()
				duplicate := []byte(fmt.Sprintf(`{"model":"gpt-5.4","input":[{"role":"user","content":"shadowed"}],%s:[%s]}`, spelling.key, identityHistoryCall))
				original := identityHistoryPayload("OWN_OUTPUT")
				legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
				current := legacy
				switch stage {
				case "original_and_legacy":
					original = duplicate
					legacy, legacyTurn = prepareResponsesWebsocketFallbackTurn(session, original)
					current = legacy
					if !bytes.Contains(legacy, []byte("PRIVATE_LEGACY")) {
						t.Fatalf("fixture did not exercise legacy last-key repair: %s", legacy)
					}
				case "original":
					original = duplicate
				case "legacy":
					legacy = duplicate
				case "current":
					current = duplicate
				}
				prepare, _ := history.preparation(session, original, legacy, legacyTurn)
				result, errPrepare := prepare("other-owner", current, false)
				var scoped interface{ IsRequestScoped() bool }
				var status interface{ StatusCode() int }
				if !errors.As(errPrepare, &scoped) || !scoped.IsRequestScoped() || !errors.As(errPrepare, &status) || status.StatusCode() != http.StatusBadRequest || result != nil {
					t.Fatalf("duplicate input requires request-scoped HTTP 400: result=%s err=%v", result, errPrepare)
				}
			})
		}
	}
}

func TestCodexIdentityWebsocketHistorySingleInputAlias(t *testing.T) {
	for _, spelling := range []struct{ name, key string }{{"canonical", `"input"`}, {"title", `"Input"`}, {"upper", `"INPUT"`}, {"escaped", `"i\u006eput"`}} {
		t.Run(spelling.name, func(t *testing.T) {
			session := t.Name()
			identityHistoryRetain(t, session)
			identityHistorySeed(session, "PRIVATE_LEGACY")
			history := &websocketIdentityHistorySlot{}
			defer history.close()
			original := []byte(fmt.Sprintf(`{"model":"gpt-5.4",%s:[%s],"metadata":{"keep":"unchanged"}}`, spelling.key, identityHistoryCall))
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
			prepare, turn := history.preparation(session, original, legacy, legacyTurn)
			result, errPrepare := prepare("other-owner", legacy, false)
			if errPrepare != nil || bytes.Contains(result, []byte("PRIVATE_LEGACY")) {
				t.Fatalf("single input alias leaked legacy output or was rejected: %s %v", result, errPrepare)
			}
			input, _, valid := parseResponsesWebsocketRepairRequest(result)
			if !valid || len(input.Array()) != 0 || ojson.GetBytes(result, "metadata.keep").String() != "unchanged" {
				t.Fatalf("single input alias lost established parsing semantics: %s", result)
			}
			continuation, errContinuation := turn.identityPreparedRequest(legacy)
			continuationInput, _, validContinuation := parseResponsesWebsocketRepairRequest(continuation)
			if errContinuation != nil || !validContinuation || continuationInput.Raw != input.Raw || bytes.Contains(continuation, []byte("PRIVATE_LEGACY")) {
				t.Fatalf("continuation retained stale alias contents: %s %v", continuation, errContinuation)
			}
		})
	}
}

func TestCodexIdentityWebsocketHistoryOutsideScope(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) { testCodexIdentityWebsocketHistoryOutsideScope(t, mode) })
	}
}

func testCodexIdentityWebsocketHistoryOutsideScope(t *testing.T, mode config.CodexConvergenceMode) {
	for _, branch := range []string{"off", "api_key", "actual_siwc", "mixed_siwc_outer_oauth"} {
		t.Run(branch, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = mode
			auth := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account-A", "access_token": "outer-token"}}
			opts := core.Options{Headers: make(http.Header)}
			switch branch {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "fixture-key"}
			case "actual_siwc", "mixed_siwc_outer_oauth":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-token", "account_id": "siwc-account"}
				if branch == "mixed_siwc_outer_oauth" {
					opts.Headers.Set("User-Agent", "codex_cli_rs/0.77.0")
				}
			}
			calls := 0
			ctx := core.WithWebsocketHistoryPreparation(context.Background(), func(_ string, payload []byte, _ bool) ([]byte, error) {
				calls++
				return payload, nil
			})
			payload := []byte(`{"input":[]}`)
			_, prepared, _, errPrepare := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, auth, core.Request{Payload: payload}, opts)
			if errPrepare != nil || !bytes.Equal(prepared.Payload, payload) {
				t.Fatal("scope decision modified the request unexpectedly")
			}
			want := 0
			if branch == "mixed_siwc_outer_oauth" {
				want = 1
			}
			if calls != want {
				t.Fatalf("callback calls=%d want=%d actual_siwc=%t", calls, want, coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers))
			}
		})
	}
}

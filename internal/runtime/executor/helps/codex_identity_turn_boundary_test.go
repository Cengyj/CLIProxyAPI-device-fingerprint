package helps

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexIdentityTurnDuplicateFirstMemberBecomesUnique(t *testing.T) {
	// The account-A/user-A vectors come from independent SHA-256 calculations.
	for _, tc := range []struct {
		name, raw, field, want string
	}{
		{"different", `{"session_id":"a","session_id":"b"}`, "session_id", `"a-2fa3998b9ba17566"`},
		{"same", `{"session_id":"a","session_id":"a"}`, "session_id", `"a-2fa3998b9ba17566"`},
		{"escaped_second", `{"session_id":"a","session_\u0069d":"b"}`, "session_id", `"a-2fa3998b9ba17566"`},
		{"escaped_first", `{"session_\u0069d":"a","session_id":"b"}`, "session_id", `"a-2fa3998b9ba17566"`},
		{"installation", `{"installation_id":"one","installation_id":"two"}`, "installation_id", `"6b185ee7-0e21-4b70-b3d2-24d11d9e5137"`},
		{"thread", `{"thread_id":"a","thread_id":"b"}`, "thread_id", `"a-2fa3998b9ba17566"`},
		{"window", `{"window_id":"a","window_id":"b"}`, "window_id", `"a-2fa3998b9ba17566"`},
		{"turn", `{"turn_id":"original","turn_id":"later"}`, "turn_id", `"original"`},
		{"precise_time", `{"turn_started_at_unix_ms":9007199254740993,"turn_started_at_unix_ms":2}`, "turn_started_at_unix_ms", `9007199254740993`},
		{"history", `{"parent_thread_id":"first-parent","parent_thread_id":"later-parent"}`, "parent_thread_id", `"first-parent"`},
		{"cache", `{"prompt_cache_key":"first-cache","prompt_cache_key":"later-cache"}`, "prompt_cache_key", `"first-cache"`},
		{"fork_thread", `{"forked_from_thread_id":"first-parent","forked_from_thread_id":"later-parent"}`, "forked_from_thread_id", `"first-parent"`},
		{"fork", `{"forked_from_id":"first-parent","forked_from_id":"later-parent"}`, "forked_from_id", `"first-parent"`},
		{"agent_name", `{"agent_name":"first-agent","agent_name":"later-agent"}`, "agent_name", `"first-agent"`},
		{"subagent_kind", `{"subagent_kind":"thread_spawn","subagent_kind":"other"}`, "subagent_kind", `"thread_spawn"`},
		{"null_first", `{"session_id":null,"session_id":"b"}`, "session_id", `null`},
		{"empty_first", `{"session_id":"","session_id":"b"}`, "session_id", `""`},
	} {
		for _, ws := range []bool{false, true} {
			name := tc.name + "/http"
			if ws {
				name = tc.name + "/websocket"
			}
			t.Run(name, func(t *testing.T) {
				doc := ojson.NewDocString(`{"client_metadata":{}}`)
				if errSet := doc.Set("client_metadata.x-codex-turn-metadata", tc.raw); errSet != nil {
					t.Fatal(errSet)
				}
				prepare := PrepareCodexIdentity
				if ws {
					prepare = PrepareCodexWebsocketIdentity
				}
				snapshot, errPrepare := prepare(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, doc.Bytes(), doc)
				if errPrepare != nil {
					t.Fatal(errPrepare)
				}
				raw := doc.Get("client_metadata.x-codex-turn-metadata").String()
				count := 0
				ojson.Parse(raw).ForEach(func(key, value ojson.Result) bool {
					if key.String() == tc.field {
						count++
						if value.Raw != tc.want {
							t.Fatalf("first source was not retained or correctly mapped: got %s want %s", value.Raw, tc.want)
						}
					}
					return true
				})
				if count != 1 {
					t.Fatalf("an ambiguous original identity survived: %s", raw)
				}
				if errFinal := CheckCodexIdentityFinal(snapshot, doc.Bytes()); errFinal != nil {
					t.Fatal(errFinal)
				}
			})
		}
	}
}

func TestCodexIdentityTurnOpaqueExtensionsKeepLexicalValues(t *testing.T) {
	for _, raw := range []string{
		`{"unknown":9007199254740993,"unknown":9007199254740995}`,
		`{"unknown":1,"unkn\u006fwn":2}`,
		`{"extension":{"session_id":"opaque-one","session_id":"opaque-two","value":1e1000,"value":9007199254740993}}`,
		`{"arguments":"{\"session_id\":\"literal-one\",\"session_id\":\"literal-two\"}"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			doc := ojson.NewDocString(`{"client_metadata":{}}`)
			if errSet := doc.Set("client_metadata.x-codex-turn-metadata", raw); errSet != nil {
				t.Fatal(errSet)
			}
			snapshot, errPrepare := PrepareCodexIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, doc.Bytes(), doc)
			if errPrepare != nil || doc.Get("client_metadata.x-codex-turn-metadata").String() != raw {
				t.Fatalf("opaque extension was rejected or changed: %s / %v", doc.String(), errPrepare)
			}
			before := doc.String()
			if errFinal := CheckCodexIdentityFinal(snapshot, doc.Bytes()); errFinal != nil || doc.String() != before {
				t.Fatalf("final validation changed opaque extension: %v", errFinal)
			}
		})
	}

	raw := `{"session_id":"a","session_\u0069d":"b","unknown":9007199254740993,"unknown":1e1000,"nested":{"turn_id":"one","turn_id":"two"}}`
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	result, _, errProject := snapshot.projectTurn(raw)
	if errProject != nil || !strings.Contains(result, `"unknown":9007199254740993,"unknown":1e1000`) || !strings.Contains(result, `"nested":{"turn_id":"one","turn_id":"two"}`) {
		t.Fatalf("normalizing known members altered unrelated lexical content: %s / %v", result, errProject)
	}
}

func TestCodexIdentityTurnHeaderSelectsFirstValue(t *testing.T) {
	headers := http.Header{"X-Codex-Turn-Metadata": []string{
		`{"session_id":"a","session_id":"b","unknown":1,"unknown":2}`,
		`{"session_id":"unused","session_id":"unused-other"}`,
	}}
	snapshot, doc := identityTestPrepare(t, `{}`, headers)
	req := (&http.Request{Header: headers.Clone()}).WithContext(WithCodexIdentity(t.Context(), snapshot))
	ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", doc.Bytes())
	values := req.Header.Values("X-Codex-Turn-Metadata")
	if len(values) != 1 || ojson.Get(values[0], "session_id").String() != "a-2fa3998b9ba17566" || strings.Contains(values[0], "unused") || !strings.Contains(values[0], `"unknown":1,"unknown":2`) {
		t.Fatalf("selected first value was not uniquely projected: %v", values)
	}
	if errFinal := CheckCodexIdentityFinalHeaders(req.Context(), req.Header); errFinal != nil {
		t.Fatal(errFinal)
	}
}

func TestCodexIdentityFinalTurnValidationNeverRepairsOperatorValues(t *testing.T) {
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	ctx := WithCodexIdentity(t.Context(), snapshot)
	for _, tc := range []struct {
		name, raw string
		reject    bool
	}{
		{"identity", `{"session_id":"operator-one","session_id":"operator-two"}`, true},
		{"escaped_identity", `{"session_id":"operator-one","session_\u0069d":"operator-two"}`, true},
		{"turn", `{"turn_id":"operator-one","turn_id":"operator-two"}`, true},
		{"history", `{"parent_thread_id":"operator-one","parent_thread_id":"operator-two"}`, true},
		{"unknown", `{"unknown":1,"unknown":2}`, false},
		{"nested", `{"extension":{"session_id":"opaque-one","session_id":"opaque-two"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"client_metadata":{}}`)
			if errSet := doc.Set("client_metadata.x-codex-turn-metadata", tc.raw); errSet != nil {
				t.Fatal(errSet)
			}
			before := doc.String()
			errBody := CheckCodexIdentityFinal(snapshot, doc.Bytes())
			headers := http.Header{"X-Codex-Turn-Metadata": []string{`{"session_id":"valid"}`, tc.raw}}
			errHeaders := CheckCodexIdentityFinalHeaders(ctx, headers)
			if (errBody != nil) != tc.reject || (errHeaders != nil) != tc.reject || doc.String() != before || headers.Values("X-Codex-Turn-Metadata")[1] != tc.raw {
				t.Fatalf("operator final value changed or wrong validation scope: body=%v header=%v raw=%s", errBody, errHeaders, doc.String())
			}
		})
	}
}

func TestCodexIdentitySeparatorSubjectsKeepIndependentHistoryOwners(t *testing.T) {
	first := &coreauth.Auth{ID: "same-file", Provider: "codex", Metadata: map[string]any{"account_id": "a\x1fb", "chatgpt_user_id": "c"}}
	second := &coreauth.Auth{ID: "same-file", Provider: "codex", Metadata: map[string]any{"account_id": "a", "chatgpt_user_id": "b\x1fc"}}
	cfg := identityTestConfig()
	a := CodexIdentityOwnedSession(WithCodexIdentityOwner(t.Context(), cfg, first, false), "same-session")
	b := CodexIdentityOwnedSession(WithCodexIdentityOwner(t.Context(), cfg, second, false), "same-session")
	if a == "" || b == "" || a == b {
		t.Fatalf("different trusted tuples share an internal owner: %q / %q", a, b)
	}
	rotated := first.Clone()
	rotated.ID = "another-file"
	rotated.Metadata["access_token"] = "new-token"
	if got := CodexIdentityOwnedSession(WithCodexIdentityOwner(t.Context(), cfg, rotated, false), "same-session"); got != a {
		t.Fatal("stable account/user owner changed with credential file or access token")
	}
}

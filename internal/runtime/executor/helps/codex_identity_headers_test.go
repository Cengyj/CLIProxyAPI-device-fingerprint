package helps

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// Expected values below describe the established contract, not candidate output.
func TestCodexHeaderStageReadContract(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers http.Header
		first   string
		all     []string
	}{
		{"nil", nil, "", nil},
		{"nil_and_empty", http.Header{"SESSION-ID": nil, "Session-Id": {}}, "", nil},
		{"empty_spelling_skipped", http.Header{"SESSION-ID": {}, "Session-Id": {" next "}}, "next", []string{" next "}},
		{"first_blank_wins", http.Header{"SESSION-ID": {"  ", "second"}, "Session-Id": {"later"}}, "", []string{"  ", "second", "later"}},
		{"lexical_spelling", http.Header{"session-id": {"lower"}, "SESSION-ID": {"upper", "upper-two"}, "Session-Id": {"title"}}, "upper", []string{"upper", "upper-two", "title", "lower"}},
		{"separate_underscore", http.Header{"Session_id": {"underscore"}, "session-id": {"dash"}}, "dash", []string{"dash"}},
		{"equalfold_fallback", http.Header{"ſession-id": {"long-s"}}, "long-s", []string{"long-s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.headers.Clone()
			for range 32 {
				if got := codexIdentityHeaderValue(tc.headers, "Session-Id"); got != tc.first {
					t.Fatalf("first = %q, want %q", got, tc.first)
				}
				if got := codexIdentityHeaderValues(tc.headers, "Session-Id"); !reflect.DeepEqual(got, tc.all) {
					t.Fatalf("all = %#v, want %#v", got, tc.all)
				}
			}
			if !reflect.DeepEqual(tc.headers, before) {
				t.Fatal("analysis mutated original headers")
			}
		})
	}
}

func TestCodexHeaderStageRetryOwnsValues(t *testing.T) {
	original := http.Header{"Session-Id": {"a"}}
	snapshot, doc := identityTestPrepare(t, `{}`, original)
	auth := identityTestAuth()
	auth.Attributes["header:Session-Id"] = "operator"
	initial := http.Header{
		"Session-Id":      {"operator-one", "operator-two"},
		"session-id":      {"operator-lower"},
		"Thread-Id":       {},
		"Conversation_id": nil,
		"X-Unrelated":     {"first"},
	}
	request := (&http.Request{Header: initial}).WithContext(WithCodexIdentity(t.Context(), snapshot))
	ApplyCodexIdentityHeaders(request, auth, original, "", doc.Bytes())
	request.Header["Session-Id"][0] = "mutated-first-request"
	delete(request.Header, "session-id")
	request.Header.Set("X-Unrelated", "late-transport")
	request.Header.Set("X-Codex-Window-Id", "must-disappear-on-restore")
	original["Session-Id"][0] = "mutated-original"
	auth.Attributes["header:Session-Id"] = "changed-after-first-attempt"
	for range 2 {
		ApplyCodexIdentityHeaders(request, auth, original, "", doc.Bytes())
		want := http.Header{
			"Session-Id":      {"operator-one", "operator-two"},
			"session-id":      {"operator-lower"},
			"Thread-Id":       nil,
			"Conversation_id": nil,
			"X-Unrelated":     {"late-transport"},
		}
		if !reflect.DeepEqual(request.Header, want) {
			t.Fatalf("retry lost spelling, values or membership: %#v", request.Header)
		}
		request.Header["Session-Id"][0] = "mutated-restored-request"
	}
}

func TestCodexHeaderStageEmptyModelOverrideIsExplicit(t *testing.T) {
	const client = "stage-header-empty-client"
	const model = "stage-header-empty-model"
	r := registry.GetGlobalRegistry()
	r.RegisterClient(client, "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{
		OverrideHeader: map[string]string{"session-id": ""},
	}}})
	t.Cleanup(func() { r.UnregisterClient(client) })
	original := http.Header{"Session-Id": {"a"}}
	snapshot, doc := identityTestPrepare(t, `{}`, original)
	request := (&http.Request{Header: http.Header{"Session-Id": {""}}}).WithContext(WithCodexIdentity(t.Context(), snapshot))
	ApplyCodexIdentityHeaders(request, identityTestAuth(), original, model, doc.Bytes())
	if got, exists := request.Header["Session-Id"]; !exists || !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("explicit empty model override restored: %#v", request.Header)
	}

	auth := identityTestAuth()
	auth.Attributes["header:Session-Id"] = "$Absent"
	second := (&http.Request{Header: http.Header{"Session-Id": {"a"}}}).WithContext(WithCodexIdentity(t.Context(), snapshot))
	ApplyCodexIdentityHeaders(second, auth, original, "", doc.Bytes())
	// Independent account-A/user-A SHA-256 vector, retained from the field contract.
	if got := second.Header.Get("Session-Id"); got != "a-2fa3998b9ba17566" {
		t.Fatalf("unresolved custom variable blocked projection: %q", got)
	}
}

func TestCodexHeaderStageFinalGuardReadsLateSecondValue(t *testing.T) {
	snapshot, doc := identityTestPrepare(t, `{}`, nil)
	request := (&http.Request{Header: http.Header{}}).WithContext(WithCodexIdentity(t.Context(), snapshot))
	ApplyCodexIdentityHeaders(request, identityTestAuth(), nil, "", doc.Bytes())
	request.Header["x-codex-turn-metadata"] = []string{
		`{"session_id":"valid"}`,
		`{"turn_id":"first","turn_id":"second"}`,
	}
	before := request.Header.Clone()
	if err := CheckCodexIdentityFinalHeaders(request.Context(), request.Header); err == nil {
		t.Fatal("late second value escaped final validation")
	}
	if !reflect.DeepEqual(before, request.Header) {
		t.Fatal("final validation repaired operator values")
	}
}

func TestCodexHeaderStageProjectionUsesSelectedFirstValue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		original http.Header
		want     string
	}{
		{"blank_first_spelling", http.Header{"SESSION-ID": {" "}, "Session-Id": {"a"}}, "wire-fallback"},
		{"blank_first_value", http.Header{"Session-Id": {" ", "a"}}, "wire-fallback"},
		{"nil_first_spelling", http.Header{"SESSION-ID": nil, "Session-Id": {"a"}}, "a-2fa3998b9ba17566"},
		{"empty_first_spelling", http.Header{"SESSION-ID": {}, "Session-Id": {"a"}}, "a-2fa3998b9ba17566"},
		{"lexical_first", http.Header{"SESSION-ID": {"a", "b"}, "Session-Id": {"b"}}, "a-2fa3998b9ba17566"},
		{"underscore_fallback", http.Header{"Session-Id": {" "}, "Session_id": {"a"}}, "a-2fa3998b9ba17566"},
		{"equalfold_fallback", http.Header{"ſession-id": {"a"}}, "a-2fa3998b9ba17566"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.original.Clone()
			snapshot, doc := identityTestPrepare(t, `{}`, tc.original)
			request := (&http.Request{Header: http.Header{
				"Session-Id": {"wire-fallback"}, "session-id": {"unselected-wire"},
				"X-Unrelated": {"keep-one", "keep-two"},
			}}).WithContext(WithCodexIdentity(t.Context(), snapshot))
			ApplyCodexIdentityHeaders(request, identityTestAuth(), tc.original, "", doc.Bytes())
			if got := request.Header.Get("Session-Id"); got != tc.want {
				t.Fatalf("selected identity = %q, want %q", got, tc.want)
			}
			if tc.want != "wire-fallback" {
				if _, found := request.Header["session-id"]; found {
					t.Fatal("unselected spelling survived projection")
				}
			}
			if !reflect.DeepEqual(request.Header["X-Unrelated"], []string{"keep-one", "keep-two"}) || !reflect.DeepEqual(tc.original, before) {
				t.Fatal("projection changed unrelated or original headers")
			}
		})
	}
}

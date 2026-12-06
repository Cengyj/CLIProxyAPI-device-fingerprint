package helps

import (
	"net/http"
	"reflect"
	"testing"
)

func TestCodexIdentityHeaderFirstValue(t *testing.T) {
	tests := []struct {
		name    string
		headers http.Header
		want    string
	}{
		{name: "nil"},
		{name: "missing", headers: http.Header{"Other": {"value"}}},
		{name: "trim", headers: http.Header{"Session-Id": {" \t first \r\n", "second"}}, want: "first"},
		{name: "empty_first_value", headers: http.Header{"Session-Id": {"  ", "second"}}},
		{name: "sorted_spelling", headers: http.Header{"session-id": {"lower"}, "Session-Id": {"title"}, "SESSION-ID": {"upper", "next"}}, want: "upper"},
		{name: "empty_first_spelling", headers: http.Header{"SESSION-ID": {" "}, "Session-Id": {"title"}}},
		{name: "empty_slice_skipped", headers: http.Header{"SESSION-ID": {}, "Session-Id": {"title"}}, want: "title"},
		{name: "nil_slice_skipped", headers: http.Header{"SESSION-ID": nil, "Session-Id": {}, "session-id": {"lower"}}, want: "lower"},
		{name: "underscore_is_another_alias", headers: http.Header{"Session_id": {"underscore"}, "session-id": {"dash"}}, want: "dash"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := test.headers.Clone()
			for range 32 {
				if got := codexIdentityHeaderValue(test.headers, "sEsSiOn-Id"); got != test.want {
					t.Fatalf("first header value = %q, want %q", got, test.want)
				}
			}
			if !reflect.DeepEqual(before, test.headers) {
				t.Fatal("header selection mutated caller input")
			}
		})
	}
}

func BenchmarkCodexIdentityHeaderValue(b *testing.B) {
	for _, test := range []struct {
		name    string
		headers http.Header
		want    string
	}{
		{name: "absent"},
		{name: "typical", headers: http.Header{
			"Content-Type": {"application/json"}, "Authorization": {"Bearer local-fixture"},
			"Session-Id": {"client-session"}, "Thread-Id": {"client-thread"},
			"X-Codex-Window-Id": {"client-window:0"}, "X-Client-Request-Id": {"client-request"},
			"User-Agent": {"fixture"}, "OpenAI-Beta": {"responses=experimental"},
		}, want: "client-session"},
		{name: "multiple_spellings", headers: http.Header{
			"session-id": {"lower", "lower-second"}, "Session-Id": {"title", "title-second"},
			"SESSION-ID": {"upper", "upper-second"}, "Other": {"extension"},
		}, want: "upper"},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if got := codexIdentityHeaderValue(test.headers, "Session-Id"); got != test.want {
					b.Fatalf("first value = %q, want %q", got, test.want)
				}
			}
		})
	}
}

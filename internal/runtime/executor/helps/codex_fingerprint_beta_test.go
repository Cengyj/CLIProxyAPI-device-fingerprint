package helps

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexFingerprintBetaOrder(t *testing.T) {
	const (
		name  = "X-Codex-Beta-Features"
		lower = "x-codex-beta-features"
		upper = "X-CODEX-BETA-FEATURES"
	)
	for _, tc := range []struct {
		name  string
		parts [][2]string
		want  string
	}{
		{"canonical", [][2]string{{name, "alpha, shared"}, {name, "beta"}, {name, "gamma, shared"}}, "alpha,shared,beta,gamma"},
		{"mixed", [][2]string{{name, "alpha, shared"}, {name, "beta"}, {lower, "gamma, shared"}}, "alpha,shared,beta,gamma"},
		{"reverse_keys", [][2]string{{lower, "gamma, shared"}, {name, "alpha, shared"}, {name, "beta"}}, "alpha,shared,beta,gamma"},
		{"reverse_values", [][2]string{{name, "beta"}, {lower, "gamma, shared"}, {name, "alpha, shared"}}, "beta,alpha,shared,gamma"},
		{"canonical_then_lexical", [][2]string{{lower, "third, , alpha"}, {upper, "other, alpha"}, {name, "first, Alpha"}}, "first,Alpha,other,alpha,third"},
		{"no_canonical", [][2]string{{lower, "last"}, {upper, "first"}}, "first,last"},
		{"empty", [][2]string{{name, " , "}, {lower, " "}}, "remote_compaction_v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := make(http.Header)
			for _, part := range tc.parts {
				src[part[0]] = append(src[part[0]], part[1])
			}
			original := src.Clone()
			for _, fallback := range []bool{false, true} {
				for range 16 {
					h, from := make(http.Header), src
					if fallback {
						h, from = src.Clone(), nil
					}
					applyCodexBetaFeatures(h, from, CodexWebsocket, nil)
					if len(h) != 1 || !slices.Equal(h.Values(name), []string{tc.want}) {
						t.Fatalf("fallback=%v: got %v, want %s", fallback, h, tc.want)
					}
					if !reflect.DeepEqual(src, original) {
						t.Fatal("modified input headers")
					}
				}
			}
		})
	}
}

func TestCodexFingerprintBetaHeaderLookup(t *testing.T) {
	for _, tc := range []struct {
		h                    http.Header
		first, firstNonempty string
	}{
		{http.Header{"Session-Id": nil, "session-id": {"other"}}, "", "other"},
		{http.Header{"Session-Id": {" ", " next "}, "SESSION-ID": {"other"}}, "", "next"},
		{http.Header{"session-id": {"third"}, "SESSION-ID": {" first ", "second"}, "Session-ID": {"other"}}, "first", "first"},
		{http.Header{"session-id": {"third"}, "SESSION-ID": {}, "Session-ID": {"other"}}, "", "other"},
		{http.Header{"session-id": {"third"}, "SESSION-ID": {" "}, "Session-ID": {" "}, "session_id": {"unrelated"}}, "", "third"},
		{http.Header{"Session-Id": {"primary"}, "SESSION-ID": {"other"}}, "primary", "primary"},
		{http.Header{"session_id": {"unrelated"}}, "", ""},
	} {
		original := tc.h.Clone()
		if got := firstFingerprintHeader(tc.h, "session-id"); got != tc.first {
			t.Errorf("first value = %q, want %q", got, tc.first)
		}
		if got := firstNonemptyFingerprintHeader(tc.h, "session-id"); got != tc.firstNonempty {
			t.Errorf("first nonempty = %q, want %q", got, tc.firstNonempty)
		}
		if !reflect.DeepEqual(tc.h, original) {
			t.Fatal("header lookup mutated its input")
		}
	}
}

func TestCodexFingerprintBetaFallbackAndTrigger(t *testing.T) {
	const name = "X-Codex-Beta-Features"
	doc := ojson.NewDocString(`{"input":[{"type":"compaction_trigger","n":9007199254740993}]}`)
	for _, tc := range []struct {
		endpoint     CodexEndpoint
		source, want string
	}{
		{CodexResponses, "x, ,y,x", "x,y,remote_compaction_v2"},
		{CodexWebsocket, "  ", "default,remote_compaction_v2"},
		{CodexCompact, "user", "user"},
		{CodexResponses, "remote_compaction_v2,user", "remote_compaction_v2,user"},
	} {
		h := http.Header{name: {"default"}}
		applyCodexBetaFeatures(h, http.Header{name: {tc.source}}, tc.endpoint, doc)
		if h.Get(name) != tc.want {
			t.Fatalf("%v: got %v", tc, h)
		}
	}
}

func TestCodexFingerprintHeaderWriteContract(t *testing.T) {
	for _, optional := range []bool{false, true} {
		s := &CodexFingerprintSnapshot{Installation: "test-I", Session: "test-S", Thread: "test-T", Window: "test-W", Mode: config.CodexFingerprintSession}
		ctx := WithCodexFingerprintSnapshot(t.Context(), s)
		h := http.Header{
			"SESSION-ID": {"first", "second"}, "session_id": nil, "Session_id": {"conflict"}, "thread-id": {},
			"x-codex-INSTALLATION-id": {"untrusted"}, "X-CLIENT-REQUEST-ID": {"before"},
			"uSer-AgEnt": {"before"}, "Originator": {"before"}, "VERSION": {"before"},
			"x-extra": {"alpha", "beta"}, "X-Extra": {"gamma"}, "x-untouched": nil,
		}
		want := http.Header{
			"Session-Id": {"test-S"}, "Session_id": {"test-S"}, "Thread-Id": {"test-T"},
			"X-Codex-Installation-Id": {"test-I"}, "X-Client-Request-Id": {"test-T"}, "X-Codex-Window-Id": {"test-W"},
			"User-Agent": {CodexFingerprintUserAgent}, "Originator": {"codex-tui"}, "Version": {"0.154.0"},
			"x-extra": {"alpha", "beta"}, "X-Extra": {"gamma"}, "x-untouched": nil,
		}
		if optional {
			h["tHread_Id"] = []string{""}
			want["Thread_id"] = []string{"test-T"}
		}
		for range 2 {
			if err := ApplyCodexFingerprintHeaders(ctx, h); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(h, want) {
				t.Fatalf("got %v, want %v", h, want)
			}
			h["Session-Id"][0] = "changed"
			if h.Get("Session_id") != "test-S" {
				t.Fatal("aliased destination slices")
			}
		}
	}
}

func TestCodexFingerprintASCIIHeaderJSON(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{` { "n":9007199254740993, "n":1.00, "v":"\u0041" }`, `{"n":9007199254740993,"n":1.00,"v":"\u0041"}`},
		{"{\"s\":\"\x7f\"}", `{"s":"\u007f"}`},
		{"{\"s\":\"a\u4e2d\U00010000b\"}", `{"s":"a\u4e2d\ud800\udc00b"}`},
		{`{"s":"\r\n","v":["\t","\\","\""]}`, `{"s":"\r\n","v":["\t","\\","\""]}`},
	} {
		got, err := asciiFingerprintJSON(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("got %q, %v, want %q", got, err, tc.want)
		}
	}
	if _, err := asciiFingerprintJSON("{"); err == nil {
		t.Fatal("malformed input bypassed compaction")
	}
}

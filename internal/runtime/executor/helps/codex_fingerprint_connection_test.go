package helps

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexFingerprintConnectionKeyStableMetadata(t *testing.T) {
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{Mode: config.CodexFingerprintSession, CredentialID: "synthetic"})
	for _, tc := range []struct {
		name  string
		left  string
		right string
		same  bool
	}{
		{"integer", `{"custom":{"n":9007199254740992}}`, `{"custom":{"n":9007199254740993}}`, false},
		{"fraction", `{"custom":{"n":0.123456789012345678901}}`, `{"custom":{"n":0.123456789012345678902}}`, false},
		{"large_exponent", `{"custom":1e999}`, `{"custom":1e998}`, false},
		{"number_vs_string", `{"custom":1}`, `{"custom":"1"}`, false},
		{"negative_zero", `{"custom":0}`, `{"custom":-0}`, false},
		{"exact_number_spelling", `{"custom":1.0}`, `{"custom":1e0}`, false},
		{"member_order_and_unicode", `{"b":"😀","a":{"é":true,"x":null}}`, ` { "a": {"x":null,"\u00e9":true}, "b":"\ud83d\ude00" }`, true},
		{"unicode_not_normalized", `{"a":"é"}`, `{"a":"e\u0301"}`, false},
		{"unpaired_surrogates", `{"a":"\ud800"}`, `{"a":"\ud801"}`, false},
		{"array_order", `{"a":[true,null]}`, `{"a":[null,true]}`, false},
		{"duplicate_nested_value", `{"a":[{"n":1,"n":3}]}`, `{"a":[{"n":2,"n":3}]}`, false},
		{"duplicate_order", `{"n":1,"n":2}`, `{"n":2,"n":1}`, false},
		{"duplicate_multiplicity", `{"n":2,"n":2}`, `{"n":2}`, false},
		{"turn_fields_only", `{"turn_id":"old","turn-id":"u1","turn_started_at_unix_ms":1,"n":0}`, `{"turn_id":"new","turn-id":"u2","turn_started_at_unix_ms":2,"n":0}`, true},
		{"stable_turn_name_below_root", `{"custom":{"turn_id":"a"}}`, `{"custom":{"turn_id":"b"}}`, false},
		{"opaque_malformed", `{"a": {}`, `{"a": []`, false},
		{"trailing_values", `{"a":1} {"a":2}`, `{"a":1} {"a":3}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := func(value string) string {
				return CodexFingerprintConnectionKey(ctx, http.Header{"X-Codex-Turn-Metadata": {value}})
			}
			if (key(tc.left) == key(tc.right)) != tc.same {
				t.Fatalf("keys equal = %t, want %t", !tc.same, tc.same)
			}
		})
	}
}

func TestCodexFingerprintConnectionKeyHeaderOccurrences(t *testing.T) {
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{Mode: config.CodexFingerprintSession})
	key := func(headers http.Header) string { return CodexFingerprintConnectionKey(ctx, headers) }
	ordered := http.Header{"X-Example": {"1", "2", "3"}}
	// net/http writes original field names in lexical order and each list in order.
	split := http.Header{"x-example": {"2", "3"}, "X-Example": {"1"}, "Authorization": {"Bearer synthetic"}}
	for range 100 {
		if key(ordered) != key(split) {
			t.Fatal("case variants did not retain the wire occurrence order")
		}
	}
	for _, headers := range []http.Header{
		{"X-Example": {"1", "3", "2"}},
		{"X-Example": {"1", "2", "3", "3"}},
	} {
		if key(ordered) == key(headers) {
			t.Fatal("distinct stable header occurrences produced one key")
		}
	}
	if key(http.Header{"X-Example": {"\xff"}}) == key(http.Header{"X-Example": {"�"}}) {
		t.Fatal("distinct opaque field bytes produced one key")
	}
	first := http.Header{"X-Codex-Turn-Metadata": {`{"turn_id":"a","v":1}`, `{"v":2}`}}
	second := http.Header{"x-codex-turn-metadata": {`{"v":1,"turn_id":"b"}`, `{"v":2}`}}
	if key(first) != key(second) {
		t.Fatal("metadata occurrences differing only in turn data did not reuse")
	}
	second["x-codex-turn-metadata"][1] = `{"v":3}`
	if key(first) == key(second) {
		t.Fatal("changed stable value in the second metadata occurrence was omitted")
	}
	if CodexFingerprintConnectionKey(t.Context(), ordered) != "" {
		t.Fatal("ungated request initialized a connection fingerprint")
	}
}

func TestCodexFingerprintConnectionKeyLosslessText(t *testing.T) {
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{Mode: "session", CredentialID: "fixture"})
	key := func(raw string) string {
		return CodexFingerprintConnectionKey(ctx, http.Header{"X-Codex-Turn-Metadata": {raw}})
	}
	// Independently spell a name and a value inside an array, including a
	// literal backslash followed by text that only looks like a surrogate.
	var same []string
	for _, name := range []string{"a�", `a\ufffd`, `\u0061\uFFFD`} {
		for _, replacement := range []string{"�", `\ufffd`, `\uFFFD`} {
			for _, smile := range []string{"🙂", `\ud83d\ude42`, `\uD83D\uDE42`} {
				for _, path := range []string{`/\\ud800`, `\/\u005cud800`, `\u002f\u005Cud800`} {
					same = append(same, key(`{"x":[{"`+name+`":"`+smile+replacement+path+`"}]}`))
				}
			}
		}
	}
	if len(same) != 81 {
		t.Fatal("incomplete Unicode matrix")
	}
	for i, v := range same {
		if v != same[0] {
			t.Fatalf("legal spelling %d created a new partition", i)
		}
	}
	// An unpaired surrogate can swallow a following escape when decoded.
	// Neither side can be inferred from just the number of replacement runes.
	distinct := []string{"�", `\ud800`, `\ud801`, `\udc00`, `\ud800\ufffd`, `\udc00\ud801`, `\uD800\ud800`,
		`\\ud800`, `\\uFFFD`, "\xff", "\xfe", "\xc0\x80", "\xed\xa0\x80", "é", "é"}
	for _, wrap := range []func(string) string{
		func(x string) string { return `{"v":"` + x + `"}` },
		func(x string) string { return `{"v":[{"` + x + `":1}]}` },
	} {
		seen := make(map[string]int)
		for i, s := range distinct {
			k := key(wrap(s))
			if prev, ok := seen[k]; ok {
				t.Errorf("collapsed unequal strings %d and %d", prev, i)
			}
			seen[k] = i
		}
	}
	for _, tc := range []struct {
		a, b  string
		equal bool
	}{
		{`{"�":1,"\ufffd":2,"x":0}`, `{"x":0,"\uFFFD":1,"�":2}`, true},
		{`{"�":1,"\ufffd":2}`, `{"\uFFFD":2,"�":1}`, false},
		{`{"�":1,"\ufffd":1}`, `{"\uFFFD":1}`, false},
		{`{"\u0074urn_id":"a","v":"�"}`, `{"v":"\uFFFD","turn-id":"b"}`, true},
		{`{"x":{"turn-id":"1"}}`, `{"x":{"turn-id":"2"}}`, false},
		{`{"x":[0,1]}`, `{"x":[1,0]}`, false},
		{`{"x":null}`, `{"x":"null"}`, false},
		{`{"x":"\ud800"}`, `{"x":"\uD800"}`, false},
		{`{"x":"\ud800"}`, `{"x":"\\ud800"}`, false},
	} {
		if (key(tc.a) == key(tc.b)) != tc.equal {
			t.Errorf("wrong equivalence for %s and %s", tc.a, tc.b)
		}
	}
	for _, depth := range []int{63, 64, 65} {
		wrap := func(s string) string { return strings.Repeat(`{"x":`, depth) + s + strings.Repeat("}", depth) }
		if (key(wrap(`"�"`)) == key(wrap(`"\ufffd"`))) != (depth < 64) {
			t.Errorf("depth=%d: raw subtree boundary changed", depth)
		}
	}
	t.Logf("equal spellings=%d pairs=%d conservative=%d", len(same), len(same)*(len(same)-1)/2, len(distinct))
}

func TestCodexFingerprintConnectionKeyLargeConcurrent(t *testing.T) {
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{Mode: "device", CredentialID: "a", Caller: "caller"})
	long := "X-" + strings.Repeat("FooBar-", 900) + "End"
	h := http.Header{
		long:                    {"a", "b"},
		"X-ÄÖÜ":                 {"utf8"},
		"X-MIXED":               {"one", "two"},
		"x-mixed":               {"three"},
		"X-Empty":               {},
		"X-Codex-Turn-Metadata": {`{"x":["🙂",{"�":1}],"turn_id":"a"}`},
	}
	want := http.Header{
		strings.ToLower(long):   {"a", "b"},
		"x-äöü":                 {"utf8"},
		"x-mixed":               {"one", "two", "three"},
		"x-codex-turn-metadata": {`{"turn-id":"b","x":["\ud83d\ude42",{"\uFFFD":1}]}`},
	}
	for i := range 96 {
		name := fmt.Sprintf("X-Field-%03d", i)
		h[name] = []string{name}
		want[strings.ToLower(name)] = []string{name}
	}
	input := h.Clone()
	expected := CodexFingerprintConnectionKey(ctx, want)
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 16 {
				if CodexFingerprintConnectionKey(ctx, h) != expected {
					t.Error("reordered, folded or concurrently read headers changed the handshake")
					return
				}
			}
		})
	}
	workers.Wait()
	if !reflect.DeepEqual(input, h) {
		t.Fatal("modified input")
	}
	for _, name := range []string{long, "X-ÄÖÜ", "X-Field-095"} {
		change := h.Clone()
		change[name][0] += "!"
		if CodexFingerprintConnectionKey(ctx, change) == expected {
			t.Fatal("omitted a field beyond the inline capacity")
		}
	}
	other := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{Mode: "device", CredentialID: "a", Caller: "other"})
	if CodexFingerprintConnectionKey(other, h) == expected {
		t.Fatal("changed caller shared a handshake")
	}
}

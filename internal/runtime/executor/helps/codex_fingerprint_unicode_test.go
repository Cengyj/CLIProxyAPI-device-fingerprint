package helps

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// Compute the reference separately via UTF-16 code units. Every valid non-ASCII
// scalar (and DEL) occurs exactly once. A spelling change must be visible even
// when a JSON decoder would consider it equivalent.
func TestCodexFingerprintUnicodeScalars(t *testing.T) {
	var batch []rune
	groups, scalars := 0, 0
	digest := sha256.New()
	check := func() {
		groups++
		input := `{"s":"` + string(batch) + `"}`
		var want strings.Builder
		want.WriteString(`{"s":"`)
		for _, u := range utf16.Encode(batch) {
			fmt.Fprintf(&want, `\u%04x`, u)
		}
		want.WriteString(`"}`)
		got, err := asciiFingerprintJSON(input)
		if err != nil || got != want.String() {
			t.Fatalf("group %d starting at %U: wrong UTF-16 escapes, error %v", groups, batch[0], err)
		}
		fmt.Fprintln(digest, got)
		batch = batch[:0]
	}
	for r := rune(0x7f); r <= utf8.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		scalars++
		batch = append(batch, r)
		if len(batch) == 512 {
			check()
		}
	}
	if len(batch) > 0 {
		check()
	}
	if groups != 2172 || scalars != 1111937 {
		t.Fatalf("unexpected coverage %d/%d", groups, scalars)
	}
	t.Logf("groups=%d scalars=%d sha256=%x", groups, scalars, digest.Sum(nil))
}

func TestCodexFingerprintUnicodeWire(t *testing.T) {
	digest := sha256.New()
	for _, tc := range []struct{ in, want string }{
		{` {"n":9007199254740993, "n":1.0e-5,"s":"a\"b\\c\r\n"} `, `{"n":9007199254740993,"n":1.0e-5,"s":"a\"b\\c\r\n"}`},
		{`{"note":"项目🙂","extra":[null,{"n":9007199254740993}]}`, `{"note":"\u9879\u76ee\ud83d\ude42","extra":[null,{"n":9007199254740993}]}`},
		{`{"a":"\u9879\u76EE\uD83D\uDE42\\u0041"}`, `{"a":"\u9879\u76EE\uD83D\uDE42\\u0041"}`},
		{`{"s":"\ud800","s":"\udfff"}`, `{"s":"\ud800","s":"\udfff"}`},
		{"\"e\u0301é\x7f\"", `"e\u0301\u00e9\u007f"`},
		{"\"\xff\xc0\xaf\"", `"\ufffd\ufffd\ufffd"`},
		{"\"\x00\"", ""}, {"\"\n\"", ""}, {`{"unclosed":[`, ""},
		{`"\x21"`, ""}, {`{"s":"\u123"}`, ""},
		{`"` + strings.Repeat("项目🙂", 8192) + `"`, `"` + strings.Repeat(`\u9879\u76ee\ud83d\ude42`, 8192) + `"`},
	} {
		got, err := asciiFingerprintJSON(tc.in)
		if got != tc.want || (err != nil) != (tc.want == "") || (err != nil && !strings.HasPrefix(err.Error(), "codex fingerprint: encode embedded header JSON: ")) {
			t.Errorf("input %.80q got %.80q error %v want %.80q", tc.in, got, err, tc.want)
		}
		fmt.Fprintln(digest, got, err)
	}
	t.Logf("control outputs and errors sha256=%x", digest.Sum(nil))
}

func BenchmarkCodexFPEncode(b *testing.B) {
	for _, tc := range []struct{ name, note string }{
		{"ascii", strings.Repeat("a", 960)},
		{"sparse", "项目" + strings.Repeat("a", 954)},
		{"dense", strings.Repeat("项目", 160)},
		{"supplementary", strings.Repeat("🙂", 240)},
		{"unicode", strings.Repeat("项目🙂", 96)},
		{"escaped", strings.Repeat(`\u9879\u76ee\ud83d\ude42`, 96)},
		{"long", strings.Repeat("项目🙂", 8192)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := `{"n":9007199254740993,"note":"` + tc.note + `"}`
			b.ReportAllocs()
			b.SetBytes(int64(len(s)))
			b.ResetTimer()
			for range b.N {
				out, err := asciiFingerprintJSON(s)
				if err != nil || len(out) < len(s) {
					b.Fatal("invalid output", err)
				}
			}
		})
	}
}

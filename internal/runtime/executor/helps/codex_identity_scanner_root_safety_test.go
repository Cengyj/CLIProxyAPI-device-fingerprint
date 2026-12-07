package helps

import (
	"bytes"
	"strings"
	"testing"
)

func TestCodexIdentityScannerRootSafety(t *testing.T) {
	// Expectations come from decoded JSON member uniqueness, not the parser
	// chosen by the production guard. An empty member is never the root.
	for _, tc := range []struct {
		name, raw string
		reject    bool
	}{
		{"empty_member_does_not_hide_sibling_duplicate", `{"":{"safe":1},"other":{"dup":1,"dup":2}}`, true},
		{"root_duplicate_with_empty_member", `{"":{},"other":1,"oth\u0065r":2}`, true},
		{"array_root_duplicate", `[{"":{}},{"x":1,"\u0078":2}]`, true},
		{"whitespace_container_root", " \t\n" + `{"x":1,"x":2}` + "\r\n ", true},
		{"whitespace_array_root", " \t" + `[{"x":1},{"x":2}]` + "\n", false},
		{"scalar_string_is_not_container", `"{\"x\":1,\"x\":2}"`, false},
		{"nested_escaped_unicode", `{"extension":[{"😀":1,"\ud83d\ude00":2}]}`, true},
		{"distinct_decoded_keys", `{"a":1,"A":2,"a\\b":3,"a/b":4}`, false},
		{"huge_number_and_opaque_string", `{"n":18446744073709551616001,"arguments":"{\"x\":1,\"x\":2}"}`, false},
		{"invalid_keeps_existing_error_owner", `{"x":1,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			before := bytes.Clone(raw)
			for _, guard := range []struct {
				name string
				fn   func([]byte) error
			}{
				{"original", func(raw []byte) error { return codexIdentityCheckOriginalJSONKeys(raw, nil) }},
				{"final", codexIdentityCheckJSONKeys},
			} {
				err := guard.fn(raw)
				if tc.reject {
					if err == nil || err.Error() != "codex identity convergence: duplicate JSON key" {
						t.Errorf("%s: want duplicate-key rejection, got %v", guard.name, err)
					}
				} else if err != nil {
					t.Errorf("%s: unexpected rejection: %v", guard.name, err)
				}
			}
			if !bytes.Equal(raw, before) {
				t.Fatal("read-only guards mutated caller input")
			}
		})
	}
}

func TestCodexIdentityScannerBufferReuseAfterReturn(t *testing.T) {
	// Reuse only after each synchronous call returns. Concurrent writes during
	// validation are outside the caller-owned buffer contract.
	for _, guard := range []struct {
		name string
		fn   func([]byte) error
	}{
		{"original", func(raw []byte) error { return codexIdentityCheckOriginalJSONKeys(raw, nil) }},
		{"final", codexIdentityCheckJSONKeys},
	} {
		t.Run(guard.name, func(t *testing.T) {
			valid := `{"a":1,"b":2}`
			duplicate := `{"a":1,"a":2}`
			raw := []byte(valid)
			if len(raw) != len(duplicate) {
				t.Fatal("buffer-reuse fixture lengths differ")
			}
			if err := guard.fn(raw); err != nil {
				t.Fatal(err)
			}
			copy(raw, duplicate)
			err := guard.fn(raw)
			if err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("new buffer content was not checked: %v", err)
			}
			copy(raw, valid)
			if nextErr := guard.fn(raw); nextErr != nil {
				t.Fatalf("valid request after rejection failed: %v", nextErr)
			}
			if err.Error() != "codex identity convergence: duplicate JSON key" {
				t.Fatalf("returned error retained mutable input: %v", err)
			}
		})
	}
}

// Padding is intentionally outside the root container, exposing full-input
// copies in root parser candidates without changing the validation contract.
func BenchmarkCodexIdentityScannerPadding(b *testing.B) {
	for _, padding := range []int{0, 65536} {
		name := "Root"
		if padding != 0 {
			name = "Leading64KiB"
		}
		raw := []byte(strings.Repeat(" ", padding) + `{"input":"hello","metadata":{"key":"value"}}`)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := codexIdentityCheckJSONKeys(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

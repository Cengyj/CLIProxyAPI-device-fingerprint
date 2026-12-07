package helps

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/net/http/httpguts"
)

func TestCodexIdentityOpaqueTransportVectors(t *testing.T) {
	// Fixed values are independently calculated by Python hashlib from the
	// documented account-A/user-A scope and the complete original UTF-8 input.
	subject, _ := codexReferenceDeviceSubject(identityTestAuth())
	id := codexReferenceSubjectID(subject)
	scope := "account:" + id + ":" + id
	for _, tc := range []struct{ input, want string }{
		{"a\x1fb", "codex-opaque-31b838fa4d28c46c663d232227f7bc1044f93d328a3b27526d36fe6f04de4690"},
		{"a\r\nb", "codex-opaque-de55225bcdaed78ee0d6373d4a46e74dd3422469da61f386a0ac9970d2a9bf24"},
		{"a\x00b", "codex-opaque-7d0fc7eb6b8b885c8226c0c4631c38c3bea721059f71072c56457fab998e3ffe"},
		{"a\x7fb", "codex-opaque-6d085ca2f6955d03396acd3052e59303b76009c739e5609871897a6574056f2d"},
		{"a\tb", "a\tb-093ffa3df2d2a00a"},
		{"雪é", "雪é-2e88feea9e0706b2"},
		{"client-session", "client-session-74ed1d76e301f75d"},
	} {
		t.Run(fmt.Sprintf("%q", tc.input), func(t *testing.T) {
			for pass := 0; pass < 2; pass++ {
				got := codexReferenceScopedID(scope, tc.input)
				if got != tc.want || !httpguts.ValidHeaderFieldValue(got) {
					t.Fatalf("scoped opaque identity=%q, want transport-safe %q", got, tc.want)
				}
				if other := codexReferenceScopedID(scope+"-other-owner", tc.input); other == got {
					t.Fatal("different account scopes share an opaque identity")
				}
			}
		})
	}
}

func TestCodexIdentityOpaqueControlValuesRemainDistinct(t *testing.T) {
	seen := make(map[string]string)
	for code := 0; code <= 127; code++ {
		if code >= 32 && code != 127 || code == '\t' {
			continue
		}
		raw := "client-" + string(rune(code)) + "-session"
		got := codexReferenceScopedID("scope", raw)
		if !httpguts.ValidHeaderFieldValue(got) || !strings.HasPrefix(got, "codex-opaque-") || len(got) != len("codex-opaque-")+64 {
			t.Fatalf("control U+%04X retained invalid transport bytes: %q", code, got)
		}
		if prior, exists := seen[got]; exists {
			t.Fatalf("distinct control values merged: %q and %q", prior, raw)
		}
		seen[got] = raw
	}
}

package helps

import (
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexDeviceFingerprintRootMetadataOccurrences(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ambiguous  bool
	}{
		{"value-mentions-name", `{"instructions":"\"client_metadata\"\nclient_metadata"}`, false},
		{"nested-names", `{"client_metadata":{},"tools":[{"client_metadata":{},"client_metadata":2}]}`, false},
		{"escaped-text", `{"instructions":"\\u0063lient_metadata","client_metadata":{}}`, false},
		{"escaped-unrelated", `{"instructions":"\u884c","client_\u006detadata":{}}`, false},
		{"one-escaped-name", `{"client_metadata":null,"client_\u006detadata": []}`, true},
		{"two-escaped-names", `{"\u0063lient_metadata":null,"client_\u006detadata": []}`, true},
		{"encoded-underscores", `{"client\u005fmetadata":null,"client\u005Fmetadata":{}}`, true},
		{"one-encoded-underscore", `{"client_metadata":null,"client\u005fmetadata":{}}`, true},
		{"literal-names", `{"client_metadata":null,"instructions":"unrelated\ncontent","client_metadata":1}`, true},
		{"malformed-suffix", `{"client_metadata":{},"client_metadata":0,`, true},
		{"malformed-key", `{"client_metadata":{},"client_metadata\q":0}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
			raw := []byte(tc.body)
			if err := p.ValidateInput(raw); (err != nil) != tc.ambiguous {
				t.Fatalf("input ambiguity = %v, want %t", err, tc.ambiguous)
			}
			// An earlier built-in may already have changed the Doc. Check the
			// original for ambiguity, and preserve an otherwise unrelated edit.
			doc := ojson.NewDocString(`{"instructions":"prepared"}`)
			wantErr := tc.ambiguous && ojson.Valid(tc.body)
			if err := p.ApplyDoc(doc, false, raw); (err != nil) != wantErr {
				t.Fatalf("built-in ambiguity = %v, want %t", err, wantErr)
			}
			if doc.Get("instructions").String() != "prepared" {
				t.Fatalf("earlier edit lost: %s", doc.String())
			}
			wantID := ""
			if ojson.Valid(tc.body) && !tc.ambiguous {
				wantID = p.ID
			}
			if got := doc.Get("client_metadata." + codexDeviceInstallation).String(); got != wantID {
				t.Fatalf("unexpected installation ID %q, want %q", got, wantID)
			}
		})
	}
}

func BenchmarkCodexDeviceFingerprintRootFields(b *testing.B) {
	// An escaped instructions string is a top-level scalar, unlike the large
	// history arrays in the full body-stage benchmark.
	text := strings.Repeat(`a \"quoted\" line\n`, 4096)
	for _, tc := range []struct {
		name, text, tail string
		ambiguous        bool
	}{
		{"Instructions", text, "", false},
		{"OneCarrier", text, `,"client_metadata":{}`, false},
		{"MentionInText", "client_metadata " + text, `,"client_metadata":{}`, false},
		{"UnicodeInText", `\u884c` + text, `,"client_metadata":{}`, false},
		{"EscapedDuplicate", text, `,"client_\u006detadata":{},"client_metadata":null`, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := []byte(`{"instructions":"` + tc.text + `","input":[]` + tc.tail + "}")
			policy := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
			b.ReportAllocs()
			for b.Loop() {
				if err := policy.ValidateInput(raw); (err != nil) != tc.ambiguous {
					b.Fatal("unexpected input validation", err)
				}
			}
			b.ReportMetric(float64(len(raw)), "input-B")
		})
	}
}

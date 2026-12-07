package helps

import (
	"bytes"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexReadingMarkerSemantics(t *testing.T) {
	for _, tc := range []struct {
		body, raw string
		ambiguous bool
	}{
		{`{"unknown":1e400,"client_metadata":{"cpa_session_instructions":"start"}}`, `"start"`, false},
		{`{"client_metad\u0061ta":{"cpa_session_instructions":"reuse"},"unknown":-0.0}`, `"reuse"`, false},
		{`{"client_metadata":{"cpa_session_instructions":null}}`, `null`, false},
		{`{"client_metadata":{"cpa_session_instructions":false}}`, `false`, false},
		{`{"client_metadata":{"cpa_session_instructions":[9007199254740993]}}`, `[9007199254740993]`, false},
		{`{"client_metadata":null,"client_metadata":{"cpa_session_instructions":"start"}}`, `"start"`, true},
		{`{"client_metadata":{"cpa_session_instructions":"start"},"client_metad\u0061ta":null}`, `"start"`, true},
		{`{"client_metadata":{"cpa_session_instructions":"start","cpa_session_instruction\u0073":"reuse"}}`, `"reuse"`, true},
		{`{"client_metadata":{"other":1},"client_metadata":{"other":2}}`, ``, false},
		{`{"client_metadata":{"other":1e400}}`, ``, false},
	} {
		marker, ambiguous := codexSessionMarker(ojson.Parse(tc.body))
		if marker.Raw != tc.raw || ambiguous != tc.ambiguous {
			t.Errorf("%s: got (%q,%v), want (%q,%v)", tc.body, marker.Raw, ambiguous, tc.raw, tc.ambiguous)
		}
	}
	if codexInstructionFieldsUnique(ojson.Parse(`{"unknown":1e400,"type":"response.create","t\u0079pe":"response.create"}`), "type") {
		t.Fatal("escaped duplicate instruction field was accepted")
	}
}

func TestCodexReadingMarkerDuplicateCombinations(t *testing.T) {
	type metadata struct {
		raw     string
		markers []string
	}
	values := []metadata{
		{`null`, nil},
		{`false`, nil},
		{`1e400`, nil},
		{`"opaque"`, nil},
		{`[{"cpa_session_instructions":"start"}]`, nil},
		{`{}`, nil},
		{`{"unknown":9007199254740993}`, nil},
		{`{"unknown":"{\"cpa_session_instructions\":\"start\"}"}`, nil},
		{`{"cpa_session_instructions":null}`, []string{`null`}},
		{`{"cpa_session_instructions":false}`, []string{`false`}},
		{`{"cpa_session_instructions":1e400}`, []string{`1e400`}},
		{`{"cpa_session_instructions":[]}`, []string{`[]`}},
		{`{"cpa_session_instruction\u0073":"reuse"}`, []string{`"reuse"`}},
		{`{"cpa_session_instructions":"start","cpa_session_instruction\u0073":null}`, []string{`"start"`, `null`}},
	}
	count := 0
	for _, first := range values {
		for _, second := range values {
			for _, third := range values {
				for omitted := 0; omitted < 4; omitted++ {
					members := []string{`"unknown":9007199254740993`}
					metadataCount, markerCount, want := 0, 0, ""
					for i, value := range []metadata{first, second, third} {
						key := `"client_metadata"`
						if i == 1 {
							key = `"client_metad\u0061ta"`
						}
						if i == omitted {
							key = `"opaque"`
						} else {
							metadataCount++
							for _, marker := range value.markers {
								markerCount++
								want = marker
							}
						}
						members = append(members, key+":"+value.raw)
					}
					body := "{" + strings.Join(members, ",") + "}"
					marker, ambiguous := codexSessionMarker(ojson.Parse(body))
					wantAmbiguous := markerCount > 1 || (markerCount > 0 && metadataCount > 1)
					if marker.Raw != want || ambiguous != wantAmbiguous {
						t.Fatalf("got (%q,%v), want (%q,%v): %s", marker.Raw, ambiguous, want, wantAmbiguous, body)
					}
					count++
				}
			}
		}
	}
	t.Logf("checked %d marker occurrence/type/escaped-name combinations", count)
}

func TestCodexReadingValidationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		duplicate  bool
	}{
		{"large numbers", `{"unknown":` + strings.Repeat("9", 64<<10) + `,"nested":[1e400,-0.0,9007199254740993,{"raw":"{\"a\":1,\"a\":2}"}]}`, false},
		{"escaped duplicate root", `{"client_metadata":null,"client_metad\u0061ta":{}}`, true},
		{"escaped duplicate nested", `{"tools":[{"parameters":{"properties":{"a":1,"\u0061":2}}}]}`, true},
		{"array duplicate object", `[{"value":1,"value":2}]`, true},
		{"unknown duplicate string", `{"unknown":"{\"a\":1,\"a\":2}"}`, false},
		{"malformed retains validity policy", `{"a":1,"a":2`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := []byte(tc.body)
			before := bytes.Clone(original)
			if err := codexIdentityCheckOriginalJSONKeys(original, nil); (err != nil) != tc.duplicate {
				t.Fatalf("original boundary: %v; duplicate=%v", err, tc.duplicate)
			}
			if err := codexIdentityCheckJSONKeys(original); (err != nil) != tc.duplicate {
				t.Fatalf("final boundary: %v; duplicate=%v", err, tc.duplicate)
			}
			if !bytes.Equal(original, before) {
				t.Fatal("read-only validation mutated original bytes")
			}
		})
	}
	if err := codexIdentityCheckTurnJSONKeys(`{"unknown":1e400,"unknown":9007199254740993}`); err != nil {
		t.Fatalf("opaque turn extension was interpreted: %v", err)
	}
	if err := codexIdentityCheckTurnJSONKeys(`{"unknown":1e400,"session_id":"first","session_i\u0064":"second"}`); err == nil {
		t.Fatal("escaped semantic turn duplicate was accepted")
	}
}

func codexReadingFixtures() map[string]string {
	metadata := `"client_metadata":{"session_id":"reader-session","cpa_session_instructions":"start"},"model":"gpt-5.1"`
	return map[string]string{
		"Small":             "{" + metadata + `,"input":[{"role":"user","content":"hello"}]}`,
		"History64":         "{" + metadata + `,"input":[` + strings.TrimSuffix(strings.Repeat(`{"role":"user","content":"hello","turn":9007199254740993},`, 64), ",") + `]}`,
		"Tools32":           "{" + metadata + `,"tools":[` + strings.TrimSuffix(strings.Repeat(`{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}},`, 32), ",") + `]}`,
		"Number64KiBFirst":  `{"unknown":` + strings.Repeat("9", 64<<10) + "," + metadata + `}`,
		"Number64KiBLast":   "{" + metadata + `,"unknown":` + strings.Repeat("9", 64<<10) + `}`,
		"Escaped64KiBFirst": `{"unknown":"` + strings.Repeat(`\u0061`, (64<<10)/6) + `",` + metadata + `}`,
		"Escaped64KiBLast":  "{" + metadata + `,"unknown":"` + strings.Repeat(`\u0061`, (64<<10)/6) + `"}`,
		"MetadataNumber64K": `{"client_metadata":{"unknown":` + strings.Repeat("9", 64<<10) + `,"cpa_session_instructions":"start"}}`,
	}
}

func BenchmarkCodexReading(b *testing.B) {
	for _, name := range []string{"Small", "History64", "Tools32", "Number64KiBFirst", "Number64KiBLast", "Escaped64KiBFirst", "Escaped64KiBLast", "MetadataNumber64K"} {
		body := []byte(codexReadingFixtures()[name])
		b.Run("Marker/"+name, func(b *testing.B) {
			root := ojson.Parse(string(body))
			b.ReportAllocs()
			for b.Loop() {
				_, _ = codexSessionMarker(root)
			}
		})
		b.Run("Keys/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = codexIdentityCheckObjectKeys(body)
			}
		})
	}
}

func BenchmarkCodexReadingNoMarker(b *testing.B) {
	for _, name := range []string{"Small", "History64", "Tools32", "Number64KiBFirst", "Number64KiBLast", "Escaped64KiBFirst", "Escaped64KiBLast", "MetadataNumber64K"} {
		doc := ojson.NewDocString(codexReadingFixtures()[name])
		if errDelete := doc.Delete(codexSessionInstructionPath); errDelete != nil {
			b.Fatal(errDelete)
		}
		root := ojson.Parse(doc.String())
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = codexSessionMarker(root)
			}
		})
	}
}

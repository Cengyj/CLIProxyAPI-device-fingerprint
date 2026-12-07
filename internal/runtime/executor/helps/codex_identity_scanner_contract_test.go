package helps

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexIdentityScannerContainerContract(t *testing.T) {
	// These lexical fixtures preserve escaped key spellings and duplicates.
	// A map-based decoder would erase the ambiguity this guard must detect.
	for _, tc := range []struct {
		name, raw string
		reject    bool
	}{
		{"array_indexes_are_not_member_names", `[0,0,1,1,{"0":0},{"0":1},[0,0],"0"]`, false},
		{"same_key_in_sibling_objects", `{"items":[{"name":1},{"name":2}]}`, false},
		{"escaped_slash_duplicate", `{"a/b":1,"a\/b":2}`, true},
		{"supplementary_unicode_duplicate", `{"😀":1,"\ud83d\ude00":2}`, true},
		{"escaped_control_duplicate", `{"\u0000":1,"\u0000":2}`, true},
		{"escaped_quote_duplicate", `{"quote\"":1,"quote\u0022":2}`, true},
		{"wide_object_duplicate", `{"a":1,"b":2,"c":3,"d":4,"e":5,"f":6,"g":7,"h":8,"i":9,"j":10,"\u0061":11}`, true},
		{"large_numbers_are_read_only", `{"positive":18446744073709551616001,"negative":-18446744073709551616001,"exp":1.234567890123456789e123}`, false},
		{"ordinary_strings_are_opaque", `{"arguments":"{\"same\":1,\"same\":2}","text":"[{}]"}`, false},
		{"case_sensitive_names", `{"a":1,"A":2}`, false},
		{"scalar_string", `"{\"same\":1,\"same\":2}"`, false},
		{"scalar_number", `18446744073709551616001`, false},
		{"scalar_true", `true`, false},
		{"scalar_null", `null`, false},
		{"empty_input_keeps_existing_handling", ``, false},
		{"malformed_input_keeps_existing_handling", `{"a":1,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			before := bytes.Clone(raw)
			for name, errCheck := range map[string]error{
				"original": codexIdentityCheckOriginalJSONKeys(raw, nil),
				"final":    codexIdentityCheckJSONKeys(raw),
			} {
				if tc.reject {
					assertIdentityValidationRejection(t, errCheck, "duplicate JSON key")
				} else if errCheck != nil {
					t.Errorf("%s guard rejected non-ambiguous input: %v", name, errCheck)
				}
			}
			if !bytes.Equal(raw, before) {
				t.Fatal("read-only guard changed caller-owned bytes")
			}
		})
	}
}

func TestCodexIdentityScannerWideObjectKeys(t *testing.T) {
	const width = 96
	members := make([]string, width)
	for i := range members {
		members[i] = fmt.Sprintf(`"field%d":%d`, i, i)
	}
	unique := strings.Join(members, ",")
	for _, tc := range []struct {
		name, raw string
		reject    bool
	}{
		{"wide_siblings", `[{` + unique + `},{` + unique + `}]`, false},
		{"sixteenth_key_repeats_first", `{` + strings.Join(members[:15], ",") + `,"fiel\u00640":1}`, true},
		{"seventeenth_key_repeats_sixteenth", `{` + strings.Join(members[:16], ",") + `,"fiel\u006415":1}`, true},
		{"first_key_after_promotion", `{` + unique + `,"fiel\u00640":1}`, true},
		{"last_key_after_promotion", `{` + unique + `,"fiel\u006495":1}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !ojson.Valid(tc.raw) {
				t.Fatal("invalid lexical fixture")
			}
			raw := []byte(tc.raw)
			for _, err := range []error{codexIdentityCheckOriginalJSONKeys(raw, nil), codexIdentityCheckJSONKeys(raw)} {
				if tc.reject {
					assertIdentityValidationRejection(t, err, "duplicate JSON key")
				} else if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCodexIdentityScannerTraversalGrowth(t *testing.T) {
	const depth, width = 256, 256
	// Keep the repeated member name local to each nested object.
	deepValid := strings.Repeat(`{"node":[`, depth) + `{"leaf":1}` + strings.Repeat(`]}`, depth)
	deepDuplicate := strings.Repeat(`{"node":[`, depth) + `{"leaf":1,"le\u0061f":2}` + strings.Repeat(`]}`, depth)
	wideValid := `[` + strings.Repeat(`{"same":1},`, width-1) + `{"same":2}]`
	wideDuplicate := `[` + strings.Repeat(`{"same":1},`, width-1) + `{"same":1,"same":2}]`
	for _, tc := range []struct {
		name, raw string
		reject    bool
	}{
		{"deep_valid", deepValid, false},
		{"deep_duplicate", deepDuplicate, true},
		{"wide_valid", wideValid, false},
		{"wide_duplicate", wideDuplicate, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !ojson.Valid(tc.raw) {
				t.Fatal("invalid lexical fixture")
			}
			for name, errCheck := range map[string]error{
				"original": codexIdentityCheckOriginalJSONKeys([]byte(tc.raw), nil),
				"final":    codexIdentityCheckJSONKeys([]byte(tc.raw)),
			} {
				if tc.reject {
					assertIdentityValidationRejection(t, errCheck, "duplicate JSON key")
				} else if errCheck != nil {
					t.Errorf("%s guard rejected valid container traversal: %v", name, errCheck)
				}
			}
		})
	}
}

func TestCodexIdentityScannerTurnBoundaryUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, raw   string
		finalReject bool
	}{
		{"unknown_extensions_stay_opaque", `{"client_metadata":{"x-codex-turn-metadata":"{\"unknown\":1,\"unknown\":2,\"extension\":{\"nested\":1,\"nested\":2}}"}}`, false},
		{"semantic_members_are_checked_finally", `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"a\",\"session_\\u0069d\":\"b\"}"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			if errCheck := codexIdentityCheckOriginalJSONKeys(raw, nil); errCheck != nil {
				t.Fatalf("original guard moved turn normalization ahead of projection: %v", errCheck)
			}
			errCheck := codexIdentityCheckJSONKeys(raw)
			if tc.finalReject {
				assertIdentityValidationRejection(t, errCheck, "duplicate JSON key in turn metadata")
			} else if errCheck != nil {
				t.Fatal(errCheck)
			}
		})
	}
}

package helps

import "testing"

func TestCodexIdentityHistoryParent(t *testing.T) {
	for _, tc := range []struct {
		name, raw, parent string
		ok                bool
	}{
		{"none", `{"input":[{"previous_response_id":"nested"}]}`, "", true},
		{"blank", `{"previous_response_id":"  "}`, "", true},
		{"escaped", `{"\u0070revious_response_id":"  exact "}`, "exact", true},
		{"upper", `{"PREVIOUS_RESPONSE_ID":"current"}`, "current", true},
		{"case-conflict", `{"PREVIOUS_RESPONSE_ID":"current","previous_response_id":"old"}`, "", false},
		{"escaped-conflict", `{"previous_response_id":"current","\u0070revious_response_id":"old"}`, "", false},
		{"unknown", `{"other":"extension","previous_response_id":"current","input":[]}`, "current", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, unique := CodexHistoryParent([]byte(tc.raw))
			if unique != tc.ok || unique && parent != tc.parent {
				t.Fatal("ambiguous or missing parent")
			}
		})
	}
}

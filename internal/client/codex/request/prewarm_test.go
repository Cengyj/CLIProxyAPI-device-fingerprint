package codexrequest

import (
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestMergePrewarmInputDoc(t *testing.T) {
	for _, tc := range []struct{ name, previous, next, want string }{
		{"ordered", `[{"role":"user","content":"warm"}]`, `[{"role":"user","content":"next"}]`, `[{"role":"user","content":"warm"},{"role":"user","content":"next"}]`},
		{"missing_previous", "", `[null,7,false]`, `[null,7,false]`},
		{"null_previous", `null`, `[{"type":"message","id":"next"}]`, `[{"type":"message","id":"next"}]`},
		{"empty_next", `[{"type":"message","id":"warm"}]`, `[]`, `[{"type":"message","id":"warm"}]`},
		{"duplicate_item_and_call_ids", `[{"id":"same","type":"message","content":"warm"},{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"}]`, `[{"id":"same","type":"message","content":"next"},{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"}]`, `[{"id":"same","type":"message","content":"warm"},{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"},{"id":"same","type":"message","content":"next"},{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":` + tc.next + `,"model":null,"instructions":{"original":true},"previous_response_id":"unchanged","unknown":[1,2]}`)
			if err := MergePrewarmInputDoc(doc, tc.previous); err != nil {
				t.Fatal(err)
			}
			if got := doc.Get("input").Raw; got != tc.want {
				t.Fatalf("merged input=%s want=%s", got, tc.want)
			}
			if doc.Get("model").Raw != "null" || doc.Get("instructions").Raw != `{"original":true}` || doc.Get("previous_response_id").String() != "unchanged" || doc.Get("unknown").Raw != `[1,2]` {
				t.Fatalf("merge changed non-input fields: %s", doc.String())
			}
		})
	}
	for _, previous := range []string{`"text"`, `{}`, `1`, `false`} {
		t.Run("invalid_previous="+previous, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":[{"role":"user","content":"next"}]}`)
			before := strings.Clone(doc.String())
			if err := MergePrewarmInputDoc(doc, previous); err == nil || doc.String() != before {
				t.Fatalf("invalid previous was accepted or partially changed the payload: err=%v body=%s", err, doc.String())
			}
		})
	}
	for _, next := range []string{"", "null", `"text"`, `{}`, `1`, `false`} {
		t.Run("invalid_next="+next, func(t *testing.T) {
			raw := `{}`
			if next != "" {
				raw = `{"input":` + next + `}`
			}
			doc := ojson.NewDocString(raw)
			before := strings.Clone(doc.String())
			if err := MergePrewarmInputDoc(doc, `[]`); err == nil || doc.String() != before {
				t.Fatalf("invalid next was accepted or partially changed the payload: err=%v body=%s", err, doc.String())
			}
		})
	}
}

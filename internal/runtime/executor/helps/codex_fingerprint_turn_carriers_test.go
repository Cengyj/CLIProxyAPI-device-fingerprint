package helps

import (
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

// Fixed LP-HMAC vectors, independently computed for synthetic-account and
// the empty caller. Never infer the expected source from the projected body.
func TestCodexFingerprintDeviceTurnCarriers(t *testing.T) {
	const (
		p = "29c6ea5c-62b8-4205-bed9-23af7c0db779"
		a = "562e2ab4-5b8e-4189-b580-21bb5c436f2b"
		b = "861c0f39-3e62-42a9-a1a7-aaeea7ee9afb"
	)
	for _, tc := range []struct {
		name, flat, inner                               string
		flatID, flatAlias, flatTime, id, alias, started string
	}{
		{"only-id", `{}`, `{"turn_id":"U1"}`, "", "", "", a, "", ""},
		{"only-time", `{}`, `{"turn_started_at_unix_ms":3}`, "", "", "", "", "", "3"},
		{"neither", `{}`, `{}`, "", "", "", "", "", ""},
		{"duplicate-value", `{"turn_id":"U1"}`, `{"turn_id":"U1"}`, a, "", "", a, "", ""},
		{"split", `{"turn_started_at_unix_ms":4}`, `{"turn-id":"U1"}`, "", "", "4", "", a, ""},
		{"conflicting-objects", `{"turn_id":"U1","turn_started_at_unix_ms":7}`, `{"turn_id":"U2","turn_started_at_unix_ms":8}`, a, "", "7", b, "", "8"},
		{"same-ms", `{"turn_id":"U1","turn_started_at_unix_ms":7}`, `{"turn_id":"U2","turn_started_at_unix_ms":7}`, a, "", "7", b, "", "7"},
		{"alias-priority", `{"turn-id":"U2","turn_id":"U1"}`, `{"turn-id":"U1","turn_id":"U2"}`, a, a, "", b, b, ""},
		{"malformed-slots", `{"turn-id":"U1","turn_id":null}`, `{"turn_id":21,"turn-id":"U2","turn_started_at_unix_ms":null}`, "null", a, "", "21", b, "null"},
		{"wrong-time", `{"turn_id":"U1","turn_started_at_unix_ms":"x"}`, `{"turn-id":"U2","turn_started_at_unix_ms":false}`, a, "", `"x"`, "", b, "false"},
		{"non-string", `{"turn_id":false}`, `{"turn_id":" ","turn-id":{}}`, "false", "", "", `" "`, "{}", ""},
	} {
		for _, task := range []string{"P", "C1", "C2"} {
			t.Run(tc.name+"/"+task, func(t *testing.T) {
				headers := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}, "X-Codex-Turn-Metadata": {
					" ", `{"turn-id":"OTHER","turn_id":"UP","turn_started_at_unix_ms":1}`, `{"turn_id":"OTHER"}`}}
				source := ojson.NewDocString(`{"input":[{"turn_id":"business","turn_started_at_unix_ms":1}],"client_metadata":` + tc.flat + `}`)
				thread := map[string]string{"P": "T", "C1": "T1", "C2": "T2"}[task]
				for k, v := range map[string]string{"session_id": task, "thread_id": thread, "x-codex-turn-metadata": tc.inner} {
					if err := source.Set("client_metadata."+k, v); err != nil {
						t.Fatal(err)
					}
				}
				raw := source.Bytes()
				in, err := CaptureCodexFingerprintInput(headers, raw, "", true)
				if err != nil {
					t.Fatal(err)
				}
				s := namespaceFixture(t, "device", "synthetic-account", "", "", namespaceFixtureSeed, in)
				ctx := WithCodexFingerprintSnapshot(t.Context(), s)
				for range 2 {
					h := headers.Clone()
					doc := ojson.NewDoc(raw)
					if err := ApplyCodexFingerprintHeaders(ctx, h); err != nil {
						t.Fatal(err)
					}
					if err := ApplyCodexFingerprintBody(ctx, doc, true, false); err != nil {
						t.Fatal(err)
					}
					if len(h.Values("X-Codex-Turn-Metadata")) != 1 || doc.Get("input.0.turn_id").Str != "business" || *CodexFingerprintFromContext(ctx) != *s {
						t.Fatal("header cardinality, business input or snapshot changed")
					}
					flat := doc.Get("client_metadata")
					for _, part := range []struct {
						name             string
						v                ojson.Result
						id, alias, stamp string
					}{
						{"parent", ojson.Parse(h.Get("X-Codex-Turn-Metadata")), p, p, "1"},
						{"flat", flat, tc.flatID, tc.flatAlias, tc.flatTime},
						{"nested", ojson.Parse(flat.Get("x-codex-turn-metadata").Str), tc.id, tc.alias, tc.started},
					} {
						for k, want := range map[string]string{"turn_id": part.id, "turn-id": part.alias, "turn_started_at_unix_ms": part.stamp} {
							got := part.v.Get(k)
							value := got.Raw
							if k != "turn_started_at_unix_ms" && got.Type == ojson.String && got.Str != " " {
								value = got.Str
							}
							if value != want {
								t.Errorf("%s %s=%q want %q", part.name, k, value, want)
							}
						}
					}
				}
			})
		}
	}
}

func TestCodexFingerprintDeviceTurnDuplicateKeys(t *testing.T) {
	for _, raw := range []string{`{"turn_id":"a","turn_id":"a"}`, `{"turn-id":null,"turn-\u0069d":"b"}`, `{"turn_started_at_unix_ms":1,"turn_started_at_unix_ms":2}`} {
		doc := ojson.NewDocString("{}")
		if err := doc.Set("client_metadata.x-codex-turn-metadata", raw); err != nil {
			t.Fatal(err)
		}
		for _, body := range [][]byte{doc.Bytes(), []byte(`{"client_metadata":` + raw + `}`)} {
			if _, err := CaptureCodexFingerprintInput(nil, body, "", true); err == nil {
				t.Errorf("accepted duplicate in %s", body)
			}
		}
		h := http.Header{"X-Codex-Turn-Metadata": {`{}`, raw}}
		if _, err := CaptureCodexFingerprintInput(h, nil, "", true); err == nil {
			t.Errorf("accepted managed duplicate in later value %s", raw)
		}
	}
}

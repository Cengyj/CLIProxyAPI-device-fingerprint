package session

import (
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
)

func TestSessionObjectReadingSemantics(t *testing.T) {
	for _, tc := range []struct {
		name, body, path, raw string
		kind                  ojson.Type
	}{
		{"escaped first null", `{"metad\u0061ta":null,"metadata":{"user_id":"later"}}`, "metadata.user_id", "", ojson.Null},
		{"first missing child", `{"metadata":{"other":1},"metadata":{"user_id":"later"}}`, "metadata.user_id", "", ojson.Null},
		{"nested first null", `{"metadata":{"user_id":null,"user_id":"later"}}`, "metadata.user_id", "null", ojson.Null},
		{"ordinary duplicate fallback", `{"extra_body":{"other":1},"extra_body":{"session_id":"later"}}`, "extra_body.session_id", `"later"`, ojson.String},
		{"escaped ordinary fallback", `{"extra_bod\u0079":{"other":1},"extra_body":{"session_id":"later"}}`, "extra_body.session_id", `"later"`, ojson.String},
		{"raw integer", `{"thread_id":9007199254740993}`, "thread_id", "9007199254740993", ojson.Number},
		{"raw exponent", `{"thread_id":1e400}`, "thread_id", "1e400", ojson.Number},
		{"raw negative zero", `{"thread_id":-0.0}`, "thread_id", "-0.0", ojson.Number},
		{"array value", `{"thread_id":[1,null,"two"]}`, "thread_id", `[1,null,"two"]`, ojson.JSON},
		{"object value", `{"thread_id":{"raw":9007199254740993}}`, "thread_id", `{"raw":9007199254740993}`, ojson.JSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := newSessionObject(ojson.Parse(tc.body))
			for i := 0; i < 2; i++ {
				got := obj.Get(tc.path)
				if got.Raw != tc.raw || got.Type != tc.kind {
					t.Fatalf("read %d: got type=%v raw=%q, want type=%v raw=%q", i, got.Type, got.Raw, tc.kind, tc.raw)
				}
				if tc.raw == "1e400" && !math.IsInf(got.Num, 1) {
					t.Fatalf("selected numeric value lost its parsed representation: %v", got.Num)
				}
			}
		})
	}
	for _, key := range []string{"", "a.b", "*", "#", "@keys", "x|y", `a\b`, "雪"} {
		quoted := string(ojson.AppendJSONString(nil, key))
		body := "{" + quoted + ":null," + quoted + ":\"later\"}"
		got := getFirstWinsObjectField(ojson.Parse(body), key)
		if got.Type != ojson.Null || got.Raw != "null" {
			t.Errorf("literal key %q selected %q instead of first null", key, got.Raw)
		}
		if !strings.Contains(key, ".") {
			obj := newSessionObject(ojson.Parse(body))
			if value := obj.Get(key); value.Type != ojson.Null || value.Raw != "null" {
				t.Errorf("indexed literal key %q selected %q instead of first null", key, value.Raw)
			}
		}
	}
	for _, tc := range []struct{ body, raw string }{
		{`[null,"later"]`, `null`},
		{`[9007199254740993,{"session_id":"later"}]`, `9007199254740993`},
		{`[{"session_id":"first"},{"session_id":"later"}]`, `{"session_id":"first"}`},
		{`[]`, ``},
		{`null`, ``},
	} {
		obj := newSessionObject(ojson.Parse(tc.body))
		if got := obj.Get(""); got.Raw != tc.raw {
			t.Errorf("array/scalar root %s: empty key = %q, want %q", tc.body, got.Raw, tc.raw)
		}
		if got := obj.Get("session_id"); got.Exists() {
			t.Errorf("array/scalar root %s: exposed array member identity %q", tc.body, got.Raw)
		}
	}
}

func TestSessionReadingOwnsReturnedIdentity(t *testing.T) {
	payload := []byte(`{"unknown":9007199254740993,"session_id":"owned-session","parent_session_id":"owned-parent","metadata":{"agent_id":"owned-agent"}}`)
	info, ok := ExtractSessionInfo(nil, payload, nil)
	if !ok || info.SessionID != "session:owned-session:agent:owned-agent" || info.ParentSessionID != "session:owned-parent" {
		t.Fatalf("unexpected session: %#v, %v", info, ok)
	}
	for i := range payload {
		payload[i] = 'x'
	}
	if info.SessionID != "session:owned-session:agent:owned-agent" || info.ParentSessionID != "session:owned-parent" || info.AgentName != "owned-agent" {
		t.Fatalf("returned identity retained borrowed input: %#v", info)
	}
}

func FuzzSessionFirstMemberReading(f *testing.F) {
	for _, seed := range []struct{ body, key string }{
		{`{"user_id":null,"user_id":"later"}`, "user_id"},
		{`{"user_\u0069d":null,"user_id":"later"}`, "user_id"},
		{`{"":null,"":"later"}`, ""},
		{`{"@keys":1e400,"unknown":9007199254740993}`, "@keys"},
		{`{"a.b":{"raw":"{\"x\":1}"},"a":{"b":2}}`, "a.b"},
		{`{"*":-0.0,"#":null,"x|y":[1,2]}`, "x|y"},
	} {
		f.Add(seed.body, seed.key)
	}
	f.Fuzz(func(t *testing.T, body, target string) {
		if len(body) > 32<<10 || !ojson.Valid(body) || !ojson.Parse(body).IsObject() {
			return
		}
		// The independent stream API preserves occurrence order and raw values.
		// It does not use ojson path matching or its key enumeration.
		decoder := json.NewDecoder(strings.NewReader(body))
		if _, errToken := decoder.Token(); errToken != nil {
			t.Fatal(errToken)
		}
		want := ""
		for decoder.More() {
			key, errKey := decoder.Token()
			if errKey != nil {
				t.Fatal(errKey)
			}
			var raw json.RawMessage
			if errDecode := decoder.Decode(&raw); errDecode != nil {
				t.Fatal(errDecode)
			}
			if key == target && want == "" {
				want = string(raw)
			}
		}
		root := ojson.Parse(body)
		if got := getFirstWinsObjectField(root, target); got.Raw != want {
			t.Fatalf("literal member %q: got %q, want first raw %q in %s", target, got.Raw, want, body)
		}
		if !strings.Contains(target, ".") {
			if got := newSessionObject(root).GetFirstWins(target); got.Raw != want {
				t.Fatalf("indexed member %q: got %q, want first raw %q in %s", target, got.Raw, want, body)
			}
		}
	})
}

func sessionReadingFixtures() map[string]string {
	metadata := `"metadata":{"user_id":"reader-user"},"client_metadata":{"session_id":"reader-session"},"model":"gpt-5.1"`
	return map[string]string{
		"Small":             "{" + metadata + `,"input":[{"role":"user","content":"hello"}]}`,
		"History64":         "{" + metadata + `,"input":[` + strings.TrimSuffix(strings.Repeat(`{"role":"user","content":"hello","turn":9007199254740993},`, 64), ",") + `]}`,
		"Tools32":           "{" + metadata + `,"tools":[` + strings.TrimSuffix(strings.Repeat(`{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}},`, 32), ",") + `]}`,
		"Number64KiBFirst":  `{"unknown":` + strings.Repeat("9", 64<<10) + "," + metadata + `}`,
		"Number64KiBLast":   "{" + metadata + `,"unknown":` + strings.Repeat("9", 64<<10) + `}`,
		"Escaped64KiBFirst": `{"unknown":"` + strings.Repeat(`\u0061`, (64<<10)/6) + `",` + metadata + `}`,
		"Escaped64KiBLast":  "{" + metadata + `,"unknown":"` + strings.Repeat(`\u0061`, (64<<10)/6) + `"}`,
		"MetadataNumber64K": `{"metadata":{"unknown":` + strings.Repeat("9", 64<<10) + `,"user_id":"reader-user"}}`,
	}
}

func BenchmarkSessionReading(b *testing.B) {
	headers := http.Header{"Session-Id": {"header-session"}}
	for _, name := range []string{"Small", "History64", "Tools32", "Number64KiBFirst", "Number64KiBLast", "Escaped64KiBFirst", "Escaped64KiBLast", "MetadataNumber64K"} {
		body := []byte(sessionReadingFixtures()[name])
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = ExtractSessionInfo(headers, body, nil)
			}
		})
	}
}

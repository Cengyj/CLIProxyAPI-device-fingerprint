package helps

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexFingerprintDeclaredCarriers(t *testing.T) {
	expected := map[string][2]string{
		"installation": {"x-codex-installation-id installation_id", "installation_id x-codex-installation-id"},
		"session":      {"session_id session-id", "session_id session-id"},
		"thread":       {"thread_id thread-id", "thread_id thread-id"},
		"window":       {"x-codex-window-id window_id", "window_id x-codex-window-id"},
		"request":      {"x-client-request-id client_request_id", "x-client-request-id client_request_id"},
		"turn":         {"turn_id turn-id", "turn_id turn-id"},
		"time":         {"turn_started_at_unix_ms", "turn_started_at_unix_ms"},
	}
	for _, f := range CodexFingerprintFields() {
		if len(f.Metadata) == 0 && len(f.Embedded) == 0 {
			continue
		}
		names, ok := expected[f.Kind]
		if !ok || !slices.Equal(strings.Fields(names[0]), f.Metadata) || !slices.Equal(strings.Fields(names[1]), f.Embedded) {
			t.Fatalf("unexpected aliases for %s", f.Kind)
		}
		delete(expected, f.Kind)
		for _, name := range strings.Fields(names[0]) {
			duplicates := `{"` + name + `":"first","` + name + `":"second"}`
			flat := []byte(`{"client_metadata":` + duplicates + `}`)
			if _, err := CaptureCodexFingerprintInput(nil, flat, "", true); err == nil {
				t.Errorf("flat duplicate %s accepted", name)
			}
			if _, err := CaptureCodexFingerprintInput(http.Header{"X-Codex-Turn-Metadata": {duplicates}}, nil, "", true); err == nil {
				t.Errorf("nested duplicate %s accepted", name)
			}
			if _, err := CaptureCodexFingerprintInput(nil, []byte(`{"input":[`+duplicates+`]}`), "", true); err != nil {
				t.Errorf("business duplicate %s rejected", name)
			}
		}
	}
	if len(expected) != 0 {
		t.Fatalf("missing carriers %v", expected)
	}
}

func TestCodexFingerprintConnectionBoundaries(t *testing.T) {
	key := func(owner, caller string, h http.Header) string {
		return CodexFingerprintConnectionKey(WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{
			Mode: "session", CredentialID: owner, Caller: caller, IdentityProfile: "isolated-v2",
		}), h)
	}
	for _, pair := range [][2]http.Header{
		{{"Field": {"x", "yz"}}, {"Field": {"xy", "z"}}},
		{{"Field": {"x\x00y"}}, {"Field": {"x", "y"}}},
		{{"Field": {"value"}}, {"Fiel": {"dvalue"}}},
		{{"X-Codex-Turn-Metadata": {`{"turn_id":"123"}`}}, {"X-Codex-Turn-Metadata": {`"{}"`}}},
		{{"X-Codex-Turn-Metadata": {`{"m":[]}`}}, {"X-Codex-Turn-Metadata": {`{"m":{}}`}}},
	} {
		a := key("A", "caller", pair[0])
		if a == key("A", "caller", pair[1]) || a == key("B", "caller", pair[0]) || a == key("A", "other", pair[0]) {
			t.Error("stable boundary collapsed")
		}
	}
}

func TestCodexFingerprintChildDetachedAndBounded(t *testing.T) {
	raw := []byte(`{"client_metadata":{"session_id":"C","thread_id":"TC","window_id":"TC:0","client_request_id":"RR"},"input":[{"window_id":"leave","client_request_id":"business"}]}`)
	headers := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}, "X-Codex-Window-Id": {"T:0"}, "X-Client-Request-Id": {"RP"}}
	in, err := CaptureCodexFingerprintInput(headers, raw, "", true)
	if err != nil {
		t.Fatal(err)
	}
	original := string(raw)
	clear(raw)
	if in.childWindow != "TC:0" || in.childRequest != "RR" {
		t.Fatal("retained request buffer")
	}
	s := namespaceFixture(t, "device", "a", "b", "c", namespaceFixtureSeed, in)
	ctx := WithCodexFingerprintSnapshot(t.Context(), s)
	s.Source.childWindow = "modified"
	exported := CodexFingerprintFromContext(ctx)
	exported.Source.childRequest = "changed"
	if fingerprintView(ctx).Source != in {
		t.Fatal("detached mutation reached operation")
	}
	doc := ojson.NewDocString(original)
	if err := ApplyCodexFingerprintBody(ctx, doc, false, false); err != nil {
		t.Fatal(err)
	}
	if doc.Get("input.0.window_id").Str != "leave" || doc.Get("input.0.client_request_id").Str != "business" {
		t.Fatal("business keys were overwritten")
	}
	if doc.Get("client_metadata.x-codex-window-id").Exists() || doc.Get("client_metadata.x-client-request-id").Exists() {
		t.Fatal("restricted endpoint gained carriers")
	}
	legacy, err := CaptureCodexFingerprintInput(headers, []byte(original), "", false)
	if err != nil || legacy.childWindow != "" || legacy.childRequest != "" {
		t.Fatal("legacy accepted a child override")
	}
}

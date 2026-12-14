package helps

import (
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

// Values are computed with the independent framed HMAC oracle in the lab.
func TestCodexFingerprintDeviceChildCarriers(t *testing.T) {
	const (
		childT     = "8c790a2e-0719-4fe8-a779-f36f496b3d4d"
		parentT    = "a645542d-8c91-4f17-ac0f-17a37ca00f76"
		childR     = "cd2f2eef-264d-4ae3-8233-86c7587128f1"
		parentR    = "e21804e3-f9b7-42e7-bb15-7af448ab621d"
		inheritedW = "88249dee-5ee0-4132-a64d-2b0cbaec70c2"
	)
	for _, tc := range []struct {
		name, metadata, window, request string
	}{
		{"child", `{"session_id":"C1","thread_id":"T1","window_id":"T1:0","client_request_id":"R1"}`, childT + ":0", childR},
		{"custom", `{"session_id":"C1","thread_id":"T1","window_id":"custom","client_request_id":"R1"}`, "08f8b3dd-8b3e-4417-9367-c8669b6ba6ff", childR},
		{"ordinal", `{"session_id":"C1","thread_id":"T1","window_id":"T1:3","client_request_id":"R1"}`, "09e5d0cb-c2d3-4aaa-8718-78aaacfecc42", childR},
		{"no-child", `{"session_id":"P","thread_id":"T1","window_id":"T1:0","client_request_id":"R1"}`, parentT + ":0", parentR},
		{"session-conflict", `{"session_id":"C1","session-id":"C2","thread_id":"T1","window_id":"T1:0","client_request_id":"R1"}`, parentT + ":0", parentR},
		{"window-conflict", `{"session_id":"C1","thread_id":"T1","window_id":"T1:0","x-codex-window-id":"other","client_request_id":"R1"}`, inheritedW, childR},
		{"request-conflict", `{"session_id":"C1","thread_id":"T1","window_id":"T1:0","client_request_id":"R1","x-client-request-id":"other"}`, childT + ":0", parentR},
		{"nested", `{"session_id":"C1","thread_id":"T1","x-codex-turn-metadata":"{\"window_id\":\"T1:0\",\"client_request_id\":\"R1\",\"other\":9007199254740993}"}`, childT + ":0", childR},
		{"absent", `{"session_id":"C1","thread_id":"T1"}`, inheritedW, parentR},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}, "X-Codex-Window-Id": {"T:0"}, "X-Client-Request-Id": {"RP"}}
			raw := []byte(`{"client_metadata":` + tc.metadata + `,"prompt_cache_key":"P"}`)
			in, err := CaptureCodexFingerprintInput(header, raw, "", true)
			if err != nil {
				t.Fatal(err)
			}
			doc := ojson.NewDocString(string(raw))
			clear(raw)
			snap := namespaceFixture(t, "device", "a", "b", "c", namespaceFixtureSeed, in)
			ctx := WithCodexFingerprintSnapshot(t.Context(), snap)
			if err := ApplyCodexFingerprintBody(ctx, doc, true, false); err != nil {
				t.Fatal(err)
			}
			if *CodexFingerprintFromContext(ctx) != *snap {
				t.Fatal("body projection mutated transport")
			}
			if err := ApplyCodexFingerprintHeaders(ctx, header); err != nil {
				t.Fatal(err)
			}
			if header.Get("X-Codex-Window-Id") != parentT+":0" || header.Get("X-Client-Request-Id") != parentR {
				t.Fatal("parent headers changed")
			}
			flat := doc.Get("client_metadata")
			for _, obj := range []ojson.Result{flat, ojson.Parse(flat.Get("x-codex-turn-metadata").String())} {
				if !obj.IsObject() {
					continue
				}
				for name, want := range map[string]string{"window_id": tc.window, "x-codex-window-id": tc.window, "client_request_id": tc.request, "x-client-request-id": tc.request} {
					if got := obj.Get(name); got.Exists() && got.String() != want {
						t.Errorf("%s: got %q, want %q", name, got.String(), want)
					}
				}
			}
			if !flat.Get("window_id").Exists() && !flat.Get("x-codex-window-id").Exists() || !flat.Get("client_request_id").Exists() && !flat.Get("x-client-request-id").Exists() {
				t.Fatal("missing projected carrier")
			}
			if tc.name == "nested" {
				inner := ojson.Parse(flat.Get("x-codex-turn-metadata").String())
				if inner.Get("other").Raw != "9007199254740993" || !inner.Get("window_id").Exists() || !inner.Get("client_request_id").Exists() {
					t.Fatal("nested fields lost")
				}
			}
		})
	}
}

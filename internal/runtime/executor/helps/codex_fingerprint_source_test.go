package helps

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexFingerprintSourceRegistry(t *testing.T) {
	for _, field := range CodexFingerprintFields() {
		for _, key := range append(field.Metadata, field.Embedded...) {
			body := fmt.Sprintf(`{"client_metadata":{%q:null,%q:"again"}}`, key, key)
			if _, err := CaptureCodexFingerprintInput(nil, []byte(body), "", true); err == nil {
				t.Errorf("missed duplicate %q", key)
			}
		}
	}
	legacy, err := CaptureCodexFingerprintInput(nil, []byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"S\"}"}}`), "")
	if err != nil || legacy.SessionConflict || legacy.Session != "" {
		t.Fatal("a single embedded legacy session is neither a source nor a conflict")
	}
}

func TestCodexFingerprintPairedChildThread(t *testing.T) {
	parent := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}
	for _, tc := range []struct {
		name, body    string
		h             http.Header
		child, thread string
	}{
		{"flat", `{"client_metadata":{"session_id":"C1","thread_id":"T1"}}`, parent, "C1", "T1"},
		{"second-thread", `{"client_metadata":{"session_id":"C1","thread_id":"T2"}}`, parent, "C1", "T2"},
		{"embedded", `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"C1\",\"thread_id\":\"T1\"}"}}`, parent, "C1", "T1"},
		{"split-carriers", `{"client_metadata":{"session_id":"C1","x-codex-turn-metadata":"{\"thread_id\":\"T1\"}"}}`, parent, "C1", "T1"},
		{"alias", `{"client_metadata":{"session-id":"C1","thread-id":"T1","thread_id":"T1"}}`, parent, "C1", "T1"},
		{"no-parent-thread", `{"client_metadata":{"session_id":"C1","thread_id":"T1"}}`, http.Header{"Session-Id": {"P"}}, "C1", "T1"},
		{"thread-alone", `{"client_metadata":{"session_id":"P","thread_id":"T1"}}`, parent, "", "T"},
		{"same-role-thread-conflict", `{"client_metadata":{"session_id":"C1","thread_id":"T1","thread-id":"T2"}}`, parent, "C1", "T"},
		{"same-role-session-conflict", `{"client_metadata":{"session_id":"C1","session-id":"C2","thread_id":"T1"}}`, parent, "", "T"},
		{"parent-conflict", `{"client_metadata":{"session_id":"C1","thread_id":"T1"}}`, http.Header{"Session-Id": {"P"}, "Thread-Id": {"T", "other"}}, "C1", "T"},
		{"parent-envelope-conflict", `{"client_metadata":{"session_id":"C1","thread_id":"T1"}}`, http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}, "X-Codex-Turn-Metadata": {`{"thread_id":"other"}`}}, "C1", "T"},
		{"root-is-not-a-child", `{"thread_id":"other","client_metadata":{"session_id":"C1","thread_id":"T1"}}`, parent, "C1", "T"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := CaptureCodexFingerprintInput(tc.h, []byte(tc.body), "", true)
			if err != nil {
				t.Fatal(err)
			}
			if input.ChildSession != tc.child {
				t.Fatal("child session changed")
			}
			if tc.h.Get("Thread-Id") != "" && input.Thread != "T" {
				t.Fatal("transport source changed")
			}
			for _, mode := range []config.CodexFingerprintMode{"device", "session", "full"} {
				s := namespaceFixture(t, mode, "account", "", "caller", namespaceFixtureSeed, input)
				ctx := WithCodexFingerprintSnapshot(t.Context(), s)
				d := ojson.NewDocString(tc.body)
				if err := ApplyCodexFingerprintBody(ctx, d, true, false); err != nil {
					t.Fatal(err)
				}
				want := s.Session
				switch mode {
				case "device":
					want = s.namespaceValue("thread", tc.thread)
				case "session":
					expected := CodexFingerprintInput{Session: "P", Thread: tc.thread, ChildSession: tc.child}
					want = namespaceFixture(t, mode, "account", "", "caller", namespaceFixtureSeed, expected).Thread
				}
				meta := d.Get("client_metadata")
				for _, node := range []ojson.Result{meta, ojson.Parse(meta.Get("x-codex-turn-metadata").Str)} {
					for _, key := range []string{"thread_id", "thread-id"} {
						if r := node.Get(key); r.Exists() && r.Str != want {
							t.Errorf("%s: wrong body thread for %s", mode, key)
						}
					}
				}
				if got := CodexFingerprintFromContext(ctx); *got != *s {
					t.Error("body changed original context")
				}
			}
		})
	}
}

func TestCodexFingerprintSourcesOwnInput(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		for _, suffix := range []string{
			`"client_metadata":{"session_id":"session","thread_id":"thread","window_id":"window","turn_id":"turn","client_request_id":"request"}`,
			`"session_id":"session","client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"thread\",\"turn_id\":\"turn\"}"}`,
		} {
			body := append(bytes.Repeat([]byte(" "), 1<<19), []byte("{"+suffix+"}")...)
			input, err := CaptureCodexFingerprintInput(nil, body, "", isolated)
			if err != nil {
				t.Fatal(err)
			}
			clear(body)
			if input.Session != "session" || input.Thread != "thread" || input.Turn != "turn" {
				t.Error("captured fields alias request storage")
			}
			if input.Window != "" && (input.Window != "window" || input.Request != "request") {
				t.Error("auxiliary carrier aliases storage")
			}
		}
	}
}

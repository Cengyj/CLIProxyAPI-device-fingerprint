package helps

import (
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexSessionFullComparison(t *testing.T) {
	auth := codexDeviceTestAuth("fixture", "workspace")
	auth.Metadata["plan_type"] = "team"
	auth.Metadata["chatgpt_user_id"] = "synthetic-member"
	for _, mode := range []string{"session", "full"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}}
			policy := new(CodexDeviceResolver).Resolve(cfg, auth, false, codexDeviceTestURL)
			var previousSession string
			for _, session := range []string{"alpha", "beta"} {
				doc := ojson.NewDocString(`{"client_metadata":{"thread_id":"child","x-codex-turn-metadata":"{\"session_id\":\"body-nested\",\"thread_id\":\"inner-child\",\"turn_id\":\"client-turn\"}"}}`)
				if err := doc.Set("client_metadata.session_id", session); err != nil {
					t.Fatal(err)
				}
				raw := doc.Bytes()
				headers := http.Header{"Session-Id": {"mismatch"}, "Thread-Id": {"mismatch"}, "X-Codex-Turn-Metadata": {`{"session_id":"header","thread_id":"header","turn_id":"header-turn"}`}}
				ids := policy.ResolveSessionIDs(raw, headers)
				if err := policy.ApplyDoc(doc, false, raw); err != nil {
					t.Fatal(err)
				}
				if err := policy.ApplySessionDoc(doc, ids, raw); err != nil {
					t.Fatal(err)
				}
				policy.ApplyHeaders(headers)
				policy.ApplySessionHeaders(headers, ids)
				head := ojson.Parse(headers.Get("X-Codex-Turn-Metadata"))
				body := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").Str)
				t.Logf("session source %s => S=%s T=%s header.turn=%s body.turn=%s", session, ids.SessionID, ids.ThreadID, head.Raw, body.Raw)
				if head.Get("session_id").Str != ids.SessionID || body.Get("session_id").Str != ids.SessionID || head.Get("thread_id").Str != ids.ThreadID || body.Get("thread_id").Str != ids.ThreadID {
					t.Error("nested carriers disagree with resolved session or thread")
				}
				if head.Get("turn_id").Str != "client-turn" || body.Get("turn_id").Str != "client-turn" {
					t.Error("turn carriers split")
				}
				if previousSession != "" && ids.SessionID != previousSession {
					t.Error("one credential yielded multiple sessions")
				}
				if mode == "full" && ids.ThreadID != ids.SessionID {
					t.Error("full thread differs from public session")
				}
				previousSession = ids.SessionID
			}
		})
	}
}

func BenchmarkCodexSessionCarriers(b *testing.B) {
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
	auth := codexDeviceTestAuth("fixture", "workspace")
	auth.Metadata["plan_type"] = "team"
	auth.Metadata["chatgpt_user_id"] = "synthetic-member"
	policy := new(CodexDeviceResolver).Resolve(cfg, auth, false, codexDeviceTestURL)
	raw := []byte(`{"model":"some-model","input":"hello","client_metadata":{"session_id":"original","x-codex-turn-metadata":"{\"thread_id\":\"thread\",\"turn_id\":\"turn\",\"turn_started_at_unix_ms\":10}"}}`)
	original := http.Header{"Session-Id": {"session"}, "Thread-Id": {"thread"}, "X-Codex-Turn-Metadata": {`{"session_id":"session","turn_id":"turn","turn_started_at_unix_ms":10}`}}
	b.ReportAllocs()
	for b.Loop() {
		doc := ojson.NewDoc(raw)
		hdr := original.Clone()
		ids := policy.ResolveSessionIDs(raw, hdr)
		if err := policy.ApplyDoc(doc, false, raw); err != nil {
			b.Fatal(err)
		}
		if err := policy.ApplySessionDoc(doc, ids, raw); err != nil {
			b.Fatal(err)
		}
		policy.ApplyHeaders(hdr)
		policy.ApplySessionHeaders(hdr, ids)
		_ = doc.Bytes()
	}
}

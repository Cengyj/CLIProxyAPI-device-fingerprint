package helps

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Deterministic cross-build comparison. The output contains hashes only.
func TestCodexFingerprintCarrierEquivalence(t *testing.T) {
	heads := []http.Header{
		nil, {"Session-Id": {"P"}, "Thread-Id": {"T"}}, {"Session-Id": {"", "P"}, "Thread_id": {"T", "X"}},
		{"Session-Id": {"P", "Q"}, "Thread-Id": {"T"}}, {"X-Codex-Turn-Metadata": {`{"session_id":"P","thread_id":"T"}`}},
		{"Session-Id": {"P"}, "X-Codex-Turn-Metadata": {"", `{"session_id":"P"}`, `{"session_id":"Q"}`}},
		{"X-Codex-Turn-Metadata": {`{"thread_id":"T","thread_id":"T2"}`}},
		{"Session-Id": {"P"}, "Thread-Id": {"T"}, "X-Codex-Turn-Metadata": {`{"thread_id":"T","window_id":"W"}`}},
	}
	sources := []string{`null`, `" "`, `false`, `9007199254740993`, `"P"`, `"C1"`, `"C2"`, `"T"`, `"T1"`, `"T2"`, `{}`, `[]`, `"\u0020"`}
	hash, before := sha256.New(), sha256.New()
	rows, paired := 0, 0
	for _, isolated := range []bool{false, true} {
		for _, headers := range heads {
			for _, s := range sources {
				for _, u := range sources {
					for _, body := range []string{
						`{"input":[{"session_id":1,"session_id":2}],"client_metadata":{"session_id":` + s + `,"thread_id":` + u + `}}`,
						`{"client_metadata":{"session_id":` + s + `,"thread-id":` + u + `,"thread_id":"T"},"thread-id":"T","session_id":"P"}`,
						`{"client_metadata":{"session_id":` + s + `,"session_\u0069d":` + u + `}}`,
						`{"client_metadata":{"x-codex-turn-metadata":` + s + `,"turn_id":` + u + `},"prompt_cache_key":null}`,
						`{"session-id":` + s + `,"thread_id":` + u + `,"client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"T\",\"session_id\":\"P\"}"}}`,
					} {
						in, err := CaptureCodexFingerprintInput(headers, []byte(body), "logical", isolated)
						rows++
						if err != nil {
							fmt.Fprintln(hash, rows, err)
							fmt.Fprintln(before, rows, err)
							continue
						}
						old := in
						if old.ChildThread != "" {
							paired++
							if !isolated || old.ChildSession == "" || old.Thread == "" || old.ChildThread == old.Thread {
								t.Fatalf("case %d: unexpected task thread", rows)
							}
							// Replay only the previously collapsed relationship for the pre-change digest.
							old.ChildThread, old.ThreadConflict = "", true
						}
						for version, in := range []CodexFingerprintInput{in, old} {
							target := hash
							if version == 1 {
								target = before
							}
							fmt.Fprintln(target, rows, in.Session, in.Thread, in.ChildSession, in.SessionSource, in.ThreadSource, in.WindowHeader, in.RequestHeader, in.SessionConflict, in.ThreadConflict, in.MetadataState, in.HeaderEmbeddedState, in.BodyEmbeddedState, in.CacheSource, in.Window, in.Request, in.Turn)
							for _, mode := range []config.CodexFingerprintMode{"device", "session", "full"} {
								snap := namespaceFixture(t, mode, "a", "b", "c", namespaceFixtureSeed, in)
								doc := ojson.NewDocString(body)
								err = ApplyCodexFingerprintBody(WithCodexFingerprintSnapshot(t.Context(), snap), doc, true, false)
								fmt.Fprintln(target, mode, doc.String(), err)
							}
						}
					}
				}
			}
		}
	}
	const original = "2fa33a4e37e9032e5049824cdbdaf8196043cb704b9b87e181a901bdfd36e0bf"
	const corrected = "e88ad2a02e9a834098a5b4c5c2376ac3c1d106c0f437dc537a218330b3471b53"
	t.Logf("carrier corpus %d cases %d paired before=%x after=%x", rows, paired, before.Sum(nil), hash.Sum(nil))
	if rows != 13520 || paired == 0 || fmt.Sprintf("%x", before.Sum(nil)) != original || fmt.Sprintf("%x", hash.Sum(nil)) != corrected {
		t.Fatal("unexpected source or projection change")
	}
}

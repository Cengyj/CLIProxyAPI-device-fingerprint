package helps

import (
	"fmt"
	"math/rand"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

var codex070Modes = []config.CodexConvergenceMode{config.CodexConvergenceDevice}

func codex070Prepare(t *testing.T, mode config.CodexConvergenceMode, raw string, headers http.Header, websocket bool, auth *coreauth.Auth) (*CodexIdentitySnapshot, *ojson.Doc) {
	t.Helper()
	cfg := identityTestConfig()
	cfg.Codex.IdentityConvergence.Mode = mode
	if auth == nil {
		auth = identityTestAuth()
	}
	doc := ojson.NewDocString(raw)
	snapshot, err := prepareCodexIdentitySnapshot(t.Context(), cfg, auth, false, headers, []byte(raw), doc, websocket)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, doc
}

func TestCodexIdentity070IndependentVectors(t *testing.T) {
	// Constants are independently computed by Python hashlib/uuid from the
	// reviewed 0.7.0 source, retained in reference/identity-vectors.json.
	vectors := map[string]string{
		"client-session":                           "client-session-74ed1d76e301f75d",
		"019b2000-1234-7abc-8def-0123456789ab":     "019b2000-1234-71b7-9728-916009143667",
		"019B2000-1234-7ABC-8DEF-0123456789AB":     "019b2000-1234-7b7c-91a2-7b75f1c3e376",
		"{019b2000-1234-7abc-8def-0123456789ab}":   "019b2000-1234-743f-aa94-0d88de26a5bb",
		"019b2000-1234-7abc-8def-0123456789ab:003": "019b2000-1234-71b7-9728-916009143667:003",
	}
	for _, mode := range codex070Modes {
		for raw, expected := range vectors {
			t.Run(string(mode)+"/"+raw, func(t *testing.T) {
				headers := http.Header{"Session-Id": {" " + raw + " "}, "Thread-Id": {raw}, "X-Codex-Window-Id": {raw}, "X-Client-Request-Id": {raw}}
				s, doc := codex070Prepare(t, mode, `{}`, headers, false, nil)
				if s.Mode() != mode || s.values["installation"] != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" || doc.String() != `{}` {
					t.Fatal("configured mode, installation or presence changed")
				}
				for _, field := range []string{"session", "thread", "window", "request", "conversation"} {
					if s.values[field] != expected {
						t.Errorf("%s=%q want independent vector %q", field, s.values[field], expected)
					}
				}
			})
		}
	}
}

func TestCodexIdentity070CarrierSourcesAndTurnPreservation(t *testing.T) {
	for _, mode := range codex070Modes {
		for _, header := range []string{"", "header-session"} {
			t.Run(string(mode)+"/"+header, func(t *testing.T) {
				raw := `{"client_metadata":{"session_id":"body-session","thread_id":"body-thread","turn_id":9007199254740993,"turn_started_at_unix_ms":false,"x-codex-turn-metadata":"{\"session_id\":\"inner-session\",\"thread_id\":\"inner-thread\",\"turn_id\":{\"a\":1},\"turn_started_at_unix_ms\":9007199254740993,\"sandbox\":\"read-only\"}"}}`
				headers := make(http.Header)
				if header != "" {
					headers.Set("Session-Id", header)
					headers.Set("Session_id", "lower-priority")
				}
				s, doc := codex070Prepare(t, mode, raw, headers, false, nil)
				wantOuter, wantInner := "body-session-23e74f312361f7f0", "inner-session-c0ad0b916b8f4aa5"
				if header != "" {
					wantOuter, wantInner = "header-session-43e00bb0529d31dd", "header-session-43e00bb0529d31dd"
				}
				inner := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").String())
				if doc.Get("client_metadata.session_id").String() != wantOuter || inner.Get("session_id").String() != wantInner || doc.Get("client_metadata.thread_id").String() != "body-thread-d8a40af205eda953" || inner.Get("thread_id").String() != "inner-thread-f96e7f86fa9fc600" {
					t.Fatal("body-only carriers were skipped, merged or promoted into the header snapshot")
				}
				if header == "" && s.values["session"] != "" || s.values["thread"] != "" {
					t.Fatal("body input changed the immutable header snapshot")
				}
				if doc.Get("client_metadata.turn_id").Raw != "9007199254740993" || doc.Get("client_metadata.turn_started_at_unix_ms").Raw != "false" || inner.Get("turn_id").Raw != `{"a":1}` || inner.Get("turn_started_at_unix_ms").Raw != "9007199254740993" || inner.Get("sandbox").String() != "read-only" {
					t.Fatal("legacy strong turn generation or non-target modification remains")
				}
				if doc.Get("client_metadata.x-codex-installation-id").Exists() || inner.Get("installation_id").Exists() {
					t.Fatal("created an absent field")
				}
			})
		}
	}
}

func TestCodexIdentity070ExistingTypesAndMissingFields(t *testing.T) {
	for _, mode := range codex070Modes {
		for _, tc := range []struct{ raw, expected string }{
			{`null`, `null`}, {`""`, `""`}, {`" "`, `" "`},
			{`9007199254740993`, `"9007199254740993-56e7addadbf169f8"`},
			{`false`, `"false-a2a03137ba12ea71"`},
			{`{"a":1}`, `"{\"a\":1}-d787c4a221f5c12a"`},
			{`[1,2]`, `"[1,2]-ba96a9795090f900"`},
		} {
			t.Run(string(mode)+"/"+tc.raw, func(t *testing.T) {
				_, doc := codex070Prepare(t, mode, `{"client_metadata":{"session_id":`+tc.raw+`}}`, nil, false, nil)
				if doc.Get("client_metadata.session_id").Raw != tc.expected {
					t.Fatalf("got %s want %s", doc.String(), tc.expected)
				}
			})
		}
		for _, raw := range []string{`{}`, `{"client_metadata":null}`, `{"client_metadata":[]}`, `{"client_metadata":{}}`, `{"client_metadata":{"x-codex-turn-metadata":"not JSON"}}`} {
			s, doc := codex070Prepare(t, mode, raw, nil, false, nil)
			if doc.String() != raw {
				t.Fatalf("absent or non-target metadata changed: %s", doc.String())
			}
			req, _ := http.NewRequestWithContext(WithCodexIdentity(t.Context(), s), http.MethodPost, "http://localhost", nil)
			ApplyCodexIdentityHeaders(req, identityTestAuth(), nil, "", doc.Bytes())
			if len(req.Header) != 0 {
				t.Fatalf("legacy strong header supplementation remains: %v", req.Header)
			}
		}
	}
}

func TestCodexIdentity070WebsocketHandshakeAndFrameBoundary(t *testing.T) {
	for _, mode := range codex070Modes {
		t.Run(string(mode), func(t *testing.T) {
			raw := `{"client_metadata":{"session_id":"frame-session","turn_id":"client-turn"}}`
			headers := http.Header{"Session-Id": {"client-session"}, "Thread-Id": {"client-thread"}, "X-Client-Request-Id": {"client-request"}, "X-Codex-Installation-Id": {"client"}}
			s, doc := codex070Prepare(t, mode, raw, headers, true, nil)
			req, _ := http.NewRequestWithContext(WithCodexIdentity(t.Context(), s), http.MethodGet, "http://localhost", nil)
			req.Header.Set("Session_id", "cache-value")
			req.Header.Set("Conversation_id", "cache-value")
			ApplyCodexIdentityHeaders(req, identityTestAuth(), headers, "", doc.Bytes())
			for name, want := range map[string]string{"Session-Id": "client-session-74ed1d76e301f75d", "Session_id": "client-session-74ed1d76e301f75d", "Conversation_id": "client-session-74ed1d76e301f75d", "Thread-Id": "client-thread-e68240dde7422351", "X-Client-Request-Id": "client-request-4a4a4d6785f3ce9b"} {
				if req.Header.Get(name) != want {
					t.Errorf("handshake %s=%q want %q", name, req.Header.Get(name), want)
				}
			}
			if doc.Get("client_metadata.session_id").String() != "frame-session-7761945389786ab8" || doc.Get("client_metadata.turn_id").String() != "client-turn" {
				t.Fatal("frame identity must map its own source and preserve the client's turn")
			}
			other, _ := codex070Prepare(t, mode, raw, http.Header{"Session-Id": {"different-session"}}, true, nil)
			if s.MatchesConversation(other) || s.ConnectionBinding(nil) == other.ConnectionBinding(nil) || s.WebsocketSourceBinding("caller") == other.WebsocketSourceBinding("caller") || s.WebsocketSourceBinding("caller") == s.WebsocketSourceBinding("other") {
				t.Fatal("outbound mapping weakened internal continuity")
			}
		})
	}
}

func TestCodexIdentity070FinalRulesAndValidation(t *testing.T) {
	for _, mode := range codex070Modes {
		t.Run(string(mode), func(t *testing.T) {
			s, doc := codex070Prepare(t, mode, `{"client_metadata":{"session_id":"body-session","x-codex-turn-metadata":"{\"session_id\":\"inner-session\"}"}}`, nil, false, nil)
			_ = doc.Delete("client_metadata.session_id")
			_ = doc.Set("client_metadata.x-codex-turn-metadata", "{}")
			before := doc.String()
			partial := map[string]bool{}
			codexIdentityBodyPartialFields(s, doc.Bytes(), partial)
			if !partial["session_id"] || !partial["session"] || doc.String() != before || CheckCodexIdentityFinal(s, doc.Bytes()) != nil {
				t.Fatal("body-only final deletion was restored or omitted from diagnostics")
			}
			for _, raw := range []string{`{"unknown":1,"unknown":2}`, `{"client_metadata":{"turn_id":1,"turn_id":2}}`} {
				cfg := identityTestConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				invalid := ojson.NewDocString(raw)
				_, err := PrepareCodexIdentity(t.Context(), cfg, identityTestAuth(), false, nil, []byte(raw), invalid)
				if CodexIdentityErrorStatus(err) != 400 || invalid.String() != raw || CheckCodexIdentityFinal(s, []byte(raw)) == nil {
					t.Fatal("duplicate accepted or mutated before rejection")
				}
			}
		})
	}
}

func TestCodexIdentity070FixedSeedRelationships(t *testing.T) {
	const seed = 20261204
	rng := rand.New(rand.NewSource(seed))
	seen := make(map[string]string)
	for i := 0; i < 2000; i++ {
		raw := fmt.Sprintf("client-%d-%016x", i, rng.Uint64())
		if i%3 == 0 {
			var data [16]byte
			_, _ = rng.Read(data[:])
			raw = uuid.UUID(data).String()
		}
		headers := http.Header{"Session-Id": {raw}, "Thread-Id": {raw}, "X-Codex-Window-Id": {raw + ":7"}}
		for _, mode := range codex070Modes {
			s, _ := codex070Prepare(t, mode, `{}`, headers, false, nil)
			repeated, _ := codex070Prepare(t, mode, `{}`, headers, false, nil)
			if !reflect.DeepEqual(repeated.values, s.values) || s.values["session"] != s.values["thread"] {
				t.Fatalf("seed=%d index=%d repeated identity diverged or root relation changed", seed, i)
			}
			if previous, exists := seen[s.values["session"]]; exists && previous != raw {
				t.Fatalf("observed collision seed=%d index=%d", seed, i)
			}
			seen[s.values["session"]] = raw
			auth := identityTestAuth()
			auth.Metadata["access_token"], auth.Metadata["client_id"] = "rotated", "new-client"
			stable, _ := codex070Prepare(t, mode, `{}`, headers, false, auth)
			if !reflect.DeepEqual(s.values, stable.values) {
				t.Fatal("token or client_id changed wire identity")
			}
			auth.Metadata["chatgpt_user_id"] = "other-user"
			other, _ := codex070Prepare(t, mode, `{}`, headers, false, auth)
			if s.values["session"] == other.values["session"] || s.values["installation"] == other.values["installation"] {
				t.Fatal("different subjects merged")
			}
			childHeaders := headers.Clone()
			childHeaders.Set("Thread-Id", raw+"-child")
			child, _ := codex070Prepare(t, mode, `{}`, childHeaders, false, nil)
			if child.values["session"] != s.values["session"] || child.values["thread"] == s.values["thread"] || !strings.HasPrefix(child.values["thread"], raw+"-child-") {
				t.Fatal("root/child thread distinction collapsed")
			}
		}
	}
}

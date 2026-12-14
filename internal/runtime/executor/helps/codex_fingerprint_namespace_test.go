package helps

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

const namespaceFixtureSeed = "00112233-4455-6677-8899-aabbccddeeff"

func TestCodexFingerprintScopedCarriers(t *testing.T) {
	parent := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}
	for _, tc := range []struct {
		name        string
		headers     http.Header
		body, child string
		conflict    bool
	}{
		{"root", nil, `{"session_id":"P","thread_id":"T"}`, "", false},
		{"root-alias", nil, `{"session-id":"P","thread-id":"T"}`, "", false},
		{"body", parent, `{"client_metadata":{"session_id":"C1"}}`, "C1", false},
		{"nested-body", parent, `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"C1\"}"}}`, "C1", false},
		{"nested-body-alias", parent, `{"client_metadata":{"x-codex-turn-metadata":"{\"session-id\":\"C1\"}"}}`, "C1", false},
		{"third", parent, `{"session_id":"other","client_metadata":{"session_id":"C1"}}`, "", true},
		{"conflicting-body", parent, `{"client_metadata":{"session_id":"C1","session-id":"C2"}}`, "", true},
		{"conflicting-nested", parent, `{"client_metadata":{"session_id":"C1","x-codex-turn-metadata":"{\"session-id\":\"C2\"}"}}`, "", true},
		{"conflicting-headers", http.Header{"Session-Id": {"P", "other"}, "Thread-Id": {"T"}}, `{"client_metadata":{"session_id":"C1"}}`, "", true},
		{"header-alias-is-not-a-child", http.Header{"Session-Id": {"P"}, "Session_id": {"C1"}, "Thread-Id": {"T"}}, `{}`, "", true},
		{"root-is-not-a-child", parent, `{"session_id":"C1"}`, "", true},
		{"nested-header-is-not-a-child", http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}, "X-Codex-Turn-Metadata": {`{"session_id":"C1"}`}}, `{}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, err := CaptureCodexFingerprintInput(tc.headers, []byte(tc.body), "", true)
			if err != nil {
				t.Fatal(err)
			}
			if in.Session != "P" || in.Thread != "T" || in.ChildSession != tc.child || in.SessionConflict != tc.conflict {
				t.Errorf("selected session=%q thread=%q child=%q conflict=%t", in.Session, in.Thread, in.ChildSession, in.SessionConflict)
			}
			for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
				snap := namespaceFixture(t, mode, "account", "", "caller", namespaceFixtureSeed, in)
				doc := ojson.NewDocString(tc.body)
				if errSet := doc.SetRaw("input", `[{"arguments":{"thread_id":"business"}}]`); errSet != nil {
					t.Fatal(errSet)
				}
				if errBody := ApplyCodexFingerprintBody(WithCodexFingerprintSnapshot(t.Context(), snap), doc, true, false); errBody != nil {
					t.Fatal(errBody)
				}
				if doc.Get("thread_id").Exists() || doc.Get("thread-id").Exists() || doc.Get("input.0.arguments.thread_id").Str != "business" {
					t.Error("incorrect root or business carrier")
				}
				if mode == config.CodexFingerprintDevice && doc.Get("client_metadata.thread_id").Str == "" {
					t.Error("device lost thread source")
				}
			}
		})
	}
}

func TestCodexFingerprintRootThreadValidationAndLegacy(t *testing.T) {
	raw := []byte(`{"thread_id":"T","thread_\u0069d":"ambiguous"}`)
	if _, err := CaptureCodexFingerprintInput(nil, raw, "", true); err == nil {
		t.Error("duplicate root identity accepted")
	}
	if in, err := CaptureCodexFingerprintInput(nil, raw, "", false); err != nil || in.Thread != "" {
		t.Error("legacy-v1 input rules changed")
	}
}

func namespaceFixture(t *testing.T, mode config.CodexFingerprintMode, account, user, caller, seed string, source CodexFingerprintInput) *CodexFingerprintSnapshot {
	t.Helper()
	settings := cliproxyauth.CodexFingerprintSettings{Mode: mode, Seed: uuid.MustParse(seed), AlgorithmVersion: 1, IdentityProfile: CodexFingerprintIdentityProfile}
	auth := &cliproxyauth.Auth{Metadata: map[string]any{"account_id": account, "chatgpt_user_id": user}}
	owner := newFingerprintOwner(auth, caller)
	snapshot, err := newCodexFingerprintSnapshot(settings, "selected-credential", source, &owner,
		func() time.Time { return time.UnixMilli(1700000000123) }, bytes.NewReader(make([]byte, 10)))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// Expected values come from the independent Python LP/HMAC implementation in
// reports/round6/reference/v2_oracle.py, without invoking a production helper.
func TestCodexFingerprintNamespaceIndependentVectors(t *testing.T) {
	source := CodexFingerprintInput{Session: "source-s", Thread: "source-t", Window: "source-t:0", Request: "source-request", Turn: "source-u"}
	s := namespaceFixture(t, config.CodexFingerprintSession, "synthetic-account", "", "caller-a", namespaceFixtureSeed, source)
	if s.Namespace != "dbaefae01700b3b7e693d88ebcbc48a8fc058e4435f857edad3d28af125676a4" || s.Caller != "b151c2b18bf07d64dc49a9b877342c7605caaa20f524715b10fcb589d08f4ca3" {
		t.Fatalf("namespace/caller vector differs: %+v", s)
	}
	if s.Installation != "3af1c24f-136d-4612-876a-bf12a2a5a6cd" || s.Session != "b383fc91-7289-4598-adcb-59d7f7554635" || s.Thread != "7159c074-be05-41d3-8ac9-ec09e27bcf34" || s.Window != s.Thread+":0" {
		t.Fatalf("stable identity vector differs: %+v", s)
	}
	ids := namespaceIDs{snapshot: s}
	for _, row := range []struct{ kind, raw, want string }{
		{"session", "source-s", "567aa381-2fc1-4691-bdfe-be2f44ca2446"},
		{"thread", "source-t", "84f33f76-cddc-4d2b-9ae6-617690679841"},
		{"window", "source-t:0", "2b2d7c85-2149-4d63-bbf7-26d6f875903e"},
		{"turn", "source-u", "f2595b5a-5c6f-4713-99d1-5c97d3ca2462"},
		{"request", "source-request", "d888d980-5625-4c0f-8ed9-7d1935da7171"},
		{"prompt-cache", "shared-cache", "9bc3cd56-b8e7-4d43-8f7b-e1f16b35abbb"},
	} {
		got := s.namespaceValue(row.kind, row.raw)
		if projected := ids.value(row.kind, row.raw); projected != row.want {
			t.Errorf("%s reused workspace=%q want=%q", row.kind, projected, row.want)
		}
		if got != row.want {
			t.Errorf("%s vector=%q want=%q", row.kind, got, row.want)
		}
		parsed, err := uuid.Parse(got)
		if err != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 {
			t.Errorf("%s compatibility shape=%q err=%v", row.kind, got, err)
		}
	}
	if got := s.association("shared-cache"); got != "ed992abc4d95b7b9" {
		t.Fatalf("upstream association=%q", got)
	}
	if ids.deviceValue("window", "ignored-alias") != "84f33f76-cddc-4d2b-9ae6-617690679841:0" {
		t.Fatal("a source window tied to T lost its declared relation")
	}
}

func TestCodexFingerprintNamespaceByteDomains(t *testing.T) {
	s := namespaceFixture(t, config.CodexFingerprintDevice, "synthetic-account", "", "caller-a", namespaceFixtureSeed, CodexFingerprintInput{})
	for _, row := range []struct{ kind, raw, want string }{
		{"session", "猫\x00s", "71a13b98-68ac-467b-bacc-f63878df3d48"},
		{"thread", "é\x00t", "d4ef7f36-edb4-46e6-a928-be45a2e0b962"},
		{"ab", "c", "16a991ec-9f5b-498e-89c5-22e4f951b5ea"},
		{"a", "bc", "bd881395-8734-4590-9882-237485b439b5"},
		{"thread", "é", "69ca0c78-1caa-4907-b47b-06016760db4a"},
		{"thread", "e\u0301", "b12ecc3d-97e4-4820-9fd4-69093b333890"},
		{"thread", "x\x00y", "548ff6e9-0417-4a95-88d5-e945a1e90df0"},
		{"request", "x\x00y", "547d2052-675a-4f81-86d7-c2c2c9b2ec5b"},
	} {
		if got := s.namespaceValue(row.kind, row.raw); got != row.want {
			t.Errorf("kind=%q raw=%q got=%q want=%q", row.kind, row.raw, got, row.want)
		}
	}
	if s.namespaceValue("thread", " source-t\u3000") != "84f33f76-cddc-4d2b-9ae6-617690679841" || s.namespaceValue("thread", "\u3000") != "" || s.association("\u3000") != "" {
		t.Fatal("documented Go whitespace normalization differs")
	}
}

func TestCodexFingerprintNamespaceAccountAndCopySemantics(t *testing.T) {
	source := CodexFingerprintInput{Session: "source-s", Thread: "source-t"}
	base := namespaceFixture(t, config.CodexFingerprintSession, "synthetic-account", "", "caller-a", namespaceFixtureSeed, source)
	copy := namespaceFixture(t, config.CodexFingerprintSession, " synthetic-account ", "", "caller-a", namespaceFixtureSeed, source)
	otherSeed := namespaceFixture(t, config.CodexFingerprintSession, "synthetic-account", "", "caller-a", "11223344-5566-7788-99aa-bbccddeeff00", source)
	if copy.Namespace != base.Namespace || copy.Installation != base.Installation || copy.Thread != base.Thread || copy.association("cache") != base.association("cache") {
		t.Fatal("full identity copy failed to retain the declared scope")
	}
	if otherSeed.Namespace != base.Namespace || otherSeed.Installation == base.Installation || otherSeed.Session == base.Session || otherSeed.Thread == base.Thread {
		t.Fatal("account scope and per-seed convergence were conflated")
	}
	user := namespaceFixture(t, config.CodexFingerprintDevice, "", "user-only", "caller-a", namespaceFixtureSeed, source)
	userOtherSeed := namespaceFixture(t, config.CodexFingerprintDevice, "", "user-only", "caller-a", "11223344-5566-7788-99aa-bbccddeeff00", source)
	if user.Namespace != "85e2537b3fd892ad98616c7e30f986e4a9eeb39ac8a47920f10dbd4029b2cdc5" || user.Namespace != userOtherSeed.Namespace {
		t.Fatal("user-only account identity silently fell back to the seed")
	}
	seedOnly := namespaceFixture(t, config.CodexFingerprintDevice, "", "", "caller-a", namespaceFixtureSeed, source)
	if seedOnly.Namespace != "1ec4d7105d8c677990042af73d4a247b4d6402ac3c459b465e736811df33f723" || seedOnly.Namespace == user.Namespace {
		t.Fatal("unidentified credential did not use its distinct persisted seed domain")
	}
	for _, row := range []struct{ account, caller, wantThread string }{
		{"synthetic-account", "caller-b", "ef820ca5-be87-44cd-8bd8-fcc9a162fc30"},
		{"other-account", "caller-a", ""},
	} {
		s := namespaceFixture(t, config.CodexFingerprintSession, row.account, "", row.caller, namespaceFixtureSeed, source)
		if s.Thread == base.Thread || s.association("cache") == base.association("cache") {
			t.Fatal("a distinct account or caller merged the original thread/cache scope")
		}
		if row.wantThread != "" && s.Thread != row.wantThread {
			t.Fatalf("caller thread=%q want=%q", s.Thread, row.wantThread)
		}
		full := namespaceFixture(t, config.CodexFingerprintFull, row.account, "", row.caller, namespaceFixtureSeed, source)
		if full.Thread != full.Session || full.Session != base.Session || full.association("cache") == base.association("cache") {
			t.Fatal("full convergence erased cache isolation or failed to converge its declared seed domain")
		}
	}
}

func TestCodexFingerprintNamespaceDeviceAliasesAndTypes(t *testing.T) {
	const body = `{"input":[{"session_id":"business","thread_id":9007199254740993}],"prompt_cache_key":null,"client_metadata":{"session_id":"body-s","session-id":"alias-s","thread_id":"body-t","thread-id":"alias-t","window_id":"alias-w","client_request_id":"alias-r","turn_id":"source-u","turn-id":"alias-u","turn_started_at_unix_ms":9007199254740993,"opaque":0.123456789012345678902,"x-codex-turn-metadata":"{\"session_id\":\"embedded-s\",\"thread_id\":\"embedded-t\",\"window_id\":\"embedded-w\",\"opaque\":9007199254740993}"}}`
	headers := http.Header{"Session-Id": {"source-s"}, "Thread-Id": {"source-t"}, "X-Codex-Window-Id": {"source-t:0"}, "X-Client-Request-Id": {"source-request"}}
	source, err := CaptureCodexFingerprintInput(headers, []byte(body), "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !source.SessionConflict || !source.ThreadConflict {
		t.Fatal("conflicting original carriers were not recorded")
	}
	s := namespaceFixture(t, config.CodexFingerprintDevice, "synthetic-account", "", "caller-a", namespaceFixtureSeed, source)
	doc := ojson.NewDocString(body)
	if err = ApplyCodexFingerprintBody(WithCodexFingerprintSnapshot(t.Context(), s), doc, true, false); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"session_id": "567aa381-2fc1-4691-bdfe-be2f44ca2446", "session-id": "567aa381-2fc1-4691-bdfe-be2f44ca2446", "thread_id": "84f33f76-cddc-4d2b-9ae6-617690679841", "thread-id": "84f33f76-cddc-4d2b-9ae6-617690679841", "window_id": "84f33f76-cddc-4d2b-9ae6-617690679841:0", "client_request_id": "d888d980-5625-4c0f-8ed9-7d1935da7171", "turn_id": "f2595b5a-5c6f-4713-99d1-5c97d3ca2462", "turn-id": "f2595b5a-5c6f-4713-99d1-5c97d3ca2462"} {
		if got := doc.Get("client_metadata." + name).String(); got != want {
			t.Errorf("field %s=%q want=%q", name, got, want)
		}
	}
	embedded := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").Str)
	if embedded.Get("thread_id").Str != "84f33f76-cddc-4d2b-9ae6-617690679841" || embedded.Get("window_id").Str != "84f33f76-cddc-4d2b-9ae6-617690679841:0" || embedded.Get("opaque").Raw != "9007199254740993" {
		t.Fatal("embedded aliases or original precision differ")
	}
	if doc.Get("client_metadata.opaque").Raw != "0.123456789012345678902" || doc.Get("client_metadata.turn_started_at_unix_ms").Raw != "9007199254740993" || doc.Get("input").Raw != ojson.Get(body, "input").Raw || doc.Get("prompt_cache_key").Raw != "null" {
		t.Fatal("device projection changed non-identity values or null cache")
	}
	for _, value := range []string{"null", "17", "0.123456789012345678902", "false", `[]`, `""`} {
		typed := ojson.NewDocString(`{"client_metadata":{"session_id":` + value + `},"prompt_cache_key":` + value + `}`)
		if err = ApplyCodexFingerprintBody(WithCodexFingerprintSnapshot(t.Context(), s), typed, true, false); err != nil {
			t.Fatal(err)
		}
		if typed.Get("client_metadata.session_id").Raw != value || typed.Get("prompt_cache_key").Raw != value {
			t.Fatalf("non-ID token changed: %s -> %s", value, typed.String())
		}
	}
}

func TestCodexFingerprintDeviceInvalidTargetWithSource(t *testing.T) {
	const session = "567aa381-2fc1-4691-bdfe-be2f44ca2446"
	const thread = "84f33f76-cddc-4d2b-9ae6-617690679841"
	for _, token := range []string{"null", "45", `"  "`, `""`, "false", `[]`, `{"opaque":42}`} {
		for _, test := range []struct {
			name    string
			headers http.Header
			create  bool
			recover bool
		}{
			{"ordinary", http.Header{"Session-Id": {"", "source-s"}, "Thread-Id": {"source-t"}}, true, true},
			{"absent", nil, true, false},
			{"ambiguous", http.Header{"Session-Id": {"source-s", "Q"}, "Thread-Id": {"source-t", "Z"}}, true, false},
			{"restricted", http.Header{"Session-Id": {"source-s"}, "Thread-Id": {"source-t"}}, false, false},
		} {
			t.Run(test.name+"/"+token, func(t *testing.T) {
				const business = `[{"session_id":null,"thread_id":9007199254740993}]`
				body := `{"input":` + business + `,"prompt_cache_key":null,"client_metadata":{"session_id":` + token + `,"thread-id":` + token + `,"opaque":9007199254740993}}`
				source, err := CaptureCodexFingerprintInput(test.headers, []byte(body), "", true)
				if err != nil {
					t.Fatal(err)
				}
				s := namespaceFixture(t, config.CodexFingerprintDevice, "synthetic-account", "", "caller-a", namespaceFixtureSeed, source)
				doc := ojson.NewDocString(body)
				if err = ApplyCodexFingerprintBody(WithCodexFingerprintSnapshot(t.Context(), s), doc, test.create, false); err != nil {
					t.Fatal(err)
				}
				for k, want := range map[string]string{"session_id": session, "thread-id": thread} {
					raw := token
					if test.recover {
						raw = `"` + want + `"`
					}
					if got := doc.Get("client_metadata." + k).Raw; got != raw {
						t.Errorf("projected %s=%s, want %s", k, got, raw)
					}
				}
				if doc.Get("input").Raw != business || doc.Get("client_metadata.opaque").Raw != "9007199254740993" || doc.Get("prompt_cache_key").Raw != "null" || doc.Get("client_metadata.turn_id").Exists() || doc.Get("client_metadata.thread_id").Exists() {
					t.Fatal("non-identity data changed or an extra identity carrier was introduced")
				}
			})
		}
	}
}

func TestCodexFingerprintDeviceRecoveryBoundaries(t *testing.T) {
	const session = `"567aa381-2fc1-4691-bdfe-be2f44ca2446"`
	const thread = `"84f33f76-cddc-4d2b-9ae6-617690679841"`
	const raw = `{"prompt_cache_key":"source-s","client_metadata":{"session_id":null,"thread_id":false,"extra":{"session_id":null,"thread_id":false}}}`
	for _, test := range []struct {
		name                  string
		headers               http.Header
		logical, wantS, wantT string
	}{
		{"cache-only", nil, "", "null", "false"},
		{"logical-only", nil, "source-s", "null", "false"},
		{"session-only", http.Header{"Session-Id": {"source-s"}}, "", session, "false"},
		{"thread-only", http.Header{"Thread-Id": {"source-t"}}, "", "null", thread},
		{"session-conflict", http.Header{"Session-Id": {"source-s", "Q"}, "Thread-Id": {"source-t"}}, "", "null", thread},
		{"thread-conflict", http.Header{"Thread-Id": {"source-t", "Z"}, "Session-Id": {"source-s"}}, "", session, "false"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, err := CaptureCodexFingerprintInput(test.headers, []byte(raw), test.logical, true)
			if err != nil {
				t.Fatal(err)
			}
			s := namespaceFixture(t, config.CodexFingerprintDevice, "synthetic-account", "", "caller-a", namespaceFixtureSeed, input)
			doc := ojson.NewDocString(raw)
			if errBody := ApplyCodexFingerprintBody(WithCodexFingerprintSnapshot(t.Context(), s), doc, true, false); errBody != nil {
				t.Fatal(errBody)
			}
			if doc.Get("client_metadata.session_id").Raw != test.wantS || doc.Get("client_metadata.thread_id").Raw != test.wantT {
				t.Error("recovery crossed independent source boundaries")
			}
			if doc.Get("client_metadata.extra").Raw != `{"session_id":null,"thread_id":false}` {
				t.Error("unmanaged nested fields were rewritten")
			}
		})
	}
}

func TestCodexFingerprintNamespaceEmbeddedSessionSource(t *testing.T) {
	for _, row := range []struct {
		name, body, wantSession, wantSource string
		headers                             http.Header
	}{
		{"header", `{}`, "embedded-s", "header:embedded.session_id", http.Header{"X-Codex-Turn-Metadata": {`{"session_id":"embedded-s","thread_id":"source-t"}`}}},
		{"body", `{"client_metadata":{"x-codex-turn-metadata":"{\"session-id\":\"embedded-s\",\"thread_id\":\"source-t\"}"}}`, "embedded-s", "body:embedded.session-id", nil},
		{"flat-before-embedded", `{"client_metadata":{"session_id":"flat-s","x-codex-turn-metadata":"{\"session_id\":\"embedded-s\"}"}}`, "flat-s", "body:client_metadata.session_id", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			input, err := CaptureCodexFingerprintInput(row.headers, []byte(row.body), "logical-fallback", true)
			if err != nil || input.Session != row.wantSession || input.SessionSource != row.wantSource {
				t.Fatalf("source=%+v err=%v", input, err)
			}
			legacy, err := CaptureCodexFingerprintInput(row.headers, []byte(row.body), "logical-fallback")
			if err != nil {
				t.Fatal(err)
			}
			if row.name != "flat-before-embedded" && legacy.Session != "logical-fallback" {
				t.Fatal("legacy source priority changed")
			}
		})
	}
}

func TestCodexFingerprintNamespaceOperationCallerScope(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}}
	auth := &cliproxyauth.Auth{ID: "selected", Provider: "codex", Metadata: map[string]any{"account_id": "synthetic-account", "access_token": "synthetic", "codex_fingerprint": map[string]any{"seed": namespaceFixtureSeed, "algorithm_version": 1}}}
	operation := &core.CodexFingerprintOperation{}
	ctx := core.WithCodexFingerprintOperation(t.Context(), operation)
	opts := core.Options{Headers: http.Header{"Session-Id": {"source-s"}, "Thread-Id": {"source-t"}}}
	prepare := func(base context.Context, caller string, selected *cliproxyauth.Auth) *CodexFingerprintSnapshot {
		t.Helper()
		prepared, err := PrepareCodexFingerprint(usage.WithAPIKey(base, caller), cfg, selected, core.Request{Payload: []byte(`{"input":[]}`)}, opts)
		if err != nil {
			t.Fatal(err)
		}
		return CodexFingerprintFromContext(prepared)
	}
	first, retry := prepare(ctx, "caller-a", auth), prepare(ctx, "caller-a", auth)
	other, again := prepare(ctx, "caller-b", auth), prepare(ctx, "caller-a", auth)
	if first.Turn == "" || first.Turn != retry.Turn || first.Turn != again.Turn || first.Turn == other.Turn || first.Thread == other.Thread || first.Caller == other.Caller {
		t.Fatal("request-owned operation snapshots did not distinguish authenticated callers")
	}
	newTurn := prepare(core.WithCodexFingerprintOperation(ctx, &core.CodexFingerprintOperation{}), "caller-a", auth)
	if newTurn.Turn == first.Turn || newTurn.Thread != first.Thread {
		t.Fatal("new operation reused the prior U or changed stable source scope")
	}
	selected := auth.Clone()
	selected.Metadata["account_id"] = "other-account"
	next := prepare(ctx, "caller-a", selected)
	if next.Namespace == first.Namespace || next.Turn == first.Turn || next.Thread == first.Thread {
		t.Fatal("same credential row with a changed account retained the prior account snapshot")
	}
}

func TestCodexFingerprintNamespaceFirstHeaderValueAndHTTPFallback(t *testing.T) {
	s := namespaceFixture(t, config.CodexFingerprintDevice, "synthetic-account", "", "caller-a", namespaceFixtureSeed, CodexFingerprintInput{})
	headers := http.Header{"Session-Id": {"", "leaked-second-session"}, "Session_id": {"", "leaked-second-underscore"}, "Thread-Id": {"", "leaked-second-thread"}, "X-Codex-Window-Id": {"", "leaked-second-window"}, "X-Client-Request-Id": {"", "leaked-second-request"}, "Conversation_id": {"", "leaked-second-conversation"}}
	ctx := WithCodexFingerprintSnapshot(t.Context(), s)
	if err := ApplyCodexFingerprintHeaders(ctx, headers); err != nil {
		t.Fatal(err)
	}
	// Identity headers select the first nonblank source. A short association
	// hint still requires the original cache or logical session.
	for name, want := range map[string]string{
		"Session-Id":          "19bd7cee-9268-424d-845a-69558cd3a137",
		"Thread-Id":           "f0789446-c43b-43c3-a029-c872ede74ba4",
		"X-Codex-Window-Id":   "42ecf9db-4783-4eff-996e-125e6118f69c",
		"X-Client-Request-Id": "63939277-53df-4894-bbf8-700b64be686f",
		"Session_id":          "",
		"Conversation_id":     "",
	} {
		if values := headers.Values(name); len(values) != 1 || values[0] != want {
			t.Fatalf("unexpected repeated identity projection: %s=%q, want [%q]", name, values, want)
		}
	}
	headers.Set("Session_id", "old-ephemeral-cache")
	ProjectCodexFingerprintHTTPHeaders(ctx, headers)
	if fingerprintHasHeader(headers, "Session_id") || fingerprintHasHeader(headers, "Session-Id") || fingerprintHasHeader(headers, "Thread-Id") || fingerprintHasHeader(headers, "X-Client-Request-Id") {
		t.Fatal("source-free ordinary HTTP retained legacy/generated session carriers")
	}
	s.Source.Session = "source-s"
	ctx = WithCodexFingerprintSnapshot(t.Context(), s)
	ProjectCodexFingerprintHTTPHeaders(ctx, headers)
	if headers.Get("Session_id") == "" || headers.Get("Session_id") != headers.Get("Conversation_id") {
		t.Fatal("trusted original session did not supply the missing-cache association")
	}
}

func TestCodexFingerprintNamespaceSuboperationCallerBoundary(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}}
	auth := &cliproxyauth.Auth{ID: "selected", Provider: "codex", Metadata: map[string]any{"account_id": "synthetic-account", "access_token": "synthetic", "codex_fingerprint": map[string]any{"seed": namespaceFixtureSeed, "algorithm_version": 1}}}
	ctx := core.WithCodexFingerprintOperation(usage.WithAPIKey(t.Context(), "caller-a"), &core.CodexFingerprintOperation{})
	opts := core.Options{Headers: http.Header{"Session-Id": {"source-s"}, "Thread-Id": {"source-t"}}}
	parent, err := PrepareCodexFingerprint(ctx, cfg, auth, core.Request{Payload: []byte(`{}`)}, opts)
	if err != nil {
		t.Fatal(err)
	}
	child := WithCodexFingerprintSuboperation(parent, "summary")
	if _, err = PrepareCodexFingerprint(usage.WithAPIKey(child, "caller-b"), cfg, auth, core.Request{Payload: []byte(`{}`)}, opts); err == nil {
		t.Fatal("a changed authenticated caller adopted the old parent's suboperation identity")
	}
	selected := auth.Clone()
	selected.Metadata["account_id"] = "other-account"
	if _, err = PrepareCodexFingerprint(child, cfg, selected, core.Request{Payload: []byte(`{}`)}, opts); err == nil {
		t.Fatal("a changed account adopted the old parent's suboperation identity")
	}
	legitimate, err := PrepareCodexFingerprint(child, cfg, auth, core.Request{Payload: []byte(`{}`)}, opts)
	if err != nil {
		t.Fatal(err)
	}
	first := CodexFingerprintFromContext(parent)
	second := CodexFingerprintFromContext(legitimate)
	if second.ParentTurn != first.Turn || second.Turn == first.Turn || second.Caller != first.Caller || second.Account != first.Account {
		t.Fatal("legitimate child did not retain its parent identity and independent turn")
	}
}

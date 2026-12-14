package helps

import (
	"bytes"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

const fingerprintFixtureSeed = "00112233-4455-4677-8899-aabbccddeeff"

func fingerprintFixtureSettings(t *testing.T, mode config.CodexFingerprintMode) cliproxyauth.CodexFingerprintSettings {
	t.Helper()
	seed, errSeed := uuid.Parse(fingerprintFixtureSeed)
	if errSeed != nil {
		t.Fatal(errSeed)
	}
	return cliproxyauth.CodexFingerprintSettings{Mode: mode, Seed: seed, AlgorithmVersion: 1, Generation: "fixture-generation"}
}

func fingerprintFixtureSnapshot(t *testing.T, mode config.CodexFingerprintMode) *CodexFingerprintSnapshot {
	t.Helper()
	snapshot, errSnapshot := NewCodexFingerprintSnapshot(fingerprintFixtureSettings(t, mode), "fixture-credential", CodexFingerprintInput{Session: "session-a", Thread: "thread-b"}, func() time.Time { return time.UnixMilli(1700000000123) }, bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}))
	if errSnapshot != nil {
		t.Fatal(errSnapshot)
	}
	return snapshot
}

// These outputs were independently calculated with Python hashlib/hmac,
// struct.pack('>I', len(UTF8(part))), and uuid.UUID(bytes=...). The Unicode and
// ambiguous-concatenation pairs pin byte length, byte order, and delimiters.
func TestCodexFingerprintIndependentVectors(t *testing.T) {
	t.Parallel()
	seed := fingerprintFixtureSettings(t, config.CodexFingerprintDevice).Seed
	vectors := []struct {
		parts []string
		want  string
	}{
		{[]string{"installation"}, "d9c1eacc-e00a-4821-ae5c-b78a9d507a30"},
		{[]string{"session"}, "a3b43e73-2622-46b6-8d74-90ac02051540"},
		{[]string{"thread", "session-a", "thread-b"}, "baaedf2a-42e6-4d7d-af96-7722c247820a"},
		{[]string{"thread", "session-a"}, "2cc40c3e-f19e-49b2-b0f2-701f7ec84dca"},
		{[]string{"thread", "会话\x00", "线程🙂"}, "acec8c4d-4b39-4893-85a9-96ed3baf9144"},
		{[]string{"thread", "ab", "c"}, "c2aec016-0c90-4a43-9ca9-2ac3809f1f90"},
		{[]string{"thread", "a", "bc"}, "ee86e545-ce12-4f5c-a3de-fbb317a8f7f7"},
	}
	for _, vector := range vectors {
		got := DeriveCodexFingerprintID(seed, vector.parts[0], vector.parts[1:]...)
		if got != vector.want {
			t.Fatalf("ID(%q)=%s, want %s", vector.parts, got, vector.want)
		}
		parsed, errParse := uuid.Parse(got)
		if errParse != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 {
			t.Fatalf("compatibility UUID shape=%s err=%v", got, errParse)
		}
	}
}

type fingerprintErrorReader struct{ err error }

func (r fingerprintErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestCodexFingerprintModeEntropyAndClockGate(t *testing.T) {
	t.Parallel()
	for _, mode := range []config.CodexFingerprintMode{"", config.CodexFingerprintOff, config.CodexFingerprintDevice} {
		t.Run(string(mode), func(t *testing.T) {
			clockCalls := 0
			snapshot, errSnapshot := NewCodexFingerprintSnapshot(fingerprintFixtureSettings(t, mode), "credential", CodexFingerprintInput{}, func() time.Time {
				clockCalls++
				return time.Time{}
			}, fingerprintErrorReader{err: errors.New("must not request entropy")})
			if errSnapshot != nil || clockCalls != 0 {
				t.Fatalf("mode=%s err=%v clock calls=%d", mode, errSnapshot, clockCalls)
			}
			if mode == config.CodexFingerprintDevice {
				if snapshot.Installation == "" || snapshot.Session != "" || snapshot.Thread != "" || snapshot.Turn != "" || snapshot.StartedAtUnixMS != 0 {
					t.Fatalf("device generated session/turn identity: %+v", snapshot)
				}
			} else if snapshot != nil {
				t.Fatalf("off allocated a snapshot: %+v", snapshot)
			}
		})
	}
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintSession, config.CodexFingerprintFull} {
		sentinel := errors.New("entropy unavailable")
		if _, errSnapshot := NewCodexFingerprintSnapshot(fingerprintFixtureSettings(t, mode), "credential", CodexFingerprintInput{}, nil, fingerprintErrorReader{err: sentinel}); !errors.Is(errSnapshot, sentinel) {
			t.Fatalf("random failure=%v", errSnapshot)
		}
	}
}

func TestCodexFingerprintTurnTimestampAndModeRelations(t *testing.T) {
	t.Parallel()
	session := fingerprintFixtureSnapshot(t, config.CodexFingerprintSession)
	if session.Turn != "018bcfe5-687b-7001-8203-040506070809" || session.StartedAtUnixMS != 1700000000123 {
		t.Fatalf("independent UUIDv7/time vector=%s/%d", session.Turn, session.StartedAtUnixMS)
	}
	if session.Session != "a3b43e73-2622-46b6-8d74-90ac02051540" || session.Thread != "baaedf2a-42e6-4d7d-af96-7722c247820a" || session.Window != session.Thread+":0" {
		t.Fatalf("session relations=%+v", session)
	}
	full := fingerprintFixtureSnapshot(t, config.CodexFingerprintFull)
	if full.Installation != session.Installation || full.Session != session.Session || full.Thread != full.Session || full.Window != full.Session+":0" {
		t.Fatalf("full relations=%+v", full)
	}
	settings := fingerprintFixtureSettings(t, config.CodexFingerprintSession)
	settings.InstallationID = "explicit-operator-device"
	for _, input := range []CodexFingerprintInput{{}, {Session: "session-a"}, {Thread: "thread-b"}} {
		snapshot, errSnapshot := NewCodexFingerprintSnapshot(settings, "credential", input, nil, bytes.NewReader(make([]byte, 10)))
		if errSnapshot != nil || snapshot.Installation != settings.InstallationID {
			t.Fatalf("installation override=%+v err=%v", snapshot, errSnapshot)
		}
		if input.Session == "" && input.Thread == "" && snapshot.Thread != snapshot.Session {
			t.Fatal("no trusted input did not fall back to T=S")
		}
		if input.Session == "session-a" && snapshot.Thread != "2cc40c3e-f19e-49b2-b0f2-701f7ec84dca" {
			t.Fatal("session-only thread vector changed")
		}
	}
	for _, ms := range []int64{-1, 1 << 48} {
		if _, errSnapshot := NewCodexFingerprintSnapshot(settings, "credential", CodexFingerprintInput{}, func() time.Time { return time.UnixMilli(ms) }, bytes.NewReader(make([]byte, 10))); errSnapshot == nil {
			t.Fatalf("out-of-range timestamp %d accepted", ms)
		}
	}
}

func TestCodexFingerprintSourcePriorityAndAliases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body, logical string
		headers             http.Header
		wantSession         string
		wantThread          string
		wantThreadSource    string
	}{
		{"header-priority-first-value", `{"client_metadata":{"thread_id":"body-thread","session_id":"body-session"}}`, "logical-session", http.Header{"Session-Id": {" primary-session ", "ignored-second"}, "Session_id": {"alias-session"}, "Thread-Id": {" primary-thread ", "ignored-second"}, "Thread_id": {"alias-thread"}}, "primary-session", "primary-thread", "header:thread-id"},
		{"underscore-alias", `{}`, "", http.Header{"session_id": {"session"}, "thread_id": {"thread"}}, "session", "thread", "header:thread_id"},
		{"empty-first-value", `{}`, "", http.Header{"Session-Id": {" ", "must-not-use-second"}, "Session_id": {"fallback"}, "Thread-Id": {"", "must-not-use-second"}, "Thread_id": {"fallback-thread"}}, "fallback", "fallback-thread", "header:thread_id"},
		{"metadata-before-embedded", `{"client_metadata":{"thread-id":"body-thread","x-codex-turn-metadata":"{\"thread_id\":\"embedded-body\"}","session-id":"body-session"}}`, "", http.Header{"X-Codex-Turn-Metadata": {`{"thread_id":"embedded-header"}`}}, "body-session", "body-thread", "body:client_metadata.thread-id"},
		{"embedded-header-before-body", `{"client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"embedded-body\"}"}}`, "", http.Header{"X-Codex-Turn-Metadata": {`{"thread_id":"embedded-header"}`}}, "", "embedded-header", "header:embedded.thread_id"},
		{"embedded-body", `{"client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"embedded-body\"}"}}`, "", nil, "", "embedded-body", "body:embedded.thread_id"},
		{"logical-fallback", `{"prompt_cache_key":"not-a-real-thread","input":"not-an-identity"}`, "child-session", nil, "child-session", "", ""},
		{"no-cache-guess", `{"prompt_cache_key":"not-a-real-thread","input":"not-an-identity"}`, "", nil, "", "", ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			beforeHeaders := testCase.headers.Clone()
			input, errInput := CaptureCodexFingerprintInput(testCase.headers, []byte(testCase.body), testCase.logical)
			if errInput != nil || input.Session != testCase.wantSession || input.Thread != testCase.wantThread || input.ThreadSource != testCase.wantThreadSource {
				t.Fatalf("source=%+v err=%v", input, errInput)
			}
			if !reflect.DeepEqual(testCase.headers, beforeHeaders) {
				t.Fatal("source capture mutated original headers")
			}
		})
	}
	for _, spelling := range []string{"thread-id", "thread_id"} {
		input, errInput := CaptureCodexFingerprintInput(http.Header{"Session-Id": {"session-a"}, http.CanonicalHeaderKey(spelling): {"thread-b"}}, []byte(`{}`), "")
		if errInput != nil {
			t.Fatal(errInput)
		}
		snapshot, errSnapshot := NewCodexFingerprintSnapshot(fingerprintFixtureSettings(t, config.CodexFingerprintSession), "credential", input, nil, bytes.NewReader(make([]byte, 10)))
		if errSnapshot != nil || snapshot.Thread != "baaedf2a-42e6-4d7d-af96-7722c247820a" {
			t.Fatalf("alias changed the derived thread: %+v err=%v", snapshot, errSnapshot)
		}
	}
}

func TestCodexFingerprintDuplicateManagedKeys(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"client_metadata":{"thread_id":"a","thread_id":"b"}}`,
		`{"client_metadata":{},"client_metadata":{"thread_id":"b"}}`,
		`{"client_metadata":{"installation_id":"a","installation_id":"b"}}`,
		`{"client_metadata":{"x-codex-turn-metadata":"{}","x-codex-turn-metadata":"{}"}}`,
		`{"client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"a\",\"thread_id\":\"b\"}"}}`,
	} {
		if _, errInput := CaptureCodexFingerprintInput(nil, []byte(body), ""); errInput == nil || !strings.Contains(errInput.Error(), "duplicate managed") {
			t.Fatalf("ambiguous managed body accepted: %s err=%v", body, errInput)
		}
	}
	if _, errInput := CaptureCodexFingerprintInput(http.Header{"X-Codex-Turn-Metadata": {`{"turn_id":"a","turn_id":"b"}`}}, []byte(`{}`), ""); errInput == nil {
		t.Fatal("duplicate embedded header identity accepted")
	}
	// Unknown user object duplicates stay outside the managed identity scope.
	if _, errInput := CaptureCodexFingerprintInput(nil, []byte(`{"input":{"thread_id":"user-a","thread_id":"user-b"},"client_metadata":{"unknown":1,"unknown":2}}`), ""); errInput != nil {
		t.Fatalf("unrelated business/unknown keys rejected: %v", errInput)
	}
}

func TestCodexFingerprintAliasesAndBusinessIsolation(t *testing.T) {
	t.Parallel()
	snapshot := fingerprintFixtureSnapshot(t, config.CodexFingerprintSession)
	ctx := WithCodexFingerprintSnapshot(t.Context(), snapshot)
	body := `{"previous_response_id":"resp-real","conversation_id":"conversation-real","prompt_cache_key":"explicit-cache","input":[{"content":"thread_id must remain text","arguments":{"thread_id":"tool-thread","turn_id":"tool-turn"}}],"client_metadata":{"installation_id":"old-alias","session-id":"old-alias","thread-id":"old-alias","window_id":"old-alias","turn-id":"old-alias","client_request_id":"old-alias","turn_started_at_unix_ms":1,"sandbox":{"installation_id":"user-defined"},"x-codex-turn-metadata":"{\"session_id\":\"old\",\"turn-id\":\"old\",\"unknown\":\"保留🙂\"}"}}`
	doc := ojson.NewDocString(body)
	business := doc.Get("input").Raw
	if errApply := ApplyCodexFingerprintBody(ctx, doc, true, false); errApply != nil {
		t.Fatal(errApply)
	}
	expected := map[string]string{
		"x-codex-installation-id": snapshot.Installation, "installation_id": snapshot.Installation,
		"session_id": snapshot.Session, "session-id": snapshot.Session,
		"thread_id": snapshot.Thread, "thread-id": snapshot.Thread,
		"x-codex-window-id": snapshot.Window, "window_id": snapshot.Window,
		"turn_id": snapshot.Turn, "turn-id": snapshot.Turn,
		"x-client-request-id": snapshot.Thread, "client_request_id": snapshot.Thread,
	}
	for field, want := range expected {
		if got := doc.Get("client_metadata." + field).String(); got != want {
			t.Fatalf("metadata.%s=%q, want %q", field, got, want)
		}
	}
	if doc.Get("client_metadata.turn_started_at_unix_ms").Int() != snapshot.StartedAtUnixMS || doc.Get("input").Raw != business || doc.Get("previous_response_id").String() != "resp-real" || doc.Get("conversation_id").String() != "conversation-real" || doc.Get("prompt_cache_key").String() != "explicit-cache" || doc.Get("client_metadata.sandbox.installation_id").String() != "user-defined" {
		t.Fatalf("business state or time changed incorrectly: %s", doc.String())
	}
	embedded := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").String())
	for field, want := range map[string]string{"installation_id": snapshot.Installation, "session_id": snapshot.Session, "thread_id": snapshot.Thread, "window_id": snapshot.Window, "turn_id": snapshot.Turn, "turn-id": snapshot.Turn, "unknown": "保留🙂"} {
		if embedded.Get(field).String() != want {
			t.Fatalf("embedded.%s=%s, want %s", field, embedded.Get(field).String(), want)
		}
	}
	headers := http.Header{"thread-id": {"old", "other"}, "Thread-Id": {"old-canonical"}, "thread_id": {"old-alias"}, "session_id": {"old"}, "X-Codex-Turn-State": {"real-response-state"}}
	if errHeaders := ApplyCodexFingerprintHeaders(ctx, headers); errHeaders != nil {
		t.Fatal(errHeaders)
	}
	for name, want := range map[string]string{"Session-Id": snapshot.Session, "session_id": snapshot.Session, "Thread-Id": snapshot.Thread, "thread_id": snapshot.Thread, "X-Codex-Installation-Id": snapshot.Installation, "X-Codex-Window-Id": snapshot.Window, "X-Client-Request-Id": snapshot.Thread, "X-Codex-Turn-State": "real-response-state"} {
		if got := firstFingerprintHeader(headers, name); got != want {
			t.Fatalf("header %s=%q, want %q", name, got, want)
		}
	}
	if _, present := headers["thread-id"]; present || len(headers["Thread-Id"]) != 1 {
		t.Fatal("duplicate/case variant header survived convergence")
	}
}

func TestCodexFingerprintEmbeddedHeaderCompactionUnicodeAndControls(t *testing.T) {
	t.Parallel()
	snapshot := fingerprintFixtureSnapshot(t, config.CodexFingerprintFull)
	ctx := WithCodexFingerprintSnapshot(t.Context(), snapshot)
	pretty := "{\r\n  \"unknown\": \"保留🙂\",\r\n  \"line\": \"escaped\\r\\nvalue\",\r\n  \"control\": \"literal\x7fDEL\",\r\n  \"thread_id\": \"old\"\r\n}"
	headers := http.Header{"X-Codex-Turn-Metadata": {pretty}}
	if errHeaders := ApplyCodexFingerprintHeaders(ctx, headers); errHeaders != nil {
		t.Fatal(errHeaders)
	}
	encoded := headers.Get("X-Codex-Turn-Metadata")
	for _, b := range []byte(encoded) {
		if b >= 128 || b < 32 || b == 127 {
			t.Fatalf("invalid raw HTTP header byte %#x in %q", b, encoded)
		}
	}
	if !ojson.Valid(encoded) || ojson.Get(encoded, "unknown").String() != "保留🙂" || ojson.Get(encoded, "line").String() != "escaped\r\nvalue" || ojson.Get(encoded, "control").String() != "literal\x7fDEL" || ojson.Get(encoded, "thread_id").String() != snapshot.Thread {
		t.Fatalf("header JSON lost content: %s", encoded)
	}
	if _, errEncode := asciiFingerprintJSON("invalid {"); errEncode == nil {
		t.Fatal("invalid JSON header encoder silently succeeded")
	}
}

func TestCodexFingerprintMalformedCarrierRepair(t *testing.T) {
	t.Parallel()
	snapshot := fingerprintFixtureSnapshot(t, config.CodexFingerprintSession)
	ctx := WithCodexFingerprintSnapshot(t.Context(), snapshot)
	for _, raw := range []string{`null`, `[]`, `3`, `""`, `" "`, `"invalid"`, `true`} {
		t.Run(raw, func(t *testing.T) {
			doc := ojson.NewDocString(`{"client_metadata":` + raw + `,"input":[{"text":"keep"}]}`)
			if errApply := ApplyCodexFingerprintBody(ctx, doc, true, false); errApply != nil || doc.Get("client_metadata.thread_id").String() != snapshot.Thread || doc.Get("input.0.text").String() != "keep" {
				t.Fatalf("outer repair=%s err=%v", doc.String(), errApply)
			}
			doc = ojson.NewDocString(`{"client_metadata":{"keep":{"sandbox":true},"x-codex-turn-metadata":` + raw + `}}`)
			if errApply := ApplyCodexFingerprintBody(ctx, doc, true, false); errApply != nil {
				t.Fatal(errApply)
			}
			if doc.Get("client_metadata.keep.sandbox").Bool() != true || ojson.Get(doc.Get("client_metadata.x-codex-turn-metadata").String(), "turn_id").String() != snapshot.Turn {
				t.Fatalf("embedded repair lost unknown member: %s", doc.String())
			}
		})
	}
	doc := ojson.NewDocString(`{"input":[]}`)
	if errApply := ApplyCodexFingerprintBody(ctx, doc, false, false); errApply != nil || doc.Get("client_metadata").Exists() {
		t.Fatalf("contract forbidding metadata creation was ignored: %s err=%v", doc.String(), errApply)
	}
}

func TestCodexFingerprintDevicePreservesSessionTurnAndCache(t *testing.T) {
	t.Parallel()
	ctx := WithCodexFingerprintSnapshot(t.Context(), fingerprintFixtureSnapshot(t, config.CodexFingerprintDevice))
	original := `{"client_metadata":{"session_id":"original-s","thread_id":"original-t","turn_id":"original-u","turn_started_at_unix_ms":123,"x-codex-turn-metadata":"{\"thread_id\":\"embedded-t\",\"turn_id\":\"embedded-u\"}"},"prompt_cache_key":"original-cache"}`
	doc := ojson.NewDocString(original)
	if errApply := ApplyCodexFingerprintBody(ctx, doc, true, true); errApply != nil {
		t.Fatal(errApply)
	}
	for field, want := range map[string]string{"session_id": "original-s", "thread_id": "original-t", "turn_id": "original-u"} {
		if doc.Get("client_metadata."+field).String() != want {
			t.Fatalf("device changed %s", field)
		}
	}
	if doc.Get("client_metadata.turn_started_at_unix_ms").Int() != 123 || doc.Get("prompt_cache_key").String() != "original-cache" {
		t.Fatal("device changed time or cache")
	}
	headers := http.Header{"Session-Id": {"s"}, "Thread-Id": {"t"}, "X-Client-Request-Id": {"r"}, "X-Codex-Window-Id": {"w"}}
	if errApply := ApplyCodexFingerprintHeaders(ctx, headers); errApply != nil {
		t.Fatal(errApply)
	}
	for name, want := range map[string]string{"Session-Id": "s", "Thread-Id": "t", "X-Client-Request-Id": "r", "X-Codex-Window-Id": "w"} {
		if headers.Get(name) != want {
			t.Fatalf("device changed header %s", name)
		}
	}
}

func TestCodexFingerprintOffLeavesRawAndInvalidCarriersUntouched(t *testing.T) {
	t.Parallel()
	for _, auth := range []*cliproxyauth.Auth{
		{ID: "oauth-default", Provider: "codex", Metadata: map[string]any{"access_token": "synthetic"}},
		{ID: "oauth-explicit-off", Provider: "codex", Metadata: map[string]any{"access_token": "synthetic", "codex_fingerprint": map[string]any{"mode": "off", "seed": "invalid-dormant-seed"}}},
		{ID: "api-key", Provider: "codex", Attributes: map[string]string{"api_key": "synthetic"}, Metadata: map[string]any{"codex_fingerprint": 123}},
		{ID: "other-provider", Provider: "claude", Metadata: map[string]any{"access_token": "synthetic", "codex_fingerprint": 123}},
	} {
		t.Run(auth.ID, func(t *testing.T) {
			cfg := &config.Config{}
			if auth.ID != "oauth-default" {
				cfg.Codex.Fingerprint.Mode = config.CodexFingerprintFull
			}
			body := []byte(" { \"client_metadata\": {\"thread_id\":\"a\",\"thread_id\":\"b\"}, \"input\": [] } ")
			opts := cliproxyexecutor.Options{Headers: http.Header{"X-Codex-Turn-Metadata": {"invalid\r\nheader"}}, OriginalRequest: body}
			ctx := t.Context()
			prepared, errPrepare := PrepareCodexFingerprint(ctx, cfg, auth, cliproxyexecutor.Request{Payload: body}, opts)
			if errPrepare != nil || prepared != ctx || CodexFingerprintFromContext(prepared) != nil {
				t.Fatalf("off entered identity pipeline: ctxsame=%v err=%v", prepared == ctx, errPrepare)
			}
			doc := ojson.NewDoc(body)
			if errApply := ApplyCodexFingerprintBody(prepared, doc, true, true); errApply != nil || !bytes.Equal(doc.Bytes(), body) {
				t.Fatalf("off reencoded raw body: %s err=%v", doc.String(), errApply)
			}
			if errApply := ApplyCodexFingerprintHeaders(prepared, opts.Headers); errApply != nil || opts.Headers.Get("X-Codex-Turn-Metadata") != "invalid\r\nheader" {
				t.Fatalf("off modified raw header err=%v", errApply)
			}
		})
	}
}

func fingerprintFixtureAuth(mode string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{ID: "credential", Provider: "codex", Metadata: map[string]any{"access_token": "synthetic-access", "codex_fingerprint": map[string]any{"mode": mode, "seed": fingerprintFixtureSeed, "algorithm_version": 1}}}
}

func TestCodexFingerprintOperationRetryConcurrencyAndCredentialSwitch(t *testing.T) {
	t.Parallel()
	auth := fingerprintFixtureAuth("session")
	opts := cliproxyexecutor.Options{Headers: http.Header{"Session-Id": {"session-a"}, "Thread-Id": {"thread-b"}}, OriginalRequest: []byte(`{"input":"same turn"}`)}
	req := cliproxyexecutor.Request{Payload: bytes.Clone(opts.OriginalRequest)}
	ctx := cliproxyexecutor.WithCodexFingerprintOperation(t.Context(), &cliproxyexecutor.CodexFingerprintOperation{})
	var group sync.WaitGroup
	snapshots := make(chan *CodexFingerprintSnapshot, 16)
	for range 16 {
		group.Go(func() {
			prepared, errPrepare := PrepareCodexFingerprint(ctx, &config.Config{}, auth, req, opts)
			if errPrepare != nil {
				t.Errorf("prepare: %v", errPrepare)
				return
			}
			snapshots <- CodexFingerprintFromContext(prepared)
		})
	}
	group.Wait()
	close(snapshots)
	var first *CodexFingerprintSnapshot
	for snapshot := range snapshots {
		if first == nil {
			first = snapshot
		}
		if !reflect.DeepEqual(first, snapshot) {
			t.Fatal("concurrent retries did not reuse one immutable turn snapshot")
		}
	}
	if first == nil {
		t.Fatal("no snapshots produced")
	}
	prepared, errPrepare := PrepareCodexFingerprint(ctx, &config.Config{}, auth, req, opts)
	if errPrepare != nil {
		t.Fatal(errPrepare)
	}
	detached := CodexFingerprintFromContext(prepared)
	detached.Thread = "mutated-copy"
	if CodexFingerprintFromContext(prepared).Thread != first.Thread {
		t.Fatal("a caller mutated a shared snapshot")
	}
	other := fingerprintFixtureAuth("full")
	other.ID = "different-credential"
	other.Metadata["codex_fingerprint"].(map[string]any)["seed"] = "ffeeddcc-bbaa-4988-8776-554433221100"
	otherCtx, errOther := PrepareCodexFingerprint(prepared, &config.Config{}, other, req, opts)
	if errOther != nil {
		t.Fatal(errOther)
	}
	otherSnapshot := CodexFingerprintFromContext(otherCtx)
	if otherSnapshot.Installation == first.Installation || otherSnapshot.Session == first.Session || otherSnapshot.Turn == first.Turn || otherSnapshot.Source.Thread != "thread-b" {
		t.Fatal("credential switch reused identity or lost original sources")
	}
	apiKey := &cliproxyauth.Auth{ID: "api-key", Provider: "codex", Attributes: map[string]string{"api_key": "synthetic"}}
	cleared, errClear := PrepareCodexFingerprint(otherCtx, &config.Config{}, apiKey, req, opts)
	if errClear != nil || CodexFingerprintFromContext(cleared) != nil {
		t.Fatalf("API Key switch retained OAuth snapshot err=%v", errClear)
	}
	newOperation := cliproxyexecutor.WithCodexFingerprintOperation(t.Context(), &cliproxyexecutor.CodexFingerprintOperation{})
	newCtx, errNew := PrepareCodexFingerprint(newOperation, &config.Config{}, auth, req, opts)
	if errNew != nil || CodexFingerprintFromContext(newCtx).Turn == first.Turn || CodexFingerprintFromContext(newCtx).Thread != first.Thread {
		t.Fatalf("new turn relation failed err=%v", errNew)
	}
	if string(opts.OriginalRequest) != `{"input":"same turn"}` || opts.Headers.Get("Thread-Id") != "thread-b" || req.Payload[0] != '{' {
		t.Fatal("original request inputs were mutated")
	}
}

func TestCodexFingerprintExplicitHeadersAndCacheSourcePriority(t *testing.T) {
	t.Parallel()
	snapshot := fingerprintFixtureSnapshot(t, config.CodexFingerprintFull)
	ctx := WithCodexFingerprintSnapshot(t.Context(), snapshot)
	headers := make(http.Header)
	auth := &cliproxyauth.Auth{Attributes: map[string]string{"header:User-Agent": "operator-ua", "header:X-Codex-Installation-Id": "$X-Operator-Device"}}
	if errHeaders := FinalizeCodexFingerprintHeaders(ctx, headers, auth, http.Header{"X-Operator-Device": {"operator-device"}}, "", CodexResponses, nil); errHeaders != nil {
		t.Fatal(errHeaders)
	}
	if headers.Get("User-Agent") != "operator-ua" || headers.Get("X-Codex-Installation-Id") != "operator-device" {
		t.Fatal("explicit operator header overrides lost final priority")
	}
	for _, automatic := range []bool{false, true} {
		doc := ojson.NewDocString(`{"prompt_cache_key":"same-value-as-original-session"}`)
		if errBody := ApplyCodexFingerprintBody(ctx, doc, false, automatic); errBody != nil {
			t.Fatal(errBody)
		}
		want := "same-value-as-original-session"
		if automatic {
			want = snapshot.Session
		}
		if doc.Get("prompt_cache_key").String() != want {
			t.Fatalf("cache source automatic=%v ignored", automatic)
		}
	}
}

func TestCodexFingerprintDiagnosticSnapshotOmitsSeedAndToken(t *testing.T) {
	t.Parallel()
	snapshot := fingerprintFixtureSnapshot(t, config.CodexFingerprintSession)
	encoded, errMarshal := MarshalCodexFingerprintSnapshot(*snapshot)
	if errMarshal != nil || bytes.Contains(encoded, []byte(fingerprintFixtureSeed)) || bytes.Contains(encoded, []byte("synthetic-access")) {
		t.Fatalf("private identity exposed err=%v", errMarshal)
	}
	var decoded CodexFingerprintSnapshot
	if errDecode := json.Unmarshal(encoded, &decoded); errDecode != nil || decoded.Turn != snapshot.Turn {
		t.Fatalf("diagnostic snapshot not round-trippable err=%v", errDecode)
	}
}

func TestCodexFingerprintNewTurnAndInternalSuboperation(t *testing.T) {
	t.Parallel()
	auth := fingerprintFixtureAuth("session")
	req := cliproxyexecutor.Request{Payload: []byte(`{"input":"original operation"}`)}
	opts := cliproxyexecutor.Options{Headers: http.Header{"Session-Id": {"session-a"}, "Thread-Id": {"thread-b"}}}
	ctx := cliproxyexecutor.WithCodexFingerprintOperation(t.Context(), &cliproxyexecutor.CodexFingerprintOperation{})
	parentCtx, errParent := PrepareCodexFingerprint(ctx, nil, auth, req, opts)
	if errParent != nil {
		t.Fatal(errParent)
	}
	parent := CodexFingerprintFromContext(parentCtx)
	childCtx, errChild := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "internal-summary-1"), nil, auth, req, opts)
	if errChild != nil {
		t.Fatal(errChild)
	}
	child := CodexFingerprintFromContext(childCtx)
	if child.Turn == parent.Turn || child.ParentTurn != parent.Turn || child.Thread != parent.Thread || child.Installation != parent.Installation {
		t.Fatalf("child/parent association failed: child=%+v parent=%+v", child, parent)
	}
	retryCtx, errRetry := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "internal-summary-1"), nil, auth, req, opts)
	if errRetry != nil || !reflect.DeepEqual(CodexFingerprintFromContext(retryCtx), child) {
		t.Fatalf("child retry re-rolled its turn: %v", errRetry)
	}
	newCtx, errNew := PrepareCodexFingerprint(NewCodexFingerprintTurn(parentCtx), nil, auth, req, opts)
	if errNew != nil {
		t.Fatal(errNew)
	}
	newTurn := CodexFingerprintFromContext(newCtx)
	if newTurn.Turn == parent.Turn || newTurn.Thread != parent.Thread || newTurn.ParentTurn != "" {
		t.Fatalf("new WS turn relations failed: %+v", newTurn)
	}
	if NewCodexFingerprintTurn(t.Context()) != t.Context() {
		t.Fatal("off allocated new turn context")
	}
	pinnedParent, errPin := WithPinnedCodexFingerprintTurn(parentCtx, parent)
	if errPin != nil {
		t.Fatal(errPin)
	}
	pinnedTurn := CodexFingerprintFromContext(pinnedParent)
	pinnedChildCtx, errPinnedChild := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(pinnedParent, "summary-from-pinned-connection"), nil, auth, req, opts)
	if errPinnedChild != nil {
		t.Fatal(errPinnedChild)
	}
	pinnedChild := CodexFingerprintFromContext(pinnedChildCtx)
	if pinnedChild.Turn == pinnedTurn.Turn || pinnedChild.ParentTurn != pinnedTurn.Turn || CodexFingerprintConnectionPinned(pinnedChildCtx) {
		t.Fatalf("internal child inherited its parent's connection pin: child=%+v parent=%+v", pinnedChild, pinnedTurn)
	}
}

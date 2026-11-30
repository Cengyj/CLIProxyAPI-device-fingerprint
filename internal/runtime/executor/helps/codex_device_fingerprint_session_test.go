package helps

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexSessionSubjectAndRoot(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}}
	resolve := func(file, account, member, plan, device string) CodexDevicePolicy {
		a := codexDeviceTestAuth(file, account)
		a.Metadata["chatgpt_user_id"] = member
		a.Metadata["plan_type"] = plan
		a.Metadata["codex_installation_id"] = device
		return new(CodexDeviceResolver).Resolve(cfg, a, false, codexDeviceTestURL)
	}
	p := resolve("one", "workspace", "m1", "team", codexDeviceTestID)
	root := NewCodexLogicalTurn([]byte(`{"client_metadata":{"session_id":"s","thread_id":"main"}}`), nil, "caller", "")
	ids := p.SessionIDs(root)
	if ids.SessionID == "" || ids.ThreadID == "" || ids.ThreadID == ids.SessionID || ids.WindowID != ids.ThreadID+":0" {
		t.Fatalf("bad ids %+v", ids)
	}
	for name, policy := range map[string]CodexDevicePolicy{
		"same principal moved": resolve("two", "workspace", "m1", "team", codexDeviceOtherID),
		"other member":         resolve("one", "workspace", "m2", "team", codexDeviceTestID),
		"other workspace":      resolve("one", "workspace2", "m1", "team", codexDeviceTestID),
	} {
		next := policy.SessionIDs(root)
		same := name == "same principal moved"
		if next.IsZero() || (next.SessionID == ids.SessionID) != same || (next.ThreadID == ids.ThreadID) != same {
			t.Errorf("%s: %+v vs %+v", name, next, ids)
		}
	}
	for _, p := range []CodexDevicePolicy{
		resolve("unknown", "workspace", "", "team", codexDeviceTestID),
		resolve("unknown", "", "", "", ""),
		resolve("legacy", "workspace", "", "", ""),
	} {
		if !p.Enabled || p.ID == "" || p.SessionMode() || !p.SessionIDs(root).IsZero() {
			t.Errorf("unproved public identity %+v", p)
		}
	}
	personal := resolve("a", "person", "", "plus", "")
	if personal.SessionIDs(root).IsZero() {
		t.Fatal("explicit personal account lost")
	}
	for _, entry := range []struct {
		session, thread, caller string
		equal                   bool
	}{
		{"s", "child", "caller", true}, {"s", "main", "other", false}, {"different", "main", "caller", false},
	} {
		doc := ojson.NewDocString(`{"client_metadata":{}}`)
		_ = doc.Set("client_metadata.session_id", entry.session)
		_ = doc.Set("client_metadata.thread_id", entry.thread)
		turn := NewCodexLogicalTurn(doc.Bytes(), nil, entry.caller, "")
		other := p.SessionIDs(turn)
		if other.SessionID != ids.SessionID || (other.ThreadID == ids.ThreadID) != entry.equal {
			t.Errorf("%+v -> %+v vs %+v", entry, other, ids)
		}
		full := p
		full.Mode = CodexDeviceModeFull
		unified := full.SessionIDs(turn)
		if unified.SessionID != ids.SessionID || unified.ThreadID != ids.SessionID || unified.WindowID != ids.SessionID+":0" {
			t.Fatalf("full %+v", unified)
		}
	}
}

func TestCodexSessionRootPrecedence(t *testing.T) {
	root := func(body string, headers http.Header, caller, exec string) CodexSessionRoot {
		return NewCodexLogicalTurn([]byte(body), headers, caller, exec).Root
	}
	headers := http.Header{"sEssion-Id": {"header-later"}, "Session-Id": {"hyphen", "ignored"}, "Session_id": {"underscore"}, "Thread-Id": {"thr"}}
	orig := root(`{"client_metadata":{"session_id":"flat","thread_id":"cruft","x-codex-turn-metadata":"{\"session_id\":\"nested\"}"}}`, headers, "caller", "executing")
	if orig != CodexSourceSessionRoot("caller", "flat") {
		t.Fatal("flat not preferred")
	}
	nested := root(`{"client_metadata":{"session_id":42,"x-codex-turn-metadata":"{\"session_id\":\"nested\"}"}}`, headers, "caller", "executing")
	if nested != CodexSourceSessionRoot("caller", "nested") {
		t.Fatal("non-string accepted")
	}
	for i := 0; i < 16; i++ {
		if root("{}", headers, "caller", "") != CodexSourceSessionRoot("caller", "hyphen") {
			t.Fatal("header precedence")
		}
	}
	if root("{}", http.Header{"Session_id": {"underscore"}}, "caller", "") != CodexSourceSessionRoot("caller", "underscore") {
		t.Fatal("underscore lost")
	}
	t0 := root("{}", http.Header{"Thread-Id": {"x"}}, "caller", "")
	sub := root("{}", http.Header{"Thread-Id": {"child"}, "X-Codex-Parent-Thread-Id": {"x"}}, "caller", "")
	if sub != t0 || t0 == CodexSourceSessionRoot("caller", "x") || t0 == root("{}", nil, "caller", "x") {
		t.Fatal("thread namespace or parent root")
	}
	common := strings.Repeat("s", 256)
	if root("{}", http.Header{"Session-Id": {common + "1"}}, "caller", "") == root("{}", http.Header{"Session-Id": {common + "2"}}, "caller", "") {
		t.Fatal("long IDs conflated")
	}
	if root("{}", nil, "caller", "") == root("{}", nil, "caller", "") || root("{}", headers, "", "claimed") == root("{}", headers, "", "claimed") {
		t.Fatal("anonymous calls collapsed")
	}
}

func TestCodexSessionTurnCarriers(t *testing.T) {
	p := CodexDevicePolicy{Enabled: true, Mode: CodexDeviceModeSession, ID: codexDeviceTestID, sessionID: codexDeviceOtherID}
	source := http.Header{"X-Codex-Turn-Metadata": {`{"session_id":"header","thread_id":"header","turn_id":"header","turn_started_at_unix_ms":10,"note":"雪"}`, `{"u":900719925474099399999}`, "invalid"}}
	body := []byte(`{"prompt_cache_key":"s","previous_response_id":"r","client_metadata":{"session_id":"s","session_\u0069d":"dup","thread_id":"t","x-codex-window-id":"old","turn_id":"flat","x-codex-turn-metadata":"{\"session_id\":\"nested\",\"session_\\u0069d\":\"dupe\",\"turn_id\":\"body-turn\",\"turn_started_at_unix_ms\":9007199254740993,\"other\":42,\"other\":-1}"}}`)
	turn := NewCodexLogicalTurn(body, source, "caller", "")
	ids := p.SessionIDs(turn)
	if ids.TurnID != "body-turn" || ids.StartedMS != 9007199254740993 {
		t.Fatalf("turn %+v", ids)
	}
	doc := ojson.NewDoc(body)
	if err := p.ApplyDoc(doc, false, body); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplySessionDoc(doc, ids, body); err != nil {
		t.Fatal(err)
	}
	originalHeaders := source.Clone()
	target := http.Header{"Session-Id": {"one", "two"}, "session_id": {"three"}, "X-Client-Request-Id": {"request"}, "Conversation_id": {"cache"}}
	p.ApplyHeadersFromSource(target, source)
	p.ApplySessionHeaders(target, ids)
	if !reflect.DeepEqual(originalHeaders, source) || len(target["Session-Id"]) != 2 || target["session_id"][0] != ids.SessionID || target["Session-Id"][1] != ids.SessionID || target.Get("X-Client-Request-Id") != "request" || target["Conversation_id"][0] != "cache" || doc.Get("prompt_cache_key").Str != "s" || doc.Get("previous_response_id").Str != "r" {
		t.Fatalf("alias/cache/protocol handling %v %s", target, doc.String())
	}
	if len(target.Values("X-Codex-Turn-Metadata")) != 2 {
		t.Fatal("header multiplicity")
	}
	for _, raw := range append(target.Values("X-Codex-Turn-Metadata"), doc.Get("client_metadata.x-codex-turn-metadata").Str) {
		inner := ojson.Parse(raw)
		if inner.Get("session_id").Str != ids.SessionID || inner.Get("thread_id").Str != ids.ThreadID || inner.Get("window_id").Str != ids.WindowID || inner.Get("turn_id").Str != ids.TurnID || inner.Get("turn_started_at_unix_ms").Raw != "9007199254740993" {
			t.Fatalf("inconsistent %s", raw)
		}
		n := 0
		inner.ForEach(func(k, v ojson.Result) bool {
			if k.Str == "session_id" {
				n++
			}
			return true
		})
		if n != 1 {
			t.Fatalf("duplicate session %s", raw)
		}
	}
	if strings.Count(doc.Get("client_metadata.x-codex-turn-metadata").Str, `"other":`) != 2 || ojson.Get(target.Values("X-Codex-Turn-Metadata")[1], "u").Raw != "900719925474099399999" {
		t.Fatal("unknown raw fields lost")
	}
	if doc.Get("client_metadata.turn_id").Str != ids.TurnID || doc.Get("client_metadata.x-codex-window-id").Str != ids.WindowID {
		t.Fatal("flat fields split")
	}

	empty := []byte(`{"client_metadata":{}}`)
	anon := NewCodexLogicalTurn(empty, nil, "caller", "")
	if anon.TurnID != "" || anon.StartedMS != 0 {
		t.Fatal("unnecessary turn")
	}
	for _, hdr := range []http.Header{{"X-Codex-Turn-Metadata": {"{}"}}, {"X-Codex-Turn-Metadata": {`{"turn_id":3,"turn_started_at_unix_ms":"wrong"}`}}} {
		round := NewCodexLogicalTurn(empty, hdr, "caller", "")
		if round.TurnID == "" || round.StartedMS == 0 || NewCodexLogicalTurn(empty, hdr, "caller", "").TurnID == round.TurnID {
			t.Fatal("new rounds shared identity")
		}
		p.ApplySessionHeaders(hdr, p.SessionIDs(round))
		if ojson.Get(hdr.Get("X-Codex-Turn-Metadata"), "turn_id").Str != round.TurnID {
			t.Fatal("generated turn lost")
		}
	}
}

func TestCodexSessionSIWCAndControls(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
	outer := codexDeviceTestAuth("file", "outer")
	outer.Metadata["plan_type"] = "plus"
	var resolver CodexDeviceResolver
	selectPolicy := func(bearer string) CodexDevicePolicy {
		outer.Metadata["siwc"] = map[string]any{"access_token": bearer, "device_id": codexDeviceTestID}
		return resolver.Resolve(cfg, outer, true, codexDeviceTestURL)
	}
	if selectPolicy("opaque").SessionMode() {
		t.Fatal("borrowed outer principal")
	}
	token := func(sub, exp string) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"issuer","sub":"`+sub+`","exp":`+exp+`}`)) + ".sig"
	}
	p := selectPolicy(token("member", "1"))
	if !p.SessionMode() || selectPolicy(token("member", "2")).sessionID != p.sessionID || selectPolicy(token("other", "2")).sessionID == p.sessionID {
		t.Fatal("selected SIWC subject not stable and distinct")
	}
	raw := []byte(`{"client_metadata":{"thread_id":"old","x-codex-turn-metadata":"{\"session_id\":\"old\",\"note\":1}"}}`)
	ids := p.SessionIDs(NewCodexLogicalTurn(raw, nil, "caller", ""))
	for _, control := range []bool{false, true} {
		policy := p
		if control {
			policy.SIWC = false
		}
		doc := ojson.NewDoc(raw)
		if err := policy.ApplyDoc(doc, control, raw); err != nil {
			t.Fatal(err)
		}
		var err error
		if control {
			err = policy.ApplyControlSessionDoc(doc, ids, raw)
		} else {
			err = policy.ApplySessionDoc(doc, ids, raw)
		}
		if err != nil {
			t.Fatal(err)
		}
		meta := doc.Get("client_metadata")
		embedded := ojson.Parse(meta.Get("x-codex-turn-metadata").Str)
		if meta.Get("session_id").Exists() || meta.Get("x-codex-window-id").Exists() || embedded.Get("turn_started_at_unix_ms").Exists() || embedded.Get("thread_id").Exists() || embedded.Get("session_id").Str != ids.SessionID || meta.Get("thread_id").Str != ids.ThreadID {
			t.Fatal(doc.String())
		}
	}
}

func TestCodexSessionHandshakeBindsOnlyStableFieldsAfterFirstFrame(t *testing.T) {
	p := CodexDevicePolicy{Enabled: true, Mode: CodexDeviceModeFull, ID: codexDeviceTestID, sessionID: codexDeviceOtherID}
	makeHandshake := func(session, turn string, ms int64) CodexDeviceIdentity {
		hdr := http.Header{"Session-Id": {session}, "Thread-Id": {"thread"}}
		obj := ojson.NewDocString(`{}`)
		_ = obj.Set("turn_id", turn)
		_ = obj.Set("turn_started_at_unix_ms", ms)
		hdr.Set("X-Codex-Turn-Metadata", obj.String())
		return p.IdentityForHandshake(nil, hdr, "")
	}
	a := makeHandshake("external", "turn-1", 100)
	b := makeHandshake("external", "turn-2", 101)
	if !a.CompatibleHandshake(b) || a.AcceptsFirstFrame(b) {
		t.Fatal("turn lifecycle conflated")
	}
	c := makeHandshake("different", "turn-1", 100)
	if a.CompatibleHandshake(c) || a.AcceptsFirstFrame(c) {
		t.Fatal("session 101 not bound")
	}
}

func FuzzCodexSessionTurnCarriers(f *testing.F) {
	for _, seed := range []string{`{}`, `{"session_\u0069d":2,"session_id":"x","n":9007199254740993}`, `{"turn_started_at_unix_ms":9999999999999999999999}`, `{"w":"雪","turn_id":null}`, `bad`, `[]`, ``} {
		f.Add(seed)
	}
	p := CodexDevicePolicy{Enabled: true, Mode: CodexDeviceModeFull, ID: codexDeviceTestID, sessionID: codexDeviceOtherID}
	f.Fuzz(func(t *testing.T, carrier string) {
		if len(carrier) > 65536 {
			t.SkipNow()
		}
		input := ojson.NewDocString(`{"input":[],"client_metadata":{"foo":9007199254740993}}`)
		if err := input.Set("client_metadata.x-codex-turn-metadata", carrier); err != nil {
			t.Fatal(err)
		}
		raw := input.Bytes()
		hdr := http.Header{"X-Codex-Turn-Metadata": {carrier}}
		ids := p.SessionIDs(NewCodexLogicalTurn(raw, hdr, "caller", ""))
		doc := ojson.NewDoc(raw)
		if err := p.ApplyDoc(doc, false, raw); err != nil {
			t.Fatal(err)
		}
		if err := p.ApplySessionDoc(doc, ids, raw); err != nil {
			t.Fatal(err)
		}
		p.ApplyHeaders(hdr)
		p.ApplySessionHeaders(hdr, ids)
		if doc.Get("client_metadata.foo").Raw != "9007199254740993" {
			t.Fatal("unknown field changed")
		}
		if !ojson.Valid(doc.String()) {
			t.Fatal("invalid business payload")
		}
		expected := doc.String()
		if err := p.ApplySessionDoc(doc, ids, raw); err != nil {
			t.Fatal(err)
		}
		if doc.String() != expected {
			t.Fatal("reapplying attempt changed bytes")
		}
		for _, out := range append(hdr.Values("X-Codex-Turn-Metadata"), doc.Get("client_metadata.x-codex-turn-metadata").Str) {
			turn := ojson.Parse(out)
			if !turn.IsObject() || turn.Get("session_id").Str != ids.SessionID || turn.Get("thread_id").Str != ids.SessionID || turn.Get("window_id").Str != ids.WindowID || turn.Get("turn_id").Str != ids.TurnID || codexStartedMS(turn.Get("turn_started_at_unix_ms")) != ids.StartedMS {
				t.Fatalf("inconsistent turn %q", out)
			}
		}
	})
}

func TestCodexSessionSparseRenewalRequiresCurrentEvidence(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}}
	var resolver CodexDeviceResolver
	original := codexDeviceTestAuth("same-file", "workspace")
	original.RegistrationEpoch = 3
	original.CredentialVersion = 1
	original.Metadata["plan_type"] = "team"
	original.Metadata["chatgpt_user_id"] = "one"
	initial := resolver.Resolve(cfg, original, false, codexDeviceTestURL)
	next := original.Clone()
	delete(next.Metadata, "chatgpt_user_id")
	next.Metadata["access_token"] = "changed-opaque"
	next.CredentialVersion++
	unknown := resolver.Resolve(cfg, next, false, codexDeviceTestURL)
	if unknown.ID != initial.ID || unknown.SessionMode() || !unknown.UsesSessionHeaderRules() || unknown.CredentialSubject() == initial.CredentialSubject() {
		t.Fatal("installation recovery authorized an unproved public or private identity")
	}
	next.Metadata["access_token"] = "second-opaque"
	next.CredentialVersion++
	other := resolver.Resolve(cfg, next, false, codexDeviceTestURL)
	if other.CredentialSubject() == unknown.CredentialSubject() {
		t.Fatal("two unknown grants shared internal ownership")
	}
	next.Metadata["access_token"] = codexDeviceTestToken(t, "workspace", "one", "team")
	next.CredentialVersion++
	proven := resolver.Resolve(cfg, next, false, codexDeviceTestURL)
	if !proven.SessionMode() || proven.sessionID != initial.sessionID {
		t.Fatal("proven bearer member lost public session")
	}
}

func TestCodexSessionKnownPersonalAccountAcrossGrants(t *testing.T) {
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
	var resolver CodexDeviceResolver
	for _, plan := range []string{"free", "plus", "pro", "prolite"} {
		auth := codexDeviceTestAuth("outer-"+plan, "personal")
		auth.Metadata["plan_type"] = plan
		personal := resolver.Resolve(cfg, auth, false, codexDeviceTestURL)
		if personal.sessionID == "" {
			t.Fatalf("%s account did not identify a personal grant", plan)
		}
		auth.Metadata["siwc"] = map[string]any{"access_token": "opaque-nested", "id_token": codexDeviceTestToken(t, "personal", "user", plan)}
		nested := resolver.Resolve(cfg, auth, true, codexDeviceTestURL)
		if nested.sessionID != personal.sessionID {
			t.Fatalf("%s nested personal account got different S", plan)
		}
		auth.Metadata["siwc"] = map[string]any{"access_token": codexDeviceTestToken(t, "other", "user", plan)}
		if other := resolver.Resolve(cfg, auth, true, codexDeviceTestURL); other.sessionID == "" || other.sessionID == personal.sessionID {
			t.Fatal("different nested account borrowed outer S")
		}
	}
}

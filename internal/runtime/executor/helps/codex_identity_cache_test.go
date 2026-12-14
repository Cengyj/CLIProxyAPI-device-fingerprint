package helps

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityConcurrentAttemptCache(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: "device", InstallationID: "shared-pin"}
	model := t.Name() + "-" + uuid.NewString()
	var ids [8][16]string
	var workers sync.WaitGroup
	start := make(chan struct{})
	for group := range ids {
		for i := range ids[group] {
			workers.Go(func() {
				a := identityTestAuth()
				a.Metadata["access_token"] = fmt.Sprint("token-", i)
				req := coreexecutor.Request{Model: model, Payload: []byte(`{"input":"first"}`)}
				opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
				ws := i%2 == 0
				switch group {
				case 1:
					a.Metadata["chatgpt_user_id"] = "user-B"
				case 2:
					a.Metadata["account_id"] = "account-B"
				case 3:
					req.Model += "-other"
				case 4:
					req.Payload = []byte(`{"input":"second"}`)
				case 5:
					opts.SourceFormat = sdktranslator.FormatClaude
					req.Payload = []byte(`{"metadata":{"user_id":"opaque"}}`)
				case 6, 7:
					ws = false
					opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: fmt.Sprint("caller-", group)}
					req.Payload = []byte(fmt.Sprintf(`{"input":"text-%d","client_metadata":{"session_id":"dialog"}}`, i))
				}
				<-start
				ctx, err := WithCodexIdentity(t.Context(), cfg, a, false, &req, &opts, ws)
				s := CodexIdentity(ctx)
				if err != nil || !s.Projects() || s.values.installation != "shared-pin" {
					t.Errorf("prepare attempt: %v", err)
					return
				}
				ids[group][i] = s.cacheID
				h := s.CacheHeaders()
				h.Set("Session_id", "changed")
				if s.CacheHeaders().Get("Session_id") != s.cacheID {
					t.Error("mutating outbound headers modified the snapshot")
				}
			})
		}
	}
	close(start)
	workers.Wait()
	seen := make(map[string]bool)
	for group, results := range ids {
		version := uuid.Version(7)
		if group == 5 {
			version = 4
		}
		id, err := uuid.Parse(results[0])
		if err != nil || id.Version() != version || seen[results[0]] {
			t.Errorf("group %d: missing or shared cache identity", group)
		}
		seen[results[0]] = true
		for _, candidate := range results[1:] {
			if candidate != results[0] {
				t.Fatalf("group %d: concurrent attempts diverged", group)
			}
		}
	}
}

func TestCodexIdentityCacheIndependentInput(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = "device"
	opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}}
	req := coreexecutor.Request{Model: t.Name(), Payload: []byte(`{"input":"same","client_metadata":{"session_id":"A","thread_id":"R","x-codex-turn-metadata":"{\"session_id\":\"A\",\"thread_id\":\"R\"}"}}`)}
	ctx, err := WithCodexIdentity(t.Context(), cfg, identityTestAuth(), false, &req, &opts, false)
	if err != nil {
		t.Fatal(err)
	}
	s := CodexIdentity(ctx)
	if s.thread == nil || s.cacheID == "" {
		t.Fatal("missing original evidence")
	}
	req.Payload = []byte(`{"input":"same","client_metadata":{"session_id":"B"}}`)
	got, err := s.ReferenceCacheID(ctx, opts.SourceFormat, req, nil, opts.Metadata)
	if err != nil || got == "" || got == s.cacheID {
		t.Fatalf("cache used another request's session: %v", err)
	}
}

func TestCodexIdentityMalformedCache(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	for _, raw := range []string{
		`{"prompt_cache_key":"explicit-cache","input":[}`,
		`{"prompt_cache_key":"explicit-cache"} extra`,
		`{"prompt_cache_\u006bey":"explicit-cache",`,
		`{"prompt_cache_key":"explicit-cache","prompt_cache_key":"ignored",`,
	} {
		req := coreexecutor.Request{Payload: []byte(raw)}
		opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
		ctx, err := WithCodexIdentity(t.Context(), cfg, identityTestAuth(), false, &req, &opts, false)
		if err != nil || CodexIdentity(ctx).cacheID != "explicit-cache-d5b292b021598170" {
			t.Errorf("explicit fallback lost for malformed JSON")
		}
	}
}

func TestCodexIdentityBodySessionCache(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: "device", InstallationID: "shared"}
	type sample struct {
		session, text, caller, member, account, auth, execution, explicit, turn string
		header, bodyKey                                                         string
		ws                                                                      bool
	}
	cache := func(c sample) string {
		t.Helper()
		a := identityTestAuth()
		if c.member != "" {
			a.Metadata["chatgpt_user_id"] = c.member
		}
		if c.account != "" {
			a.Metadata["account_id"] = c.account
		}
		if c.auth != "" {
			a.ID = c.auth
		}
		doc := ojson.NewDocString(`{}`)
		if c.text != "" {
			_ = doc.Set("input", c.text)
		}
		if c.session != "" {
			_ = doc.SetRaw("client_metadata.session_id", c.session)
		}
		if c.turn != "" {
			_ = doc.Set("client_metadata.x-codex-turn-metadata", c.turn)
		}
		if c.explicit != "" {
			_ = doc.SetRaw("prompt_cache_key", c.explicit)
		}
		if c.bodyKey != "" {
			_ = doc.Set(c.bodyKey, "stronger")
		}
		req := coreexecutor.Request{Model: t.Name(), Payload: doc.Bytes()}
		opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: make(http.Header), Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: c.caller, coreexecutor.ExecutionSessionMetadataKey: c.execution}}
		if c.header != "" {
			opts.Headers.Set(c.header, "stronger")
			if c.header == "X-Codex-Turn-Metadata" {
				opts.Headers.Set(c.header, `{"session_id":"stronger"}`)
			}
		}
		ctx, err := WithCodexIdentity(t.Context(), cfg, a, false, &req, &opts, c.ws)
		if err != nil {
			t.Fatal(err)
		}
		s := CodexIdentity(ctx)
		if s.values.session == "" && (s.CacheHeaders().Get("Session-Id") != "" || s.cacheID != "" && (s.CacheHeaders().Get("Session_id") != s.cacheID || s.CacheHeaders().Get("Conversation_id") != s.cacheID)) {
			t.Error("promoted a body session or detached the automatic cache aliases")
		}
		return s.cacheID
	}
	base := sample{session: `"A"`, text: "same", caller: "alice"}
	id := cache(base)
	if parsed, err := uuid.Parse(id); err != nil || parsed.Version() != 7 {
		t.Fatal("expected a generated v7 cache key")
	}
	other := base
	other.text = "changed"
	if cache(other) != id || cache(base) != id {
		t.Error("same body session must survive a new opening and a resend")
	}
	for _, change := range []func(*sample){
		func(s *sample) { s.session = `"B"` }, func(s *sample) { s.caller = "bob" }, func(s *sample) { s.member = "other" },
		func(s *sample) { s.account = "other" }, func(s *sample) { s.auth = "other" },
	} {
		c := base
		change(&c)
		if cache(c) == id {
			t.Error("body session or owner boundary collapsed")
		}
	}
	legacy := cache(sample{text: "same", caller: "alice"})
	if cache(sample{text: "same", session: `"A"`}) != legacy {
		t.Error("an anonymous session changed the legacy text fallback")
	}
	for _, invalid := range []string{`null`, `false`, `1`, `[]`, `{}`, `""`, `"  "`} {
		c := base
		c.session = invalid
		if cache(c) != legacy {
			t.Error("invalid session changed the fallback")
		}
	}
	for _, turn := range []string{`{"session_id":"B"}`, `{"session_id":true}`, `{"session_id":"A","session_\u0069d":"B"}`, `not-json`} {
		c := base
		c.turn = turn
		if cache(c) != legacy {
			t.Error("ambiguous turn changed the fallback")
		}
	}
	for _, priority := range []sample{
		{execution: "socket"}, {ws: true}, {ws: true, execution: "socket"},
		{header: "Session-Id"}, {header: "Session_id"}, {header: "Conversation_id"}, {header: "X-Codex-Turn-Metadata"},
		{bodyKey: "session_id"}, {bodyKey: "metadata.session_id"}, {bodyKey: "promptCacheKey"},
		{explicit: `"client-session"`}, {explicit: `null`}, {explicit: `""`},
	} {
		priority.text, priority.caller, priority.session = "same", "alice", `"A"`
		first := cache(priority)
		priority.session = `"B"`
		if cache(priority) != first {
			t.Errorf("lost a higher-priority source or changed the WS handshake: %+v", priority)
		}
		if priority.explicit == `"client-session"` && first != "client-session-74ed1d76e301f75d" {
			t.Error("explicit vector changed")
		}
	}
	base.text = ""
	if cache(base) != "" {
		t.Error("invented a key without an existing seed")
	}
}

func commitTestThread(t *testing.T, s *CodexIdentitySnapshot, body []byte) {
	t.Helper()
	checked, err := s.CheckFrame(body, false)
	if err != nil {
		t.Fatal(err)
	}
	checked.Observation(nil).Commit(t.Context(), CodexHandshake{})
}

func TestCodexIdentityThreadObservationExpiry(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	a := identityTestAuth()
	opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}}
	prepare := func(raw string) (*CodexIdentitySnapshot, *ojson.Doc) {
		t.Helper()
		req := coreexecutor.Request{Payload: []byte(raw)}
		ctx, err := WithCodexIdentity(t.Context(), cfg, a, false, &req, &opts, false)
		if err != nil {
			t.Fatal(err)
		}
		s := CodexIdentity(ctx)
		doc := ojson.NewDoc(req.Payload)
		if err = s.ProjectBody(doc); err != nil {
			t.Fatal(err)
		}
		return s, doc
	}
	root, doc := prepare(`{"client_metadata":{"session_id":"dialog","thread_id":"thread-A","x-codex-turn-metadata":"{\"session_id\":\"dialog\",\"thread_id\":\"thread-A\"}"}}`)
	if root.thread == nil {
		t.Fatal("missing candidate")
	}
	key := root.thread.marker
	shard := codexThreads.shard(key)
	t.Cleanup(func() { shard.mu.Lock(); delete(shard.expires, key); shard.mu.Unlock() })
	const raw = `{"client_metadata":{"session_id":"dialog","thread_id":"child","x-codex-turn-metadata":"{\"session_id\":\"dialog\",\"thread_id\":\"child\",\"parent_thread_id\":\"thread-A\"}"}}`
	if candidate, _ := prepare(raw); candidate.thread != nil {
		t.Fatal("an unsent parent was accepted")
	}
	commitTestThread(t, root, doc.Bytes())
	if child, _ := prepare(raw); child.thread == nil {
		t.Fatal("sent parent not observed")
	} else if next := CodexIdentity(child.DuplexContext(child.Context(t.Context()))); next.thread != nil || child.thread == nil {
		t.Fatal("control frames inherited the first turn's relation or mutated its snapshot")
	}
	shard.mu.Lock()
	shard.expires[key] = time.Unix(1, 0)
	shard.mu.Unlock()
	// An old successful attempt cannot renew its marker, even if its
	// completion callback is delivered a second time after expiry.
	commitTestThread(t, root, doc.Bytes())
	if expired, _ := prepare(raw); expired.thread != nil {
		t.Fatal("an expired marker was accepted before the next sweep")
	}
}

func TestCodexIdentityThreadEvidence(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: uuid.NewString()}}
	prepare := func(raw string) (*CodexIdentitySnapshot, *ojson.Doc) {
		t.Helper()
		req := coreexecutor.Request{Payload: []byte(raw)}
		ctx, err := WithCodexIdentity(t.Context(), cfg, identityTestAuth(), false, &req, &opts, false)
		if err != nil {
			t.Fatal(err)
		}
		s := CodexIdentity(ctx)
		d := ojson.NewDoc(req.Payload)
		if err = s.ProjectBody(d); err != nil {
			t.Fatal(err)
		}
		return s, d
	}
	const path = "client_metadata.x-codex-turn-metadata"
	const root = `{"client_metadata":{"session_id":"s","thread_id":"p","x-codex-turn-metadata":"{\"session_id\":\"s\",\"thread_id\":\"p\"}"}}`
	const body = `{"client_metadata":{"session_id":"s","thread_id":"c","x-codex-turn-metadata":"{\"session_id\":\"s\",\"thread_id\":\"c\",\"parent_thread_id\":\"p\",\"forked_from_thread_id\":\"p\"}"},"parent_thread_\u0069d":"p","extra_body":{"parentThreadId":" p "},"metadata":{"forked_from_thread_id":"p"}}`
	a, doc := prepare(root)
	commitTestThread(t, a, doc.Bytes())
	for _, invalid := range []string{`null`, `""`, `false`, `["p"]`, `"q"`} {
		d := ojson.NewDocString(body)
		if err := d.SetRaw("metadata.forked_from_thread_id", invalid); err != nil {
			t.Fatal(err)
		}
		if got, _ := prepare(d.String()); got.thread != nil {
			t.Errorf("conflicting extra %s accepted", invalid)
		}
	}
	d := ojson.NewDocString(root)
	if err := d.Set("parentThreadID", "p"); err != nil {
		t.Fatal(err)
	}
	if got, _ := prepare(d.String()); got.thread != nil {
		t.Error("an extra reference alone established a thread")
	}
	for _, change := range []string{"remove", "wrong", "invalid-type", "keep"} {
		s, final := prepare(body)
		if s.thread == nil {
			t.Fatal("consistent extra carriers not accepted")
		}
		turn := ojson.NewDocString(final.Get(path).String())
		var err error
		switch change {
		case "remove":
			err = turn.Delete("forked_from_thread_id")
		case "wrong":
			err = turn.Set("forked_from_thread_id", "p")
		case "invalid-type":
			err = turn.Set("parent_thread_id", 42)
		}
		if err != nil || final.Set(path, turn.String()) != nil {
			t.Fatal("cannot create final turn")
		}
		commitTestThread(t, s, final.Bytes())
		if got := !codexThreads.expiry(s.thread.marker).IsZero(); got != (change == "keep") {
			t.Errorf("unexpected observation after %s", change)
		}
	}
}

func TestCodexIdentityReferenceCacheSharedReadLifecycle(t *testing.T) {
	key := "reference-test:" + t.Name()
	t.Cleanup(func() {
		codexCacheMu.Lock()
		delete(codexCacheMap, key)
		codexCacheMu.Unlock()
	})
	at := time.Unix(4102444800, 0)
	now := func() time.Time { return at }
	var count atomic.Int32
	mint := func() (string, error) { return fmt.Sprint(count.Add(1)), nil }
	concurrent := func(want string) {
		t.Helper()
		const workers = 64
		start := make(chan struct{})
		var ready, done sync.WaitGroup
		ready.Add(workers)
		done.Add(workers)
		for range workers {
			go func() {
				defer done.Done()
				ready.Done()
				<-start
				id, err := codexReferenceCacheGetOrCreate(key, now, mint)
				if err != nil || id != want {
					t.Errorf("concurrent cache id=%q error=%v, want %q", id, err, want)
				}
			}()
		}
		ready.Wait()
		close(start)
		done.Wait()
	}
	concurrent("1")
	at = at.Add(59 * time.Minute)
	concurrent("1")
	at = at.Add(time.Minute)
	concurrent("1")
	if count.Load() != 1 {
		t.Fatal("hits or the exact expiration boundary minted a replacement")
	}
	at = at.Add(time.Nanosecond)
	concurrent("2")
	if count.Load() != 2 {
		t.Fatal("concurrent expiry must publish exactly one replacement")
	}
	codexCacheMu.Lock()
	codexCacheMap[key] = CodexCache{ID: "expired", Expire: time.Unix(1, 0)}
	codexCacheMu.Unlock()
	var sweep codexCacheSweep
	sweep.purge(time.Unix(2, 0))
	codexCacheMu.RLock()
	_, remains := codexCacheMap[key]
	codexCacheMu.RUnlock()
	if remains {
		t.Fatal("cleanup retained an expired entry")
	}
}

func TestCodexIdentityReferenceCacheFailedReplacement(t *testing.T) {
	key := "reference-test:" + t.Name()
	t.Cleanup(func() {
		codexCacheMu.Lock()
		delete(codexCacheMap, key)
		codexCacheMu.Unlock()
	})
	at := time.Unix(4102444800, 0)
	now := func() time.Time { return at }
	if id, err := codexReferenceCacheGetOrCreate(key, now, func() (string, error) { return "old", nil }); err != nil || id != "old" {
		t.Fatalf("initial cache id=%q error=%v", id, err)
	}
	at = at.Add(time.Hour + time.Nanosecond)
	failure := errors.New("entropy unavailable")
	if id, err := codexReferenceCacheGetOrCreate(key, now, func() (string, error) { return "partial", failure }); id != "" || !errors.Is(err, failure) {
		t.Fatalf("failed replacement id=%q error=%v", id, err)
	}
	codexCacheMu.RLock()
	cached := codexCacheMap[key]
	codexCacheMu.RUnlock()
	if cached.ID != "old" || !cached.Expire.Before(at) {
		t.Fatal("failed replacement published a partial ID or renewed the expired entry")
	}
	if id, err := codexReferenceCacheGetOrCreate(key, now, func() (string, error) { return "recovered", nil }); err != nil || id != "recovered" {
		t.Fatalf("recovered replacement id=%q error=%v", id, err)
	}
}

func TestCodexIdentityReferenceCacheSeeds(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		headers          http.Header
		metadata         map[string]any
	}{
		{name: "header precedence", body: `{"session_id":"body"}`, headers: http.Header{"Session-Id": {" client "}, "Session_id": {"other"}}, metadata: map[string]any{coreexecutor.ExecutionSessionMetadataKey: "execution"}, want: "header:session-id:client"},
		{name: "execution precedence", body: `{"session_id":"body"}`, metadata: map[string]any{coreexecutor.ExecutionSessionMetadataKey: "execution"}, want: "execution:execution"},
		{name: "metadata before explicit cache", body: `{"metadata":{"session_id":"session"},"prompt_cache_key":"cache"}`, want: "metadata.session_id:session"},
		{name: "explicit cache fallback", body: `{"prompt_cache_key":"cache"}`, want: "prompt_cache_key:cache"},
		{name: "first input", body: `{"input":"hello"}`, want: "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{name: "growing history", body: `{"input":[{"role":"user","content":"hello"},{"role":"assistant","content":"later"}]}`, want: "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{name: "system before user", body: `{"input":[{"role":"system","content":"hello"},{"role":"user","content":"different"}]}`, want: "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{name: "cached prefix", body: `{"system":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"different"}]}`, want: "cache_control:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{name: "image only", body: `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`},
		{name: "first empty string", body: `{"input":["",{"role":"user","content":"hello"}]}`},
		{name: "empty string blocks messages", body: `{"input":"","messages":[{"role":"user","content":"hello"}]}`},
		{name: "no fallback from empty first user", body: `{"messages":[{"role":"user","content":""},{"role":"user","content":"hello"}]}`},
		{name: "numeric session", body: `{"session_id":42}`, want: "session_id:42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexReferenceCacheSeed(tc.headers, tc.metadata, ojson.Parse(tc.body)); got != tc.want {
				t.Fatalf("seed = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCodexIdentityChatCacheVectors(t *testing.T) {
	const plainPayload = `{"messages":[{"role":"user","content":"hello"}]}`
	for _, tc := range []struct {
		name, account, user, model, caller, payload, execution, tenant string
		headers                                                        http.Header
		want                                                           string
	}{
		{name: "plain_hello", want: "2eeebb4c-afe6-48be-bdfe-ba520cb3f6a5"},
		{name: "other_caller", caller: "caller-b", want: "373a5f1f-2185-4467-aa56-290fd78ded1e"},
		{name: "missing_caller", want: "dd68b64c-82e8-4e71-b806-021d5d2ad644"},
		{name: "other_account", account: "account-B", want: "d8728761-6667-46ce-b54c-d889495d3325"},
		{name: "other_user", user: "user-B", want: "155735ca-ed50-4763-bc9b-0cfc485fb94e"},
		{name: "other_model", model: "gpt-5.2-codex", want: "ccc62746-faf2-4e6e-8b45-174e8a27c5ac"},

		{name: "reference_other_tenant", tenant: "11111111-1111-1111-1111-111111111111", want: "2eeebb4c-afe6-48be-bdfe-ba520cb3f6a5"},
		{name: "explicit_cache", payload: `{"prompt_cache_key":"cache-a","messages":[{"role":"user","content":"hello"}]}`, want: "7696e8e1-9147-43ae-870f-6d8590f8d5a5"},
		{name: "metadata_session_wins_cache", payload: `{"prompt_cache_key":"cache-a","metadata":{"session_id":"session-a"},"messages":[{"role":"user","content":"hello"}]}`, want: "8e616f64-8a76-4248-820c-6013d6438c38"},
		{name: "hyphen_header", headers: http.Header{"Session-Id": {"session-a"}}, want: "0511f81a-c4e5-4eac-b8b2-f38df94efd5b"},
		{name: "underscore_header", headers: http.Header{"Session_id": {"session-a"}}, want: "01cbd84f-3ec5-4ced-a972-aacf1727718b"},
		{name: "execution", execution: "socket-a", want: "2898fef3-81c6-4b91-9bd9-e6ca6e995837"},
		{name: "chinese", payload: `{"messages":[{"role":"user","content":"你好"}]}`, want: "36dee5ae-467e-4bfa-8099-ea4b023cb30a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := identityTestAuth()
			if tc.account != "" {
				auth.Metadata["account_id"] = tc.account
			}
			if tc.user != "" {
				auth.Metadata["chatgpt_user_id"] = tc.user
			}
			caller := tc.caller
			if caller == "" && tc.name != "missing_caller" {
				caller = "caller-a"
			}
			model := tc.model
			if model == "" {
				model = "gpt-5.2"
			}
			payload := tc.payload
			if payload == "" {
				payload = plainPayload
			}
			metadata := map[string]any{}
			if tc.execution != "" {
				metadata[coreexecutor.ExecutionSessionMetadataKey] = tc.execution
			}
			if tc.tenant != "" {
				metadata["tenant_id"] = tc.tenant
			}

			s := newCodexIdentity(nil, auth, coreexecutor.Options{}, false)
			ctx := coreusage.WithAPIKey(t.Context(), caller)
			req := coreexecutor.Request{Model: model, Payload: []byte(payload)}
			got, err := s.ReferenceCacheID(ctx, sdktranslator.FormatOpenAI, req, tc.headers, metadata)
			if err != nil || got != tc.want {
				t.Fatalf("cache mismatch: %v", err)
			}
			s.websocket = true
			if got, err = s.ReferenceCacheID(ctx, sdktranslator.FormatOpenAI, req, tc.headers, metadata); err != nil || got != "" {
				t.Fatalf("WS chat cache: %v", err)
			}
		})
	}
}

func TestCodexIdentityReferenceCachePresenceAndRelations(t *testing.T) {
	snapshot := newCodexIdentity(nil, identityTestAuth(), coreexecutor.Options{}, false)
	cache := func(format sdktranslator.Format, body string, headers http.Header, metadata map[string]any) string {
		t.Helper()
		id, err := snapshot.ReferenceCacheID(t.Context(), format, coreexecutor.Request{Model: t.Name(), Payload: []byte(body)}, headers, metadata)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, body := range []string{`{}`, `{"prompt_cache_key":null}`, `{"prompt_cache_key":""}`, `{"prompt_cache_key":"  ","input":"hello"}`} {
		if id := cache(sdktranslator.FormatOpenAIResponse, body, nil, nil); id != "" {
			t.Errorf("empty/absent seed %s unexpectedly generated %s", body, id)
		}
	}
	first := cache(sdktranslator.FormatOpenAIResponse, `{"input":"hello"}`, nil, nil)
	parsed, err := uuid.Parse(first)
	if err != nil || parsed.Version() != 7 {
		t.Fatalf("normal synthetic Responses cache must be UUIDv7: %q", first)
	}
	if second := cache(sdktranslator.FormatOpenAIResponse, `{"input":[{"role":"user","content":"hello"},{"role":"assistant","content":"next"}]}`, nil, nil); second != first {
		t.Fatal("same reference conversation seed must share the cache")
	}
	if other := cache(sdktranslator.FormatOpenAIResponse, `{"input":"different"}`, nil, nil); other == first {
		t.Fatal("different reference seed must be separate")
	}
	if got := cache(sdktranslator.FormatOpenAIResponse, `{"prompt_cache_key":"explicit-cache"}`, nil, nil); got != "explicit-cache-d5b292b021598170" {
		t.Fatal("explicit cache does not match the independent reference vector")
	}
	if got := cache(sdktranslator.FormatClaude, `{"messages":[{"role":"user","content":"hello"}]}`, http.Header{"X-Claude-Code-Session-Id": {"session"}}, nil); got != "" {
		t.Fatal("Claude without metadata.user_id must not use main-project fallback")
	}
	claude := cache(sdktranslator.FormatClaude, `{"metadata":{"user_id":""}}`, nil, nil)
	if parsed, err = uuid.Parse(claude); err != nil || parsed.Version() != 4 {
		t.Fatalf("present empty Claude user_id must mint a UUIDv4: %q", claude)
	}
	if got := cache(sdktranslator.FormatClaude, `{"metadata":{"user_id":null}}`, http.Header{"X-Claude-Code-Agent-Id": {"child"}}, nil); got != claude {
		t.Fatal("Claude cache uses complete user_id string, not the main agent scope")
	}
	var disabled *CodexIdentitySnapshot
	if id, err := disabled.ReferenceCacheID(t.Context(), sdktranslator.FormatOpenAIResponse, coreexecutor.Request{Payload: []byte(`{"input":"hello"}`)}, nil, nil); id != "" || err != nil {
		t.Fatal("off snapshot must not create an identity")
	}
}

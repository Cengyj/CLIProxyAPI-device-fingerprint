package helps

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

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

func TestCodexIdentityReferenceCacheAtomicTTLAndFailure(t *testing.T) {
	key := "reference-test:" + t.Name()
	at := time.Unix(1700000000, 0)
	clock := func() time.Time { return at }
	var count atomic.Int32
	mint := func() (string, error) {
		count.Add(1)
		return uuid.NewString(), nil
	}
	var wg sync.WaitGroup
	ids := make(chan string, 100)
	for i := 0; i < cap(ids); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := codexReferenceCacheGetOrCreate(key, clock, mint)
			if err != nil {
				t.Error(err)
			}
			ids <- id
		}()
	}
	wg.Wait()
	close(ids)
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if id == "" || id != first {
			t.Fatal("concurrent cache miss minted multiple identifiers")
		}
	}
	at = at.Add(59 * time.Minute)
	if id, _ := codexReferenceCacheGetOrCreate(key, clock, mint); id != first {
		t.Fatal("cache changed before TTL")
	}
	at = at.Add(2 * time.Minute)
	if id, _ := codexReferenceCacheGetOrCreate(key, clock, mint); id == first || count.Load() != 2 {
		t.Fatal("cache hit incorrectly renewed the absolute TTL")
	}
	failure := errors.New("entropy unavailable")
	badKey := key + ":failure"
	if id, err := codexReferenceCacheGetOrCreate(badKey, clock, func() (string, error) { return "", failure }); id != "" || !errors.Is(err, failure) {
		t.Fatal("random failure must return an explicit error")
	}
	if id, err := codexReferenceCacheGetOrCreate(badKey, clock, mint); err != nil || id == "" {
		t.Fatal("failed mint must not poison the next attempt")
	}
	codexCacheMu.Lock()
	delete(codexCacheMap, key)
	delete(codexCacheMap, badKey)
	codexCacheMu.Unlock()
}

func TestCodexIdentityReferenceCachePresenceAndRelations(t *testing.T) {
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	cache := func(format sdktranslator.Format, body string, headers http.Header, metadata map[string]any) string {
		t.Helper()
		id, err := snapshot.ReferenceCacheID(context.Background(), format, coreexecutor.Request{Model: t.Name(), Payload: []byte(body)}, headers, metadata, false)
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
	if id, err := disabled.ReferenceCacheID(context.Background(), sdktranslator.FormatOpenAIResponse, coreexecutor.Request{Payload: []byte(`{"input":"hello"}`)}, nil, nil, false); id != "" || err != nil {
		t.Fatal("off snapshot must not create an identity")
	}
}

// The reader fails one complete UUID attempt, then supplies the fallback bytes.
type codexCacheFallbackReader struct{ failed bool }

func (r *codexCacheFallbackReader) Read(p []byte) (int, error) {
	if !r.failed {
		r.failed = true
		return 0, io.ErrUnexpectedEOF
	}
	return bytes.NewReader(make([]byte, len(p))).Read(p)
}
func TestCodexIdentityReferenceCacheEntropyFailure(t *testing.T) {
	id, fallback, err := codexReferenceRandomCacheID(7, &codexCacheFallbackReader{})
	parsed, parseErr := uuid.Parse(id)
	if err != nil || parseErr != nil || !fallback || parsed.Version() != 4 {
		t.Fatalf("v7 failure must explicitly fall back to v4: id=%q fallback=%v err=%v", id, fallback, err)
	}
	for _, version := range []int{4, 7} {
		id, _, err = codexReferenceRandomCacheID(version, bytes.NewReader(nil))
		if err == nil || id != "" {
			t.Fatal("total entropy failure must return error without panic or cached ID")
		}
	}
}

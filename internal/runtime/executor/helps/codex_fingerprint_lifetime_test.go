package helps

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexFingerprintCacheIntention(t *testing.T) {
	for _, path := range []CodexCachePath{CodexCacheHTTP, CodexCacheWebsocket} {
		for _, raw := range []string{`null`, `false`, `""`, `" "`, `9007199254740993`, `["K"]`, `{"key":"K"}`, `" K "`} {
			ctx := WithCodexFingerprintSnapshot(t.Context(), namespaceFixture(t, "session", "a", "", "c", namespaceFixtureSeed, CodexFingerprintInput{}))
			req := core.Request{Payload: []byte(`{"prompt_cache_key":` + raw + `}`), Metadata: map[string]any{core.ExecutionSessionMetadataKey: "P"}}
			doc := ojson.NewDocString(`{"prompt_cache_key":"translator"}`)
			cache, err := PrepareCodexPromptCache(ctx, path, sdktranslator.FormatOpenAIResponse, req, nil, doc)
			if err != nil || cache.Automatic || !cache.Enabled || doc.Get("prompt_cache_key").Raw != raw {
				t.Errorf("path %d raw %s: lost explicit type or origin: %v", path, raw, err)
			}
			// The doc may borrow its immutable input up to the payload barrier.
			wire := doc.Bytes()
			clear(req.Payload)
			if cache.ID != fingerprintString(ojson.Parse(raw)) || ojson.GetBytesNoCopy(wire, "prompt_cache_key").Raw != raw {
				t.Errorf("path %d raw %s: borrowed cache survived request", path, raw)
			}
		}
	}
}

func TestCodexFingerprintPublishedSnapshot(t *testing.T) {
	auth := fingerprintFixtureAuth("device")
	auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = CodexFingerprintIdentityProfile
	ctx := core.WithCodexFingerprintOperation(t.Context(), &core.CodexFingerprintOperation{})
	opts := core.Options{Headers: http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}}
	req := core.Request{Payload: []byte(`{"client_metadata":{"session_id":"C","thread_id":"T1"}}`)}
	ctx, err := PrepareCodexFingerprint(ctx, nil, auth, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	want := *CodexFingerprintFromContext(ctx)
	if want.Source.ChildThread != "T1" {
		t.Fatal("missing child")
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 8 {
				detached := CodexFingerprintFromContext(ctx)
				detached.Source.Thread = "changed"
				doc := ojson.NewDoc(req.Payload)
				if err := ApplyCodexFingerprintBody(ctx, doc, true, false); err != nil || doc.Get("client_metadata.thread_id").Str != want.namespaceValue("thread", "T1") {
					t.Error("mutated child projection", err)
					return
				}
				retry, err := PrepareCodexFingerprint(ctx, nil, auth, req, opts)
				if err != nil || *CodexFingerprintFromContext(retry) != want {
					t.Error("shared operation changed", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// Retain the published connection snapshots after cancellation, excluding
// the inbound request, to catch a small borrowed field pinning the full body.
func TestCodexFingerprintRetainedSources(t *testing.T) {
	if testing.Short() {
		t.Skip("retention probe")
	}
	auth := fingerprintFixtureAuth("session")
	auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = CodexFingerprintIdentityProfile
	snapshots := make([]*CodexFingerprintSnapshot, 0, 64)
	var start, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&start)
	for range cap(snapshots) {
		ctx, cancel := context.WithCancel(t.Context())
		ctx = core.WithCodexFingerprintOperation(ctx, &core.CodexFingerprintOperation{})
		req := core.Request{Payload: []byte(`{"input":"` + strings.Repeat("x", 512<<10) + `","client_metadata":{"session_id":"C","thread_id":"T1","window_id":"W","turn_id":"U","client_request_id":"R"}}`)}
		opts := core.Options{Headers: http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}}
		prepared, err := PrepareCodexFingerprint(ctx, nil, auth, req, opts)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		retry, err := PrepareCodexFingerprint(prepared, nil, auth, req, opts)
		cancel()
		if err != nil || fingerprintView(retry).Turn != fingerprintView(prepared).Turn {
			t.Fatal("retry drift", err)
		}
		snapshots = append(snapshots, CodexFingerprintFromContext(retry))
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(snapshots)
	delta := int64(after.HeapAlloc) - int64(start.HeapAlloc)
	t.Logf("64 live snapshots, 32 MiB input, GC heap delta %d bytes", delta)
	if delta > 16<<20 {
		t.Fatal("retained at least half the input corpus")
	}
}

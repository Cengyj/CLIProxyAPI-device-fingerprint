package helps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// These candidates measure key construction independently of minting, locking
// and seed selection. Both preserve the existing byte-counted cache namespace.
func codexCacheCostFormattedKey(scope, model, seed string) string {
	return fmt.Sprintf("identity-reference:%d:%s%d:%s%d:%s", len(scope), scope, len(model), model, len(seed), seed)
}

func codexCacheCostConcatenatedKey(scope, model, seed string) string {
	return "identity-reference:" + strconv.Itoa(len(scope)) + ":" + scope +
		strconv.Itoa(len(model)) + ":" + model + strconv.Itoa(len(seed)) + ":" + seed
}

func TestCodexReferenceCacheKeyEncoding(t *testing.T) {
	for _, tc := range []struct {
		scope, model, seed, want string
	}{
		{want: "identity-reference:0:0:0:"},
		{scope: "a", model: "b", seed: "c", want: "identity-reference:1:a1:b1:c"},
		{scope: "账号", model: "模", seed: "λ:\x00", want: "identity-reference:6:账号3:模4:λ:\x00"},
		{scope: "a:b", model: "gpt-5.2", seed: "codex-X", want: "identity-reference:3:a:b7:gpt-5.27:codex-X"},
		{scope: "a:b", model: "gpt-5.2-codex", seed: "X", want: "identity-reference:3:a:b13:gpt-5.2-codex1:X"},
		{scope: strings.Repeat("a", 100), model: " m ", seed: " s ", want: "identity-reference:100:" + strings.Repeat("a", 100) + "3: m 3: s "},
	} {
		if got := codexCacheCostFormattedKey(tc.scope, tc.model, tc.seed); got != tc.want {
			t.Fatalf("formatted key=%q, want %q", got, tc.want)
		}
		if got := codexReferenceCacheKey(tc.scope, tc.model, tc.seed); got != tc.want {
			t.Fatalf("cache key=%q, want %q", got, tc.want)
		}
	}
}

var codexCacheCostKeySink string

func BenchmarkCodexCacheKeyCost(b *testing.B) {
	for _, shape := range []struct {
		name, scope, model, seed string
	}{
		{"Typical", "account:authsub_0123456789abcdef:authsub_0123456789abcdef", "gpt-5.2", "header:session-id:conversation-a"},
		{"Long", "account:authsub_0123456789abcdef:authsub_0123456789abcdef", strings.Repeat("model", 24), strings.Repeat("会话", 128)},
	} {
		for _, candidate := range []struct {
			name string
			key  func(string, string, string) string
		}{
			{"Formatted", codexCacheCostFormattedKey},
			{"Concatenated", codexCacheCostConcatenatedKey},
		} {
			b.Run(shape.name+"/"+candidate.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					codexCacheCostKeySink = candidate.key(shape.scope, shape.model, shape.seed)
				}
			})
		}
	}
}

func codexCacheCostSnapshot(b *testing.B) *CodexIdentitySnapshot {
	b.Helper()
	// Cache benchmarks deliberately exclude snapshot/JWT construction. The
	// synthetic scope is unique per case, so cleanup cannot remove other data.
	digest := sha256.Sum256([]byte(b.Name()))
	snapshot := &CodexIdentitySnapshot{referenceProjection: true, referenceScope: "cache-cost:" + hex.EncodeToString(digest[:23])}
	b.Cleanup(func() { codexCacheCostDeleteScope(snapshot.referenceScope) })
	return snapshot
}

func codexCacheCostDeleteScope(scope string) {
	prefix := "identity-reference:" + strconv.Itoa(len(scope)) + ":" + scope
	codexCacheMu.Lock()
	defer codexCacheMu.Unlock()
	for key := range codexCacheMap {
		if strings.HasPrefix(key, prefix) {
			delete(codexCacheMap, key)
		}
	}
}

func BenchmarkCodexReferenceCacheCost(b *testing.B) {
	ctx := context.Background()
	request := coreexecutor.Request{Model: "gpt-5.2", Payload: []byte(`{"input":"hello"}`)}
	b.Run("Off", func(b *testing.B) {
		var snapshot *CodexIdentitySnapshot
		b.ReportAllocs()
		for b.Loop() {
			if value, err := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAIResponse, request, nil, nil, false); value != "" || err != nil {
				b.Fatal("off created a cache identity")
			}
		}
	})
	for _, from := range []sdktranslator.Format{sdktranslator.FormatOpenAIResponse, sdktranslator.FormatClaude} {
		b.Run("SerialHot/"+string(from), func(b *testing.B) {
			snapshot := codexCacheCostSnapshot(b)
			req := request
			if from == sdktranslator.FormatClaude {
				req.Payload = []byte(`{"metadata":{"user_id":"cache-cost-user"},"messages":[{"role":"user","content":"hello"}]}`)
			}
			want, err := snapshot.ReferenceCacheID(ctx, from, req, nil, nil, false)
			if err != nil || want == "" {
				b.Fatalf("seed cache: %v", err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got, err := snapshot.ReferenceCacheID(ctx, from, req, nil, nil, false); err != nil || got != want {
					b.Fatalf("cache identity changed: %v", err)
				}
			}
		})
	}
	b.Run("LongHistoryWithoutHeader", func(b *testing.B) {
		snapshot := codexCacheCostSnapshot(b)
		req := request
		// Absence of session/cache metadata forces the original-body seed
		// traversal. The first user stays fixed while later history grows.
		req.Payload = []byte(`{"input":[{"role":"user","content":"hello"}` +
			strings.Repeat(`,{"role":"assistant","content":"a prior answer with ordinary content"},{"role":"user","content":"a follow-up question with ordinary content"}`, 128) + `]}`)
		want, err := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAIResponse, req, nil, nil, false)
		if err != nil || want == "" {
			b.Fatalf("seed cache: %v", err)
		}
		b.ReportAllocs()
		b.SetBytes(int64(len(req.Payload)))
		for b.Loop() {
			if got, err := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAIResponse, req, nil, nil, false); err != nil || got != want {
				b.Fatalf("cache identity changed: %v", err)
			}
		}
	})
	for _, mode := range []string{"SameHot", "DistinctHot", "Mixed95Hit"} {
		b.Run("Parallel/"+mode, func(b *testing.B) {
			snapshot := codexCacheCostSnapshot(b)
			const cardinality = 1024
			requests := make([]coreexecutor.Request, cardinality)
			ids := make([]string, cardinality)
			for i := range requests {
				requests[i] = request
				requests[i].Model += "-" + strconv.Itoa(i)
				var err error
				ids[i], err = snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAIResponse, requests[i], nil, nil, false)
				if err != nil || ids[i] == "" {
					b.Fatalf("seed cache: %v", err)
				}
			}
			var workers atomic.Uint64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				worker := workers.Add(1)
				local := uint64(0)
				for pb.Next() {
					local++
					index := int((local + worker) % cardinality)
					if mode == "SameHot" {
						index = 0
					}
					req, want := requests[index], ids[index]
					if mode == "Mixed95Hit" && local%20 == 0 {
						// Include novel model-name generation in the measured 5%
						// write path. This is not a pure cache-lock benchmark.
						req.Model = "cold-" + strconv.FormatUint(worker, 10) + "-" + strconv.FormatUint(local, 10)
						want = ""
					}
					got, err := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAIResponse, req, nil, nil, false)
					if err != nil || got == "" || (want != "" && got != want) {
						b.Errorf("cache result invalid: %v", err)
						return
					}
				}
			})
		})
	}
	b.Run("ColdBatch4096ReuseCapacity", func(b *testing.B) {
		snapshot := codexCacheCostSnapshot(b)
		const cardinality = 4096
		requests := make([]coreexecutor.Request, cardinality)
		for i := range requests {
			requests[i] = request
			requests[i].Model += "-" + strconv.Itoa(i)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if i%cardinality == 0 {
				b.StopTimer()
				codexCacheCostDeleteScope(snapshot.referenceScope)
				b.StartTimer()
			}
			if got, err := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAIResponse, requests[i%cardinality], nil, nil, false); err != nil || got == "" {
				b.Fatalf("cache miss failed: %v", err)
			}
		}
	})
	b.Run("ExpiredReplacement", func(b *testing.B) {
		key := "cache-cost-expiry:" + b.Name()
		b.Cleanup(func() {
			codexCacheMu.Lock()
			delete(codexCacheMap, key)
			codexCacheMu.Unlock()
		})
		at := time.Unix(4102444800, 0)
		now := func() time.Time { return at }
		mint := func() (string, error) { return codexCacheCostMint() }
		b.ReportAllocs()
		for b.Loop() {
			at = at.Add(time.Hour + time.Nanosecond)
			if got, err := codexReferenceCacheGetOrCreate(key, now, mint); err != nil || got == "" {
				b.Fatalf("cache replacement failed: %v", err)
			}
		}
	})
}

func codexCacheCostMint() (string, error) {
	// A fresh allocation approximates stored UUID ownership without measuring
	// process entropy contention in the isolated expiry/lock benchmark.
	return strings.Clone("019b5bd5-0000-7000-8000-0123456789ab"), nil
}

// Keep the cache seed header case visible to targeted profiles without adding
// header creation to the full hot-lookup benchmarks above.
func BenchmarkCodexReferenceCacheHeaderSeedCost(b *testing.B) {
	snapshot := codexCacheCostSnapshot(b)
	req := coreexecutor.Request{Model: "gpt-5.2", Payload: []byte(`{"input":"hello"}`)}
	headers := http.Header{"Session-Id": {"cache-cost-header"}}
	want, err := snapshot.ReferenceCacheID(context.Background(), sdktranslator.FormatOpenAIResponse, req, headers, nil, false)
	if err != nil || want == "" {
		b.Fatalf("seed cache: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if got, err := snapshot.ReferenceCacheID(context.Background(), sdktranslator.FormatOpenAIResponse, req, headers, nil, false); err != nil || got != want {
			b.Fatalf("cache identity changed: %v", err)
		}
	}
}

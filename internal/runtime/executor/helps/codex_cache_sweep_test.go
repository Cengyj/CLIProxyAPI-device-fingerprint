package helps

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func isolateCodexCache(t *testing.T) {
	t.Helper()
	codexCacheMu.Lock()
	original := codexCacheMap
	codexCacheMap = make(map[string]CodexCache)
	codexCacheMu.Unlock()
	t.Cleanup(func() {
		codexCacheMu.Lock()
		codexCacheMap = original
		codexCacheMu.Unlock()
	})
}

func TestCodexIdentityCacheSweepReclaimsCapacity(t *testing.T) {
	for _, keep := range []int{0, 128} {
		t.Run(fmt.Sprint(keep), func(t *testing.T) {
			isolateCodexCache(t)
			want := make(map[string]CodexCache)
			codexCacheMu.Lock()
			for i := range 2048 {
				key := fmt.Sprintf("identity-reference:%d", i)
				if i%8 == 0 {
					key = CodexPromptCacheKey("model", key)
				}
				v := CodexCache{ID: fmt.Sprint(i), Expire: time.Unix(1, 0)}
				if i < keep {
					v.Expire = time.Unix(4102444800, int64(i))
					want[key] = v
				}
				codexCacheMap[key] = v
			}
			old := codexCacheMap
			codexCacheMu.Unlock()
			var sweep codexCacheSweep
			sweep.purge(time.Unix(2, 0))
			codexCacheMu.Lock()
			defer codexCacheMu.Unlock()
			if codexCacheMap == nil || !maps.Equal(codexCacheMap, want) {
				t.Fatal("lost live values, deadlines or writable map")
			}
			if reflect.ValueOf(old).Pointer() == reflect.ValueOf(codexCacheMap).Pointer() {
				t.Fatal("kept the peak map after the burst expired")
			}
		})
	}
}

func TestCodexIdentityCacheSweepStaggeredExpiry(t *testing.T) {
	isolateCodexCache(t)
	at := time.Unix(4102444800, 0)
	var sweep codexCacheSweep
	fill := func(first, end int, expire time.Time) {
		t.Helper()
		codexCacheMu.Lock()
		defer codexCacheMu.Unlock()
		for i := first; i < end; i++ {
			key := fmt.Sprintf("identity-reference:%d", i)
			codexCacheMap[key] = CodexCache{ID: key, Expire: expire}
		}
	}
	check := func(now time.Time, live int, replaced bool) {
		t.Helper()
		codexCacheMu.RLock()
		old := codexCacheMap
		codexCacheMu.RUnlock()
		sweep.purge(now)
		codexCacheMu.RLock()
		defer codexCacheMu.RUnlock()
		if len(codexCacheMap) != live || codexCacheMap == nil {
			t.Fatalf("remaining entries = %d, want %d in a writable map", len(codexCacheMap), live)
		}
		if changed := reflect.ValueOf(old).Pointer() != reflect.ValueOf(codexCacheMap).Pointer(); changed != replaced {
			t.Fatalf("map rebuilt = %t, want %t at %d entries", changed, replaced, live)
		}
	}
	fill(0, 128, at.Add(4*time.Second))
	fill(128, 256, at.Add(3*time.Second))
	fill(256, 512, at.Add(2*time.Second))
	fill(512, 1024, at.Add(time.Second))
	fill(1024, 2048, at)
	check(at, 2048, false)
	check(at.Add(time.Second), 1024, false)
	check(at.Add(2*time.Second), 512, false)
	check(at.Add(3*time.Second), 256, false)
	check(at.Add(4*time.Second), 128, true)
	first := "identity-reference:0"
	codexCacheMu.RLock()
	v := codexCacheMap[first]
	codexCacheMu.RUnlock()
	if v.ID != first || v.Expire != at.Add(4*time.Second) {
		t.Fatalf("survivor changed: %+v", v)
	}
	check(at.Add(4*time.Second+time.Nanosecond), 0, true)
	check(at.Add(5*time.Second), 0, false)
	// The previous peak must not affect a new small burst.
	fill(0, 1, at.Add(6*time.Second))
	check(at.Add(6*time.Second), 1, false)
}

func TestCodexIdentityCacheSweepSparseRecovery(t *testing.T) {
	isolateCodexCache(t)
	at := time.Unix(4102444800, 0)
	var sweep codexCacheSweep
	codexCacheMu.Lock()
	for i := range 1024 {
		expire := at.Add(-time.Nanosecond)
		if i < 128 {
			expire = at.Add(time.Hour)
		}
		key := fmt.Sprint(i)
		codexCacheMap[key] = CodexCache{ID: key, Expire: expire}
	}
	original := codexCacheMap
	codexCacheMu.Unlock()
	check := func(now time.Time, replaced bool) {
		t.Helper()
		sweep.purge(now)
		codexCacheMu.RLock()
		defer codexCacheMu.RUnlock()
		if changed := reflect.ValueOf(original).Pointer() != reflect.ValueOf(codexCacheMap).Pointer(); changed != replaced {
			t.Fatalf("map rebuilt = %t, want %t at %d entries", changed, replaced, len(codexCacheMap))
		}
	}
	check(at, false)
	probe := CodexPromptCacheKey("other", "near-threshold")
	if err := SetCodexCacheRequired(context.Background(), probe, CodexCache{ID: "near", Expire: at.Add(time.Nanosecond)}); err != nil {
		t.Fatal(err)
	}
	check(at.Add(time.Nanosecond), false)
	check(at.Add(2*time.Nanosecond), false)
	check(at.Add(3*time.Nanosecond), true)
}

func TestCodexIdentityCacheSweepConcurrentWriters(t *testing.T) {
	isolateCodexCache(t)
	ctx := t.Context()
	at := time.Unix(4102444800, 0)
	hotKey := CodexPromptCacheKey("model", "existing")
	hot := CodexCache{ID: "old-hot", Expire: at}
	const expiredKey = "identity-reference:expired"
	codexCacheMu.Lock()
	for i := range 2048 {
		codexCacheMap[fmt.Sprint(i)] = CodexCache{ID: "stale", Expire: at.Add(-time.Nanosecond)}
	}
	codexCacheMap[hotKey] = hot
	codexCacheMap[expiredKey] = CodexCache{ID: "old-expired", Expire: at.Add(-time.Nanosecond)}
	codexCacheMu.Unlock()
	var minted atomic.Int32
	clock := func() time.Time { return at }
	mint := func() (string, error) {
		minted.Add(1)
		return "replacement", nil
	}
	var group sync.WaitGroup
	start := make(chan struct{})
	const workers = 48
	for i := range workers {
		group.Go(func() {
			<-start
			if got, ok, err := GetCodexCacheRequired(ctx, hotKey); !ok || err != nil || got != hot {
				t.Errorf("hot read changed during sweep: %v, %v, %v", got, ok, err)
			}
			if got, err := codexReferenceCacheGetOrCreate(expiredKey, clock, mint); err != nil || got != "replacement" {
				t.Errorf("expired cache = %q, %v", got, err)
			}
			key := CodexPromptCacheKey("model", fmt.Sprint(i))
			if !SetCodexCacheBestEffort(ctx, key, CodexCache{ID: key, Expire: at.Add(time.Minute)}) {
				t.Error("shared namespace write failed")
			}
		})
	}
	group.Go(func() {
		<-start
		var sweep codexCacheSweep
		sweep.purge(at)
	})
	close(start)
	group.Wait()
	codexCacheMu.RLock()
	defer codexCacheMu.RUnlock()
	if minted.Load() != 1 || len(codexCacheMap) != workers+2 || codexCacheMap[hotKey] != hot {
		t.Fatalf("unexpected values after cleanup, minted = %d, entries = %d", minted.Load(), len(codexCacheMap))
	}
	if got := codexCacheMap[expiredKey]; got.ID != "replacement" || got.Expire != at.Add(time.Hour) {
		t.Fatalf("replacement changed during cleanup: %+v", got)
	}
	for i := range workers {
		key := CodexPromptCacheKey("model", fmt.Sprint(i))
		if got := codexCacheMap[key]; got.ID != key || got.Expire != at.Add(time.Minute) {
			t.Fatalf("write %d lost during cleanup", i)
		}
	}
}

package helps

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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

package helps

import (
	"testing"
	"time"
)

func TestCodexIdentityCacheCommitTime(t *testing.T) {
	key := "identity-reference:" + t.Name()
	t.Cleanup(func() {
		codexCacheMu.Lock()
		delete(codexCacheMap, key)
		codexCacheMu.Unlock()
	})
	now := time.Unix(2000, 0)
	clock := func() time.Time { return now }
	calls := 0
	mint := func() (string, error) {
		calls++
		now = now.Add(5 * time.Second)
		return "fixture", nil
	}
	read := func(wantCalls int) {
		t.Helper()
		got, err := codexReferenceCacheGetOrCreate(key, clock, mint)
		if err != nil || got != "fixture" || calls != wantCalls {
			t.Fatalf("unexpected mint count %d, want %d", calls, wantCalls)
		}
	}
	read(1)
	commit := now
	now = commit.Add(time.Hour - time.Nanosecond)
	read(1)
	now = commit.Add(time.Hour)
	read(1)
	now = now.Add(time.Nanosecond)
	read(2)
	codexCacheMu.Lock()
	delete(codexCacheMap, key)
	codexCacheMu.Unlock()
	read(3)
}

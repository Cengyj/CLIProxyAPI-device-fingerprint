package helps

import (
	"testing"
	"time"
)

func BenchmarkCodexReferenceCacheParallelHit(b *testing.B) {
	const key = "identity-reference:benchmark-parallel-hit"
	at := time.Unix(1796170000, 0)
	now := func() time.Time { return at }
	mint := func() (string, error) { return "prepared-cache-id", nil }
	if _, err := codexReferenceCacheGetOrCreate(key, now, mint); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		codexCacheMu.Lock()
		delete(codexCacheMap, key)
		codexCacheMu.Unlock()
	})
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			value, err := codexReferenceCacheGetOrCreate(key, now, mint)
			if err != nil || value != "prepared-cache-id" {
				b.Error("prepared cache changed during parallel lookup")
				return
			}
		}
	})
}

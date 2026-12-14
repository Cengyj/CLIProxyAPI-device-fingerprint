package helps

import (
	"sync"
	"time"
)

// The implicit cache is read-mostly. A thread, by contrast, renews its
// lease on every successful send. Keep those writes off the cache lock.
type codexThreadStore []codexThreadShard
type codexThreadShard struct {
	mu          sync.RWMutex
	expires     map[[32]byte]time.Time
	peakAtSweep int
}

var codexThreads = make(codexThreadStore, 64)

func (s codexThreadStore) shard(key [32]byte) *codexThreadShard {
	return &s[int(key[0])%len(s)]
}

func (s codexThreadStore) expiry(key [32]byte) time.Time {
	b := s.shard(key)
	b.mu.RLock()
	expiry := b.expires[key]
	b.mu.RUnlock()
	return expiry
}

func (s codexThreadStore) observe(key [32]byte, parentExpiry, now time.Time) {
	if !parentExpiry.IsZero() && parentExpiry.Before(now) {
		return
	}
	b := s.shard(key)
	b.mu.Lock()
	if b.expires == nil {
		b.expires = make(map[[32]byte]time.Time)
	}
	// Concurrent sends can reach the shard out of timestamp order.
	if until := now.Add(time.Hour); b.expires[key].Before(until) {
		b.expires[key] = until
	}
	b.mu.Unlock()
}

func (s codexThreadStore) purge(now time.Time) {
	for i := range s {
		b := &s[i]
		b.mu.Lock()
		// Sweeps are the only deletions. Sampling here also catches gradual
		// expiry without adding a write to every successful send.
		b.peakAtSweep = max(b.peakAtSweep, len(b.expires))
		for k, until := range b.expires {
			if until.Before(now) {
				delete(b.expires, k)
			}
		}
		if live := len(b.expires); live == 0 {
			b.expires = nil
			b.peakAtSweep = 0
		} else if b.peakAtSweep >= 1024 && live <= b.peakAtSweep/8 {
			// After a large burst, deleting expired entries alone can keep
			// the entire backing map alive for just a few active threads.
			compact := make(map[[32]byte]time.Time, live)
			for k, until := range b.expires {
				compact[k] = until
			}
			b.expires = compact
			b.peakAtSweep = live
		}
		b.mu.Unlock()
	}
}

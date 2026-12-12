package helps

import (
	"sync"
	"time"
)

// The implicit cache is read-mostly. A thread, by contrast, renews its
// lease on every successful send. Keep those writes off the cache lock.
type codexThreadStore []codexThreadShard
type codexThreadShard struct {
	mu      sync.RWMutex
	expires map[[32]byte]time.Time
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
		for k, until := range b.expires {
			if until.Before(now) {
				delete(b.expires, k)
			}
		}
		if len(b.expires) == 0 {
			b.expires = nil
		}
		b.mu.Unlock()
	}
}

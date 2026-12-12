package helps

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestCodexIdentityThreadStoreConcurrentExpiry(t *testing.T) {
	now := time.Unix(4200000000, 0)
	s := make(codexThreadStore, 64)
	makeKey := func(i int) [32]byte { return codexIdentityDigest(fmt.Sprint(i)) }
	const count = 8192
	for i := range count {
		s.observe(makeKey(i), time.Time{}, now)
	}
	boundary := now.Add(time.Hour)
	s.purge(boundary)
	first := makeKey(0)
	if s.expiry(first) != boundary {
		t.Fatal("lost live boundary")
	}
	// One stale send cannot revive a child after the observed parent expires.
	expired := boundary.Add(time.Nanosecond)
	s.observe(makeKey(count), boundary, expired)
	if !s.expiry(makeKey(count)).IsZero() {
		t.Fatal("expired evidence accepted")
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for worker := range 48 {
		wg.Go(func() {
			<-start
			for i := worker * 2; i < count; i += 96 {
				k := makeKey(i)
				s.observe(k, time.Time{}, boundary)
				s.observe(k, time.Time{}, now)
				if s.expiry(k) != boundary.Add(time.Hour) {
					t.Error("out of order write shortened a lease")
					return
				}
			}
			s.observe(first, time.Time{}, boundary)
		})
	}
	wg.Go(func() { <-start; s.purge(expired) })
	close(start)
	wg.Wait()
	for i := range count {
		got := s.expiry(makeKey(i))
		if i%2 == 1 && !got.IsZero() || i%2 == 0 && got != boundary.Add(time.Hour) {
			t.Fatalf("bad lease for key %d", i)
		}
	}
	s.purge(expired.Add(time.Hour))
	for i := range s {
		if s[i].expires != nil {
			t.Error("empty shard retained buckets")
		}
	}
}

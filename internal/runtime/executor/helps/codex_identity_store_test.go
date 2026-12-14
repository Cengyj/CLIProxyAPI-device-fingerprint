package helps

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestCodexIdentityThreadStoreSparseExpiry(t *testing.T) {
	store := make(codexThreadStore, 1)
	at := time.Unix(4100000000, 0)
	var keys [2048][32]byte
	for i := range keys {
		keys[i] = codexIdentityDigest(fmt.Sprint(i))
		store.observe(keys[i], time.Time{}, at)
	}
	renew := at.Add(time.Minute)
	for _, key := range keys[:128] {
		store.observe(key, time.Time{}, renew)
	}
	sweep := at.Add(time.Hour + time.Nanosecond)
	start := make(chan struct{})
	var group sync.WaitGroup
	group.Go(func() { <-start; store.purge(sweep) })
	group.Go(func() {
		<-start
		for _, key := range keys[:64] {
			store.observe(key, time.Time{}, sweep)
		}
	})
	close(start)
	group.Wait()
	for i, key := range keys {
		var want time.Time
		switch {
		case i < 64:
			want = sweep.Add(time.Hour)
		case i < 128:
			want = renew.Add(time.Hour)
		}
		if store.expiry(key) != want {
			t.Fatalf("lease changed for entry %d", i)
		}
	}
}

func TestCodexIdentityThreadStoreSweepCycles(t *testing.T) {
	store := make(codexThreadStore, 1)
	base := time.Unix(4100000000, 0)
	keys := make([][32]byte, 2048)
	for i := range keys {
		keys[i] = codexIdentityDigest(fmt.Sprint(i))
	}
	sweep := func(at time.Time, want int, rebuild bool) {
		t.Helper()
		old := reflect.ValueOf(store[0].expires).Pointer()
		store.purge(at)
		if live := len(store[0].expires); live != want {
			t.Fatalf("got %d live keys, want %d", live, want)
		}
		if want == 0 {
			if store[0].expires != nil || store[0].peakAtSweep != 0 {
				t.Fatal("cleared shard kept capacity or an obsolete peak")
			}
			return
		}
		if changed := reflect.ValueOf(store[0].expires).Pointer() != old; changed != rebuild {
			t.Fatalf("rebuilt=%v for %d live keys, want %v", changed, want, rebuild)
		}
	}
	for _, peak := range []int{1024, 2048, 1023, 1024} {
		keep := peak / 8
		for i, k := range keys[:peak] {
			store.observe(k, time.Time{}, base.Add(time.Duration(i)*time.Second))
		}
		boundary := base.Add(time.Hour)
		sweep(boundary, peak, false)
		for expired := 64; expired < peak-keep; expired += 64 {
			now := boundary.Add(time.Duration(expired) * time.Second)
			store.observe(keys[peak-1], time.Time{}, now)
			sweep(now, peak-expired, false)
		}
		at := boundary.Add(time.Duration(peak-keep) * time.Second)
		sweep(at, keep, peak >= 1024)
		sweep(at.Add(time.Nanosecond), keep-1, false)
		for range 4 {
			store.observe(keys[peak-1], time.Time{}, at)
			sweep(at.Add(time.Hour), 1, false)
			at = at.Add(time.Hour)
		}
		sweep(at.Add(time.Nanosecond), 0, false)
		base = at.Add(time.Hour)
	}
}

func TestCodexIdentityThreadStoreConcurrentRebuild(t *testing.T) {
	const workers, peak = 48, 4096
	store := make(codexThreadStore, 1)
	base := time.Unix(4100000000, 0)
	keys := make([][32]byte, peak)
	for i := range keys {
		keys[i] = codexIdentityDigest(fmt.Sprint(i))
	}
	for round := range 2 {
		now := base.Add(time.Duration(round) * 2 * time.Hour)
		for i, key := range keys {
			store.observe(key, time.Time{}, now.Add(time.Duration(i/512)*time.Minute))
		}
		for n := 1; n < 7; n++ {
			store.purge(now.Add(time.Hour + time.Duration(n)*time.Minute))
		}
		at := now.Add(time.Hour + 7*time.Minute)
		old := reflect.ValueOf(store[0].expires).Pointer()
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		ready.Add(workers)
		for worker := range workers {
			done.Go(func() {
				ready.Done()
				<-start
				for i := peak - 512 + worker; i < peak; i += workers {
					k := keys[i]
					if store.expiry(k) != at {
						t.Error("lost a live lease during rebuild")
						return
					}
					store.observe(k, at, at)
					store.observe(k, time.Time{}, now)
					if store.expiry(k) != at.Add(time.Hour) {
						t.Error("renewal was lost or shortened")
						return
					}
				}
			})
		}
		ready.Wait()
		close(start)
		store.purge(at)
		done.Wait()
		if len(store[0].expires) != 512 || reflect.ValueOf(store[0].expires).Pointer() == old {
			t.Fatal("expected one rebuild at 1/8 of peak")
		}
		for _, key := range keys[peak-512:] {
			if store.expiry(key) != at.Add(time.Hour) {
				t.Fatal("rebuilt map lost a successful observation")
			}
		}
	}
}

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

// Compare map identities only after writers have joined. The number of
// allocations and the runtime's bucket sizes are intentionally not part of CI.
func TestCodexIdentityThreadStoreStagedExpiry(t *testing.T) {
	const total, remaining = 131072, 8192
	at := time.Unix(4100000000, 0)
	for _, layout := range []string{"balanced", "hashed", "hot"} {
		t.Run(layout, func(t *testing.T) {
			keys := make([][32]byte, total)
			for i := range keys {
				var raw [8]byte
				binary.BigEndian.PutUint64(raw[:], uint64(i))
				keys[i] = sha256.Sum256(raw[:])
				switch layout {
				case "balanced":
					keys[i][0] = byte(i)
				case "hot":
					keys[i][0] = 0
				}
			}
			for _, curve := range []string{"fresh", "cliff", "gradual"} {
				t.Run(curve, func(t *testing.T) {
					store := make(codexThreadStore, 64)
					n := total
					if curve == "fresh" {
						n = remaining
					}
					for i, key := range keys[:n] {
						step := 0
						if i < remaining {
							step = 4
						} else if curve == "gradual" {
							for i < total>>(step+1) {
								step++
							}
						}
						store.observe(key, time.Time{}, at.Add(time.Duration(step)*codexCacheCleanupInterval))
					}
					rebuilt := make([]int, len(store))
					for step := range 4 {
						previous := make([]uintptr, len(store))
						for i := range store {
							previous[i] = reflect.ValueOf(store[i].expires).Pointer()
						}
						store.purge(at.Add(time.Hour + time.Duration(step)*codexCacheCleanupInterval + time.Nanosecond))
						live := 0
						for i := range store {
							if reflect.ValueOf(store[i].expires).Pointer() != previous[i] {
								rebuilt[i]++
							}
							live += len(store[i].expires)
						}
						want := remaining
						if curve == "gradual" {
							want = total >> (step + 1)
						}
						if live != want {
							t.Fatalf("step %d: got %d live keys, want %d", step, live, want)
						}
					}
					for i, key := range keys {
						want := time.Time{}
						if i < remaining {
							want = at.Add(2 * time.Hour)
						}
						if store.expiry(key) != want {
							t.Fatalf("lease changed for key %d", i)
						}
					}
					for i, count := range rebuilt {
						want := 0
						if curve != "fresh" && len(store[i].expires) != 0 {
							want = 1
						}
						if count != want {
							t.Fatalf("shard %d: %d rebuilds, want %d", i, count, want)
						}
					}
				})
			}
		})
	}
}

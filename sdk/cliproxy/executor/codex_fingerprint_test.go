package executor

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestCodexFingerprintOperationRetryAfterFailedPublication(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		o := new(CodexFingerprintOperation)
		if overflow {
			if _, err := o.LoadOrCreate("parent", func() (any, error) { return "original", nil }); err != nil {
				t.Fatal(err)
			}
		}
		failure := errors.New("interrupted creation")
		got, err := o.LoadOrCreate("retry", func() (any, error) { return "incomplete", failure })
		if got != nil || !errors.Is(err, failure) {
			t.Fatal("incomplete result escaped")
		}
		if _, ok := o.Load("retry"); ok {
			t.Fatal("incomplete attempt retained")
		}
		var calls atomic.Int32
		start := make(chan struct{})
		var workers sync.WaitGroup
		for range 32 {
			workers.Go(func() {
				<-start
				v, errCreate := o.LoadOrCreate("retry", func() (any, error) {
					return calls.Add(1), nil
				})
				if errCreate != nil || v != int32(1) {
					t.Error("retry did not observe the single published value")
				}
			})
		}
		close(start)
		workers.Wait()
		if v, ok := o.Load("parent"); calls.Load() != 1 || ok != overflow || (ok && v != "original") {
			t.Fatal("publication interfered with another operation")
		}
	}
}

func TestCodexFingerprintOperationOwnership(t *testing.T) {
	o := new(CodexFingerprintOperation)
	failed := errors.New("fixture initialization failed")
	if _, err := o.LoadOrCreate("", func() (any, error) { return nil, failed }); !errors.Is(err, failed) {
		t.Fatal("creation error lost")
	}
	if _, ok := o.Load(""); ok {
		t.Fatal("failed creation published")
	}
	if v, err := o.LoadOrCreate("", func() (any, error) { return nil, nil }); err != nil || v != nil {
		t.Fatal("explicit nil not stored")
	}
	if v, ok := o.Load(""); !ok || v != nil {
		t.Fatal("empty key lost")
	}
	var wg sync.WaitGroup
	var calls atomic.Int32
	start := make(chan struct{})
	for i := range 32 {
		key := []string{"primary", "child", "rotation", "other-caller"}[i%4]
		wg.Go(func() {
			<-start
			got, err := o.LoadOrCreate(key, func() (any, error) { calls.Add(1); return key, nil })
			if err != nil || got != key {
				t.Error("operation ownership changed")
			}
			if v, ok := o.Load(key); !ok || v != got {
				t.Error("operation was not published")
			}
		})
	}
	close(start)
	wg.Wait()
	if calls.Load() != 4 {
		t.Fatalf("initializer called %d times", calls.Load())
	}
	if v, ok := o.Load(""); !ok || v != nil {
		t.Fatal("first key lost on promotion")
	}
}

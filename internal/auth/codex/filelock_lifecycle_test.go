package codex

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fileLockReferences(path string) int {
	path = canonicalLockPath(path)
	codexFileLocks.Lock()
	defer codexFileLocks.Unlock()
	if entry := codexFileLocks.entries[path]; entry != nil {
		return entry.refs
	}
	return 0
}

func TestFileLockReleasesRetiredPaths(t *testing.T) {
	dir := t.TempDir()
	codexFileLocks.Lock()
	before := len(codexFileLocks.entries)
	codexFileLocks.Unlock()
	for i := range 1024 {
		path := filepath.Join(dir, fmt.Sprintf("credential-%d.json", i))
		if err := WithFileLock(path, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if got := fileLockReferences(path); got != 0 {
			t.Fatalf("completed path retains %d references", got)
		}
	}
	codexFileLocks.Lock()
	after := len(codexFileLocks.entries)
	codexFileLocks.Unlock()
	t.Logf("completed=1024 active=0 before=%d after=%d retained=%d", before, after, after-before)
	if after != before {
		t.Fatal("completed credential paths remain in the global lock table")
	}
}

func TestFileLockRetainsWaitingTransactions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential.json")
	release := lockForFilePath(path)
	const workers = 32
	var wg sync.WaitGroup
	var active atomic.Int32
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 32 {
				release := lockForFilePath(path)
				if active.Add(1) != 1 {
					t.Error("same path entered two transactions")
				}
				runtime.Gosched()
				active.Add(-1)
				release()
			}
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for fileLockReferences(path) != workers+1 {
		if time.Now().After(deadline) {
			release()
			wg.Wait()
			t.Fatal("workers did not reach the lock barrier")
		}
		runtime.Gosched()
	}
	// The owner releases only after every waiter holds a reference. Removing
	// its entry here would allow the next caller to bypass queued transactions.
	release()
	wg.Wait()
	if got := fileLockReferences(path); got != 0 {
		t.Fatalf("quiescent path retains %d references", got)
	}
}

func TestFileLockReleasesOnErrorAndPanic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential.json")
	sentinel := errors.New("test failure")
	if err := WithFileLock(path, func() error { return sentinel }); err != sentinel {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() != sentinel {
				t.Error("callback panic was not preserved")
			}
		}()
		_ = WithFileLock(path, func() error { panic(sentinel) })
	}()
	if got := fileLockReferences(path); got != 0 {
		t.Fatalf("failed transactions retain %d references", got)
	}
	if err := WithFileLock(path, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

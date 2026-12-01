package auth

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func synchronizationEntries(table *sync.Map) int {
	count := 0
	table.Range(func(_, _ any) bool { count++; return true })
	return count
}

func requireNoRetiredSynchronization(t *testing.T, manager *Manager) {
	t.Helper()
	for name, table := range map[string]*sync.Map{
		"mutation": &manager.authMutationLocks, "refresh": &manager.refreshLocks, "preemption": &manager.metadataPersistCancels,
	} {
		if got := synchronizationEntries(table); got != 0 {
			t.Errorf("%s retains %d retired gates", name, got)
		}
	}
}

func TestManagerRetiredSynchronizationChurn(t *testing.T) {
	manager := NewManager(nil, nil, nil)
	for i := range 1024 {
		auth := codexFileObservation()
		auth.ID = fmt.Sprintf("credential-%d.json", i)
		if _, err := manager.Register(t.Context(), auth); err != nil {
			t.Fatal(err)
		}
		release, err := manager.lockRefreshContext(t.Context(), auth.ID)
		if err != nil {
			t.Fatal(err)
		}
		release()
		manager.Remove(t.Context(), auth.ID)
	}
	requireNoRetiredSynchronization(t, manager)
	if len(manager.authEpochs) != 1024 || len(manager.scheduler.authGenerations) != 1024 {
		t.Fatal("reclaiming gates removed safety tombstones")
	}
}

func TestManagerRetiredSynchronizationPreservesRefreshWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewManager(nil, nil, nil)
		auth := codexFileObservation()
		if _, err := manager.Register(t.Context(), auth); err != nil {
			t.Fatal(err)
		}
		release, err := manager.lockRefreshContext(t.Context(), auth.ID)
		if err != nil {
			t.Fatal(err)
		}
		original, _ := manager.refreshLocks.Load(auth.ID)
		var wg sync.WaitGroup
		var active atomic.Int32
		waiter := func() {
			defer wg.Done()
			release, err := manager.lockRefreshContext(t.Context(), auth.ID)
			if err != nil {
				t.Error(err)
				return
			}
			if active.Add(1) != 1 {
				t.Error("replacement bypassed the original refresh gate")
			}
			active.Add(-1)
			release()
		}
		wg.Add(1)
		go waiter()
		synctest.Wait()
		manager.Remove(t.Context(), auth.ID)
		if current, ok := manager.refreshLocks.Load(auth.ID); !ok || current != original {
			t.Fatal("removed a refresh gate with an active owner/waiter")
		}
		if _, err := manager.Register(t.Context(), codexFileObservation()); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go waiter()
		synctest.Wait()
		if current, _ := manager.refreshLocks.Load(auth.ID); current != original {
			t.Fatal("new registration split the refresh queue")
		}
		release()
		wg.Wait()
		if current, _ := manager.refreshLocks.Load(auth.ID); current != original {
			t.Fatal("live registration lost its reusable refresh gate")
		}
		manager.Remove(t.Context(), auth.ID)
		requireNoRetiredSynchronization(t, manager)
	})
}

func TestManagerRetiredSynchronizationCanceledWaiters(t *testing.T) {
	for _, kind := range []string{"mutation", "refresh"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				manager := NewManager(nil, nil, nil)
				lock := manager.lockAuthMutationContext
				if kind == "refresh" {
					lock = manager.lockRefreshContext
				}
				// An unknown ID has no registration that could own an idle gate.
				release, err := lock(t.Context(), "missing")
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { _, err := lock(ctx, "missing"); done <- err }()
				synctest.Wait()
				cancel()
				synctest.Wait()
				if err := <-done; err != context.Canceled {
					t.Fatalf("waiter error = %v", err)
				}
				release()
				requireNoRetiredSynchronization(t, manager)
			})
		})
	}
}

func TestManagerRetiredSynchronizationWholeStoreLoad(t *testing.T) {
	manager := NewManager(&callbackAuthStore{save: func(*Auth) error { return nil }}, nil, nil)
	base, err := manager.Register(t.Context(), codexFileObservation())
	if err != nil {
		t.Fatal(err)
	}
	release, err := manager.lockRefreshContext(t.Context(), base.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := manager.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireNoRetiredSynchronization(t, manager)
}

package watcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestAddDirectoryWatchRetriesDisappearingChild(t *testing.T) {
	directory := t.TempDir()
	native, errNew := fsnotify.NewWatcher()
	if errNew != nil {
		t.Fatal(errNew)
	}
	t.Cleanup(func() {
		if errClose := native.Close(); errClose != nil {
			t.Error(errClose)
		}
	})
	adds, removes := 0, 0
	errWatch := addDirectoryWatch(directory, func(path string) error {
		adds++
		if adds == 2 && len(native.WatchList()) != 0 {
			t.Fatal("retry reused an incomplete directory watch")
		}
		if errAdd := native.Add(path); errAdd != nil {
			return errAdd
		}
		if adds == 1 {
			// Model the kqueue sequence deterministically: directory registration
			// succeeded, then a listed atomic-write temporary disappeared.
			missing := filepath.Join(path, "synthetic.json.tmp.1")
			_, errStat := os.Lstat(missing)
			return fmt.Errorf("%q: %w", missing, errStat)
		}
		return nil
	}, func(path string) error {
		removes++
		return native.Remove(path)
	})
	if errWatch != nil || adds != 2 || removes != 1 {
		t.Fatalf("watch = %v, adds = %d, removes = %d", errWatch, adds, removes)
	}
	credential := filepath.Join(directory, "synthetic.json")
	if errWrite := os.WriteFile(credential, []byte(`{"type":"codex"}`), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case event := <-native.Events:
			if event.Name == credential && event.Has(fsnotify.Create) {
				return
			}
		case errEvent := <-native.Errors:
			t.Fatal(errEvent)
		case <-deadline.C:
			t.Fatal("replacement directory watch did not observe a new credential")
		}
	}
}

func TestAddDirectoryWatchPreservesRealErrors(t *testing.T) {
	directory := t.TempDir()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"missing-root", &os.PathError{Op: "lstat", Path: directory, Err: os.ErrNotExist}},
		{"missing-sibling", &os.PathError{Op: "lstat", Path: directory + "-other/tmp", Err: os.ErrNotExist}},
		{"child-permission", &os.PathError{Op: "lstat", Path: filepath.Join(directory, "auth.json"), Err: os.ErrPermission}},
		{"root-permission", &os.PathError{Op: "readdir", Path: directory, Err: os.ErrPermission}},
		{"unknown-missing-path", os.ErrNotExist},
		{"closed-watcher", fsnotify.ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adds, removes := 0, 0
			errWatch := addDirectoryWatch(directory, func(string) error { adds++; return tc.err }, func(string) error { removes++; return nil })
			if errWatch != tc.err || adds != 1 || removes != 0 {
				t.Fatalf("watch = %v, adds = %d, removes = %d", errWatch, adds, removes)
			}
		})
	}
}

func TestAddDirectoryWatchStopsWhenRootDisappears(t *testing.T) {
	directory := t.TempDir()
	missing := &os.PathError{Op: "lstat", Path: filepath.Join(directory, "auth.json.tmp.1"), Err: os.ErrNotExist}
	adds, removes := 0, 0
	errWatch := addDirectoryWatch(directory, func(string) error {
		adds++
		if errRemove := os.Remove(directory); errRemove != nil {
			t.Fatal(errRemove)
		}
		return missing
	}, func(string) error { removes++; return nil })
	var pathErr *os.PathError
	if !errors.As(errWatch, &pathErr) || pathErr.Path != directory || !errors.Is(errWatch, os.ErrNotExist) || adds != 1 || removes != 0 {
		t.Fatalf("watch = %v, adds = %d, removes = %d", errWatch, adds, removes)
	}
}

func TestAddDirectoryWatchBoundsRepeatedRaces(t *testing.T) {
	directory := t.TempDir()
	missing := &os.PathError{Op: "lstat", Path: filepath.Join(directory, "auth.json.tmp.1"), Err: os.ErrNotExist}
	adds, removes := 0, 0
	errWatch := addDirectoryWatch(directory, func(string) error { adds++; return missing }, func(string) error { removes++; return nil })
	if errWatch != missing || adds != 3 || removes != 3 {
		t.Fatalf("watch = %v, adds = %d, removes = %d", errWatch, adds, removes)
	}
}

func TestAddDirectoryWatchCleanupFailure(t *testing.T) {
	directory := t.TempDir()
	missing := &os.PathError{Op: "lstat", Path: filepath.Join(directory, "auth.json.tmp.1"), Err: os.ErrNotExist}
	adds := 0
	errWatch := addDirectoryWatch(directory, func(string) error { adds++; return missing }, func(string) error { return os.ErrPermission })
	if !errors.Is(errWatch, os.ErrNotExist) || !errors.Is(errWatch, os.ErrPermission) || adds != 1 {
		t.Fatalf("watch = %v, adds = %d", errWatch, adds)
	}
}

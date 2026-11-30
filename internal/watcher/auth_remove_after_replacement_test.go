package watcher

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestRemoveImmediatelyAfterObservedReplacement(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "member.json")
			w := &Watcher{authDir: dir, config: &config.Config{AuthDir: dir}, authQueue: make(chan AuthUpdate, 1)}
			publish := func(version int) {
				t.Helper()
				tmp := filepath.Join(dir, "replace.tmp")
				if err := os.WriteFile(tmp, []byte(fmt.Sprintf(`{"type":%q,"prefix":"v%d"}`, provider, version)), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, path); err != nil {
					t.Fatal(err)
				}
			}
			publish(1)
			w.handleEvent(fsnotify.Event{Name: path, Op: fsnotify.Create})
			if _, ok := takeQueuedAuthUpdate(w, "member.json"); !ok {
				t.Fatal("first file did not register")
			}
			publish(2)
			w.handleEvent(fsnotify.Event{Name: path, Op: fsnotify.Rename})
			if _, ok := takeQueuedAuthUpdate(w, "member.json"); !ok {
				t.Fatal("replacement did not register")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			w.handleEvent(fsnotify.Event{Name: path, Op: fsnotify.Remove})
			if u, ok := takeQueuedAuthUpdate(w, "member.json"); !ok || u.Action != AuthUpdateActionDelete || !u.IsFileRemoval() {
				t.Fatalf("registered file deletion was lost, update=%+v present=%t", u, ok)
			}
		})
	}
}

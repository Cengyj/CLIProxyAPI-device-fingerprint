package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

type codexAuthFileWatch struct {
	path string
	info os.FileInfo
}

func needsCodexAuthFileWatch(cfg *config.Config, auths []*coreauth.Auth) bool {
	for _, auth := range auths {
		if auth == nil || coreauth.IsPluginVirtualAuth(auth) {
			continue
		}
		mode, _ := coreauth.CodexConvergencePolicy(cfg, auth, false)
		if mode == config.CodexConvergenceOff {
			continue
		}
		// A dual grant can serve ordinary OAuth; an exclusively nested grant cannot.
		if coreauth.IsCodexUseSIWC(auth) {
			access, _ := auth.Metadata["access_token"].(string)
			refresh, _ := auth.Metadata["refresh_token"].(string)
			if strings.TrimSpace(access) == "" && strings.TrimSpace(refresh) == "" {
				continue
			}
		}
		return true
	}
	return false
}

func usesKqueueAuthFileWatch() bool {
	switch runtime.GOOS {
	case "darwin", "freebsd", "openbsd", "netbsd", "dragonfly":
		return true
	default:
		return false
	}
}

// watchCodexAuthFile registers a file before publishing an enabled credential,
// then rereads it to cover the gap between the first read and registration.
func (w *Watcher) watchCodexAuthFile(path string, cfg *config.Config, auths []*coreauth.Auth) ([]byte, error) {
	if w == nil || w.watcher == nil || w.stopped.Load() || !usesKqueueAuthFileWatch() {
		return nil, nil
	}
	w.watchMu.Lock()
	var retired []*fsnotify.Watcher
	defer func() {
		w.watchMu.Unlock()
		for _, watcher := range retired {
			closeCodexAuthWatcher(watcher)
		}
	}()
	if !w.started || w.stopped.Load() || !w.isPathInAuthDir(path, w.currentAuthDir()) {
		return nil, nil
	}
	w.clientsMutex.RLock()
	if w.config != nil {
		cfg = w.config
	}
	w.clientsMutex.RUnlock()
	normalized := w.normalizeAuthPath(path)
	if !needsCodexAuthFileWatch(cfg, auths) {
		retired = append(retired, w.removeCodexAuthFileWatchLocked(normalized))
		return nil, nil
	}
	for attempt := 0; attempt < 3; attempt++ {
		before, errStat := os.Stat(path)
		if errStat != nil {
			return nil, fmt.Errorf("stat auth file before watch: %w", errStat)
		}
		if !before.Mode().IsRegular() {
			return nil, fmt.Errorf("Codex auth watch requires a regular file")
		}
		if owned, ok := w.codexAuthFileWatches[normalized]; ok {
			if w.codexAuthWatcher != nil && owned.info != nil && os.SameFile(owned.info, before) {
				for _, watched := range w.codexAuthWatcher.WatchList() {
					if w.sameNormalizedAuthPath(watched, path) {
						return nil, nil
					}
				}
			}
			retired = append(retired, w.removeCodexAuthFileWatchLocked(normalized))
		}
		if w.codexAuthWatcher == nil {
			fileWatcher, errNew := fsnotify.NewWatcher()
			if errNew != nil {
				return nil, fmt.Errorf("create Codex auth file watcher: %w", errNew)
			}
			w.codexAuthWatcher = fileWatcher
			ctx := w.codexAuthWatchContext
			if ctx == nil {
				ctx = context.Background()
			}
			w.codexAuthWatchLoops.Add(1)
			go w.processCodexAuthFileEvents(ctx, fileWatcher)
		}
		// A separate file-only watcher avoids concurrent Add/internalWatch calls
		// on the directory watcher's non-atomic open/register sequence.
		data, errWatch := readAuthFileAfterWatch(path, func(watchedPath string) error {
			if errAdd := w.codexAuthWatcher.Add(watchedPath); errAdd != nil {
				return errAdd
			}
			if w.codexAuthFileWatches == nil {
				w.codexAuthFileWatches = make(map[string]codexAuthFileWatch)
			}
			w.codexAuthFileWatches[normalized] = codexAuthFileWatch{path: watchedPath, info: before}
			return nil
		})
		if errWatch != nil {
			if len(w.codexAuthFileWatches) == 0 {
				retired = append(retired, w.detachCodexAuthWatcherLocked())
			}
			return nil, errWatch
		}
		after, errStat := os.Stat(path)
		if errStat != nil {
			return nil, fmt.Errorf("stat watched auth file: %w", errStat)
		}
		if os.SameFile(before, after) {
			return data, nil
		}
		retired = append(retired, w.removeCodexAuthFileWatchLocked(normalized))
	}
	return nil, fmt.Errorf("auth file repeatedly replaced during watch registration")
}

func (w *Watcher) processCodexAuthFileEvents(ctx context.Context, fileWatcher *fsnotify.Watcher) {
	defer w.codexAuthWatchLoops.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-fileWatcher.Events:
			if !ok || w.stopped.Load() {
				return
			}
			w.handleEvent(event)
		case errWatch, ok := <-fileWatcher.Errors:
			if !ok {
				return
			}
			log.WithError(errWatch).Warn("Codex auth file watcher error")
		}
	}
}

func readAuthFileAfterWatch(path string, addWatch func(string) error) ([]byte, error) {
	if errAdd := addWatch(path); errAdd != nil {
		return nil, fmt.Errorf("watch auth file: %w", errAdd)
	}
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return nil, fmt.Errorf("read watched auth file: %w", errRead)
	}
	return data, nil
}

func (w *Watcher) removeCodexAuthFileWatch(path string) {
	if w == nil {
		return
	}
	w.watchMu.Lock()
	retired := w.removeCodexAuthFileWatchLocked(w.normalizeAuthPath(path))
	w.watchMu.Unlock()
	closeCodexAuthWatcher(retired)
}

func (w *Watcher) hasCodexAuthFileWatch(path string) bool {
	if w == nil {
		return false
	}
	w.watchMu.Lock()
	defer w.watchMu.Unlock()
	_, owned := w.codexAuthFileWatches[w.normalizeAuthPath(path)]
	return owned
}

func (w *Watcher) releaseDisabledCodexAuthFileWatch(path string, cfg *config.Config, auths []*coreauth.Auth) {
	if w == nil || !usesKqueueAuthFileWatch() {
		return
	}
	w.watchMu.Lock()
	w.clientsMutex.RLock()
	if w.config != nil {
		cfg = w.config
	}
	w.clientsMutex.RUnlock()
	var retired *fsnotify.Watcher
	if !needsCodexAuthFileWatch(cfg, auths) {
		retired = w.removeCodexAuthFileWatchLocked(w.normalizeAuthPath(path))
	}
	w.watchMu.Unlock()
	closeCodexAuthWatcher(retired)
}

func (w *Watcher) removeCodexAuthFileWatchLocked(normalized string) *fsnotify.Watcher {
	watch, owned := w.codexAuthFileWatches[normalized]
	if !owned {
		return nil
	}
	delete(w.codexAuthFileWatches, normalized)
	if w.codexAuthWatcher != nil {
		if errRemove := w.codexAuthWatcher.Remove(watch.path); errRemove != nil && !errors.Is(errRemove, fsnotify.ErrNonExistentWatch) {
			log.Debugf("failed to remove Codex auth file watch %s: %v", filepath.Base(watch.path), errRemove)
		}
	}
	if len(w.codexAuthFileWatches) == 0 {
		return w.detachCodexAuthWatcherLocked()
	}
	return nil
}

func (w *Watcher) removeCodexAuthFileWatchesOutsideDirLocked(authDir string) *fsnotify.Watcher {
	var retired *fsnotify.Watcher
	for normalized, watch := range w.codexAuthFileWatches {
		if authDir == "" || !w.isPathInAuthDir(watch.path, authDir) {
			if closed := w.removeCodexAuthFileWatchLocked(normalized); closed != nil {
				retired = closed
			}
		}
	}
	return retired
}

func (w *Watcher) detachCodexAuthWatcherLocked() *fsnotify.Watcher {
	watcher := w.codexAuthWatcher
	w.codexAuthWatcher = nil
	w.codexAuthFileWatches = nil
	return watcher
}

// SetConfig is also a public SDK entry point and need not trigger a rescan.
// Release watches whose previously published credentials no longer opt in.
func (w *Watcher) pruneCodexAuthFileWatches() {
	if w == nil || !usesKqueueAuthFileWatch() {
		return
	}
	w.watchMu.Lock()
	w.clientsMutex.RLock()
	var retired *fsnotify.Watcher
	for normalized := range w.codexAuthFileWatches {
		var auths []*coreauth.Auth
		for id := range w.fileAuthsByPath[normalized] {
			auths = append(auths, w.currentAuths[id])
		}
		if !needsCodexAuthFileWatch(w.config, auths) {
			if watcher := w.removeCodexAuthFileWatchLocked(normalized); watcher != nil {
				retired = watcher
			}
		}
	}
	w.clientsMutex.RUnlock()
	w.watchMu.Unlock()
	closeCodexAuthWatcher(retired)
}

func closeCodexAuthWatcher(watcher *fsnotify.Watcher) {
	if watcher != nil {
		if errClose := watcher.Close(); errClose != nil {
			log.WithError(errClose).Warn("failed to close Codex auth file watcher")
		}
	}
}

// protectCodexAuthScan applies the same watch-before-publication rule to a
// concurrent full scan. Failed reads retain the existing incomplete-file fence.
func (w *Watcher) protectCodexAuthScan(cfg *config.Config, authDir string, parser synthesizer.PluginAuthParser, auths []*coreauth.Auth, incomplete map[string]struct{}) ([]*coreauth.Auth, map[string]struct{}) {
	if w == nil || w.watcher == nil || !usesKqueueAuthFileWatch() {
		return auths, incomplete
	}
	var out []*coreauth.Auth
	for index, auth := range auths {
		if auth == nil || !auth.HasFileSnapshot() {
			if out != nil {
				out = append(out, auth)
			}
			continue
		}
		path := auth.FileSnapshotPath()
		data, errWatch := w.watchCodexAuthFile(path, cfg, []*coreauth.Auth{auth})
		if data == nil && errWatch == nil {
			if out != nil {
				out = append(out, auth)
			}
			continue
		}
		if out == nil {
			out = make([]*coreauth.Auth, 0, len(auths))
			out = append(out, auths[:index]...)
		}
		var latest []*coreauth.Auth
		if errWatch == nil {
			latest, errWatch = synthesizer.SynthesizeAuthFile(&synthesizer.SynthesisContext{
				Config: cfg, AuthDir: authDir, Now: time.Now(),
				IDGenerator: synthesizer.NewStableIDGenerator(), PluginAuthParser: parser, StrictFileParsing: true,
			}, path, data)
		}
		if errWatch != nil {
			if incomplete == nil {
				incomplete = make(map[string]struct{})
			}
			incomplete[path] = struct{}{}
			log.WithError(errWatch).Warnf("deferring Codex auth file scan: %s", filepath.Base(path))
			continue
		}
		w.releaseDisabledCodexAuthFileWatch(path, cfg, latest)
		out = append(out, latest...)
	}
	if out == nil {
		return auths, incomplete
	}
	return out, incomplete
}

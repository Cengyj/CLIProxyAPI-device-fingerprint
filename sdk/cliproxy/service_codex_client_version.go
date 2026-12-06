package cliproxy

import (
	"context"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// codexClientVersionRuntime connects the small provider source to existing
// service and credential lifecycle signals. Its control loop has no ticker.
// Only mode-enabled outer OAuth credentials get per-auth subscriptions and
// discovery work; off retains just the service's dormant lifecycle observer.
type codexClientVersionRuntime struct {
	coreauth.NoopHook
	mu         sync.Mutex
	service    *Service
	source     *helps.CodexClientVersionSource
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	readyCfg   *config.Config
	revision   uint64
	closed     bool
	watches    map[string]context.CancelFunc
	removeHook func()
	wg         sync.WaitGroup
	stopOnce   sync.Once
}

// This is called only by Run. Constructing a Service or a component executor
// therefore never acquires a network source implicitly.
func (s *Service) startCodexClientVersionSource(ctx context.Context, opts helps.CodexClientVersionSourceOptions) {
	if s == nil || s.coreManager == nil || ctx == nil || ctx.Err() != nil {
		return
	}
	s.cfgMu.Lock()
	if s.codexClientVersions != nil {
		s.cfgMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	if opts.WithAuthTransport == nil {
		opts.WithAuthTransport = s.coreManager.WithAuthTransport
	}
	opts.CurrentAuth = s.coreManager.GetByID
	opts.CurrentConfig = s.currentConfig
	r := &codexClientVersionRuntime{
		service: s, source: helps.NewCodexClientVersionSource(ctx, opts), ctx: ctx,
		cancel: cancel, wake: make(chan struct{}, 1), watches: make(map[string]context.CancelFunc),
	}
	r.removeHook = s.coreManager.AddHook(r)
	s.codexClientVersions = r
	r.wg.Add(1)
	s.cfgMu.Unlock()
	go func() {
		defer r.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
				r.reconcile()
			}
		}
	}()
}

func (s *Service) codexClientVersionRuntime() *codexClientVersionRuntime {
	if s == nil {
		return nil
	}
	s.cfgMu.RLock()
	r := s.codexClientVersions
	s.cfgMu.RUnlock()
	return r
}

func (s *Service) codexClientVersionSource() *helps.CodexClientVersionSource {
	if r := s.codexClientVersionRuntime(); r != nil {
		return r.source
	}
	return nil
}

func (s *Service) invalidateCodexClientVersionConfig() {
	if r := s.codexClientVersionRuntime(); r != nil {
		r.mu.Lock()
		r.readyCfg = nil
		r.revision++
		r.source.Invalidate(r.revision)
		r.mu.Unlock()
	}
}

// Runtime application and initial auth loading explicitly release the committed
// config. A stale runtime callback cannot restart a more recent off policy.
func (s *Service) codexClientVersionConfigReady(cfg *config.Config) {
	if r := s.codexClientVersionRuntime(); r != nil {
		r.mu.Lock()
		if !r.closed && r.ctx.Err() == nil && cfg == s.currentConfig() {
			r.readyCfg = cfg
			r.queue()
		}
		r.mu.Unlock()
	}
}

func (s *Service) stopCodexClientVersionSource() {
	if r := s.codexClientVersionRuntime(); r != nil {
		r.stopOnce.Do(func() {
			r.mu.Lock()
			r.closed = true
			r.cancel()
			for id, cancel := range r.watches {
				cancel()
				delete(r.watches, id)
			}
			r.mu.Unlock()
			r.removeHook()
			r.source.Stop()
			r.wg.Wait()
		})
	}
}

func (r *codexClientVersionRuntime) OnAuthRegistered(ctx context.Context, auth *coreauth.Auth) {
	r.OnAuthUpdated(ctx, auth)
}

func (r *codexClientVersionRuntime) OnAuthUpdated(_ context.Context, auth *coreauth.Auth) {
	if auth != nil && strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		r.invalidateAndQueue(auth.ID)
	}
}

func (r *codexClientVersionRuntime) invalidateAndQueue(authID string) {
	r.mu.Lock()
	if !r.closed {
		r.revision++
		r.source.InvalidateAuth(r.revision, authID)
		r.queue()
	}
	r.mu.Unlock()
}

func (r *codexClientVersionRuntime) queue() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *codexClientVersionRuntime) reconcile() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil || r.readyCfg == nil || r.readyCfg != r.service.currentConfig() {
		return
	}
	manager := r.service.coreManager
	seen := make(map[string]bool)
	var inputs []helps.CodexClientVersionInput
	for _, id := range manager.IDsByProvider("codex") {
		auth, found := manager.GetByID(id)
		if !found || !codexVersionRuntimeEligible(r.readyCfg, auth) {
			continue
		}
		if _, exists := r.watches[id]; !exists {
			// Subscribe before the final read, so a deletion between selection and
			// subscription cannot leave a job waiting for a nonexistent next event.
			changes, unsubscribe := manager.WatchAuthChanges(id)
			watchCtx, cancel := context.WithCancel(r.ctx)
			r.watches[id] = cancel
			r.wg.Add(1)
			go func() {
				defer r.wg.Done()
				defer unsubscribe()
				for {
					select {
					case <-watchCtx.Done():
						return
					case _, open := <-changes:
						if !open {
							return
						}
						r.invalidateAndQueue(id)
					}
				}
			}()
		}
		auth, found = manager.GetByID(id)
		if !found || !codexVersionRuntimeEligible(r.readyCfg, auth) {
			continue
		}
		seen[id] = true
		inputs = append(inputs, helps.CodexClientVersionInput{Auth: auth})
	}
	for id, cancel := range r.watches {
		if !seen[id] {
			cancel()
			delete(r.watches, id)
		}
	}
	r.revision++
	r.source.Reconcile(r.revision, r.readyCfg, inputs)
}

func codexVersionRuntimeEligible(cfg *config.Config, auth *coreauth.Auth) bool {
	mode, _ := coreauth.CodexConvergencePolicy(cfg, auth, false)
	if mode == config.CodexConvergenceOff || auth.Disabled || auth.Status == coreauth.StatusDisabled {
		return false
	}
	// Discovery is an explicit outer-OAuth probe. A mixed credential still needs
	// this branch for Codex clients; the nested SIWC token is never used here.
	access, _ := auth.Metadata["access_token"].(string)
	return strings.TrimSpace(access) != ""
}

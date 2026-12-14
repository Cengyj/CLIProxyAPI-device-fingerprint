package helps

import (
	"context"
	"sync"
	"time"

	homekv "github.com/router-for-me/CLIProxyAPI/v8/internal/home"
)

type CodexCache struct {
	ID     string
	Expire time.Time
}

// codexCacheMap stores local prompt cache IDs in several namespaces.
// All access is protected by codexCacheMu.
var (
	codexCacheMap = make(map[string]CodexCache)
	codexCacheMu  sync.RWMutex
)

// codexCacheCleanupInterval controls how often expired entries are purged.
const codexCacheCleanupInterval = 15 * time.Minute

// codexCacheCleanupOnce ensures the background cleanup goroutine starts only once.
var codexCacheCleanupOnce sync.Once

// startCodexCacheCleanup launches a background goroutine that periodically
// removes expired entries and reclaims excess map capacity.
func startCodexCacheCleanup() {
	go func() {
		ticker := time.NewTicker(codexCacheCleanupInterval)
		defer ticker.Stop()
		var sweep codexCacheSweep
		for range ticker.C {
			sweep.purge(time.Now())
			codexThreads.purge(time.Now())
		}
	}()
}

// The cleanup loop owns this state. Sampling before the only deletions
// tracks the map's peak without adding work to any request.
type codexCacheSweep struct {
	peak   int
	sparse bool
}

func (s *codexCacheSweep) purge(now time.Time) {
	codexCacheMu.Lock()
	defer codexCacheMu.Unlock()
	s.peak = max(s.peak, len(codexCacheMap))
	// Delay a moderate contraction by one sweep. A large burst can
	// expire all at once; avoid deleting keys from a map we discard.
	if s.peak >= 1024 {
		limit := s.peak / 16
		if s.sparse {
			limit = s.peak / 8
		}
		if live := codexCacheSurvivors(now, limit); live <= limit {
			compact := make(map[string]CodexCache, live)
			if live > 0 {
				for key, cache := range codexCacheMap {
					if !cache.Expire.Before(now) {
						compact[key] = cache
					}
				}
			}
			codexCacheMap = compact
			*s = codexCacheSweep{peak: live}
			return
		}
	}
	for key, cache := range codexCacheMap {
		if cache.Expire.Before(now) {
			delete(codexCacheMap, key)
		}
	}

	live := len(codexCacheMap)
	if live == 0 {
		if s.peak > 0 {
			codexCacheMap = make(map[string]CodexCache)
		}
		*s = codexCacheSweep{}
		return
	}

	s.sparse = s.peak >= 1024 && live <= s.peak/8
}

// Called under codexCacheMu. Stop once a rebuild is impossible.
func codexCacheSurvivors(now time.Time, limit int) int {
	live := 0
	for _, cache := range codexCacheMap {
		if !cache.Expire.Before(now) {
			live++
			if live > limit {
				break
			}
		}
	}
	return live
}

// GetCodexCache retrieves a cached entry, returning ok=false if not found or expired.
func GetCodexCache(key string) (CodexCache, bool) {
	cache, ok, err := GetCodexCacheRequired(context.Background(), key)
	if err == nil {
		return cache, ok
	}
	return CodexCache{}, false
}

// GetCodexCacheRequired retrieves a cached entry for request-time paths.
func GetCodexCacheRequired(ctx context.Context, key string) (CodexCache, bool, error) {
	var homeCache CodexCache
	homeMode, found, errGet := homekv.KVGetJSONRequired(ctx, key, &homeCache)
	if homeMode {
		if errGet != nil || !found {
			return CodexCache{}, false, errGet
		}
		if homeCache.Expire.Before(time.Now()) {
			_, _, _ = homekv.KVDelRequired(ctx, key)
			return CodexCache{}, false, nil
		}
		return homeCache, true, nil
	}

	codexCacheCleanupOnce.Do(startCodexCacheCleanup)
	codexCacheMu.RLock()
	cache, ok := codexCacheMap[key]
	codexCacheMu.RUnlock()
	if !ok || cache.Expire.Before(time.Now()) {
		return CodexCache{}, false, nil
	}
	return cache, true, nil
}

// SetCodexCache stores a cache entry.
func SetCodexCache(key string, cache CodexCache) {
	SetCodexCacheBestEffort(context.Background(), key, cache)
}

// SetCodexCacheRequired stores a cache entry for request-time paths.
func SetCodexCacheRequired(ctx context.Context, key string, cache CodexCache) error {
	ttl := time.Until(cache.Expire)
	if ttl <= 0 {
		return nil
	}
	if _, homeMode, _ := homekv.CurrentKVClient(); homeMode {
		_, errSet := homekv.KVSetJSONRequired(ctx, key, cache, ttl)
		return errSet
	}
	codexCacheCleanupOnce.Do(startCodexCacheCleanup)
	codexCacheMu.Lock()
	codexCacheMap[key] = cache
	codexCacheMu.Unlock()
	return nil
}

// SetCodexCacheBestEffort stores a cache entry without failing completed responses.
func SetCodexCacheBestEffort(ctx context.Context, key string, cache CodexCache) bool {
	ttl := time.Until(cache.Expire)
	if ttl <= 0 {
		return false
	}
	if _, homeMode, _ := homekv.CurrentKVClient(); homeMode {
		return homekv.KVSetJSONBestEffort(ctx, key, cache, ttl)
	}
	codexCacheCleanupOnce.Do(startCodexCacheCleanup)
	codexCacheMu.Lock()
	codexCacheMap[key] = cache
	codexCacheMu.Unlock()
	return true
}

// CodexPromptCacheKey builds the Home KV key for a model/user prompt cache.
func CodexPromptCacheKey(modelName string, userScope string) string {
	return "cpa:codex:prompt-cache:" + homekv.HashKeyPart(modelName) + ":" + homekv.HashKeyPart(userScope)
}

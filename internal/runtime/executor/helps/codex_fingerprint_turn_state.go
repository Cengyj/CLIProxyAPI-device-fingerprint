package helps

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	codexTurnStateCapacity = 4096
	codexTurnStateTTL      = 30 * time.Minute
)

type codexTurnStateScope struct {
	caller [32]byte
	owner  [32]byte
}

type codexTurnStateKey struct {
	caller [32]byte
	state  [32]byte
}

type codexTurnStateOrigin struct {
	owner     [32]byte
	shared    bool
	expiresAt time.Time
}

// Exact blobs are independent. An abandoned attempt cannot replace the owner
// of a different blob from the same client session.
type codexTurnStateOrigins struct {
	mu      sync.Mutex
	entries *cache.BoundedLRU[codexTurnStateKey, codexTurnStateOrigin]
	ttl     time.Duration
	now     func() time.Time
}

// The store remains unallocated until enabled OAuth observes an issued blob.
var codexFingerprintTurnStates atomic.Pointer[codexTurnStateOrigins]

func newCodexTurnStateOrigins(capacity int, ttl time.Duration, now func() time.Time) *codexTurnStateOrigins {
	return &codexTurnStateOrigins{
		entries: cache.NewBoundedLRU[codexTurnStateKey, codexTurnStateOrigin](capacity, nil),
		ttl:     ttl, now: now,
	}
}

func codexFingerprintTurnStateScope(ctx context.Context, auth *cliproxyauth.Auth) (codexTurnStateScope, bool) {
	snapshot := fingerprintView(ctx)
	if snapshot == nil || !snapshot.Mode.Capabilities().Enabled || !cliproxyauth.IsCodexFingerprintOAuth(auth) {
		return codexTurnStateScope{}, false
	}
	account, _ := auth.Metadata["account_id"].(string)
	user, _ := auth.Metadata["chatgpt_user_id"].(string)
	account, user = strings.TrimSpace(account), strings.TrimSpace(user)
	scope := codexTurnStateScope{caller: codexIdentityDigest("cliproxyapi:codex-turn-state-caller:v1", APIKeyFromContext(ctx))}
	if account != "" || user != "" {
		scope.owner = codexIdentityDigest("cliproxyapi:codex-turn-state-account:v1", account, user)
		return scope, true
	}
	settings, _ := auth.Metadata["codex_fingerprint"].(map[string]any)
	seed, _ := settings["seed"].(string)
	if seed == "" {
		return codexTurnStateScope{}, false
	}
	// The seed has already been validated during request preparation. Renames,
	// refresh, profile and installation changes do not change this owner.
	scope.owner = codexIdentityDigest("cliproxyapi:codex-turn-state-seed:v1", seed)
	return scope, true
}

func (origins *codexTurnStateOrigins) note(scope codexTurnStateScope, state string) {
	state = strings.Trim(state, " \t")
	if state == "" {
		return
	}
	origins.mu.Lock()
	defer origins.mu.Unlock()
	now := origins.now()
	key := codexTurnStateKey{scope.caller, codexIdentityDigest(state)}
	prior, exists := origins.entries.Get(key)
	shared := exists && now.Before(prior.expiresAt) && (prior.shared || prior.owner != scope.owner)
	origins.entries.Delete(key)
	origins.entries.GetOrAdd(key, func() codexTurnStateOrigin {
		return codexTurnStateOrigin{owner: scope.owner, shared: shared, expiresAt: now.Add(origins.ttl)}
	})
}

func (origins *codexTurnStateOrigins) foreign(scope codexTurnStateScope, state string) bool {
	state = strings.Trim(state, " \t")
	if state == "" {
		return false
	}
	origins.mu.Lock()
	defer origins.mu.Unlock()
	key := codexTurnStateKey{scope.caller, codexIdentityDigest(state)}
	origin, exists := origins.entries.Get(key)
	if !exists {
		return false
	}
	if !origins.now().Before(origin.expiresAt) {
		origins.entries.Delete(key)
		return false
	}
	return !origin.shared && origin.owner != scope.owner
}

func observeCodexTurnState(scope codexTurnStateScope, headers http.Header) {
	for name, values := range headers {
		if !strings.EqualFold(name, "X-Codex-Turn-State") {
			continue
		}
		for _, state := range values {
			if strings.Trim(state, " \t") == "" {
				continue
			}
			origins := codexFingerprintTurnStates.Load()
			if origins == nil {
				candidate := newCodexTurnStateOrigins(codexTurnStateCapacity, codexTurnStateTTL, time.Now)
				codexFingerprintTurnStates.CompareAndSwap(nil, candidate)
				origins = codexFingerprintTurnStates.Load()
			}
			origins.note(scope, state)
		}
	}
}

// ObserveCodexFingerprintTurnState records upstream issuance, not downstream
// delivery. Successful headers can already reach a client that later cancels.
// Rejected responses do not establish an issuer. Two observed issuers of the
// exact same blob make it ambiguous, which preserves compatibility.
func ObserveCodexFingerprintTurnState(ctx context.Context, auth *cliproxyauth.Auth, response *http.Response) {
	if response == nil || (response.StatusCode != http.StatusSwitchingProtocols && (response.StatusCode < 200 || response.StatusCode >= 300)) {
		return
	}
	if scope, ok := codexFingerprintTurnStateScope(ctx, auth); ok {
		observeCodexTurnState(scope, response.Header)
	}
}

// GuardCodexFingerprintTurnState removes only an exactly observed foreign
// value in this caller scope. Unknown, expired and ambiguous values remain
// unchanged. Explicit operator headers are applied afterwards.
func GuardCodexFingerprintTurnState(ctx context.Context, auth *cliproxyauth.Auth, headers http.Header) {
	scope, ok := codexFingerprintTurnStateScope(ctx, auth)
	if !ok {
		return
	}
	origins := codexFingerprintTurnStates.Load()
	if origins == nil {
		return
	}
	for name, values := range headers {
		if !strings.EqualFold(name, "X-Codex-Turn-State") {
			continue
		}
		kept := make([]string, 0, len(values))
		for _, value := range values {
			if !origins.foreign(scope, value) {
				kept = append(kept, value)
			}
		}
		if len(kept) == 0 {
			delete(headers, name)
		} else if len(kept) != len(values) {
			headers[name] = kept
		}
	}
}

type codexTurnStateTransport struct {
	next  http.RoundTripper
	scope codexTurnStateScope
}

func (transport *codexTurnStateTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.next.RoundTrip(request)
	if err == nil && response != nil && response.StatusCode >= 200 && response.StatusCode < 300 {
		observeCodexTurnState(transport.scope, response.Header)
	}
	return response, err
}

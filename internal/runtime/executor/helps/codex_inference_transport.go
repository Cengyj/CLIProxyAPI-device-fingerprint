package helps

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"golang.org/x/net/http2"
)

// Capacity counts resident connection or ALPN entries. Retired active streams
// drain outside the map, and saturation uses caller-owned dedicated connections.
const codexInferencePoolCapacity = 64

var codexDevicePool = codexPool{entries: make(map[[32]byte]*codexPoolEntry)}

type codexPool struct {
	mu      sync.Mutex
	entries map[[32]byte]*codexPoolEntry
	clock   uint64
}

type codexPoolEntry struct {
	key        [32]byte
	publisher  uint64
	generation uint64
	refs       int
	used       uint64
	ready      chan struct{}
	conn       *http2.ClientConn
	retired    bool
	h1         bool
	stop       func()
}

// codexInferenceTransport is created per client; only the bounded connection
// entry survives. It retains no business payload, context, token or auth snapshot.
type codexInferenceTransport struct {
	fresh *utlsRoundTripper
	cfg   *config.Config
	auth  *coreauth.Auth
	proxy string
}

func newCodexInferenceTransport(proxy string, cfg *config.Config, auth *coreauth.Auth) http.RoundTripper {
	return &codexInferenceTransport{fresh: newUtlsRoundTripper(proxy), cfg: cfg, auth: auth, proxy: proxy}
}

func codexTransportAuthFingerprint(auth *coreauth.Auth) [32]byte {
	if auth == nil {
		return [32]byte{}
	}
	inputs := codexIdentityInputs(auth)
	// Active/error status also changes during ordinary request accounting. Only
	// authorization facts belong here; current checks disabled status separately.
	return sha256.Sum256([]byte(fmt.Sprintf("%#v|%d|%d|%s|%s|%t", inputs, auth.RegistrationEpoch, auth.CredentialVersion, auth.ProxyURL, auth.Attributes["base_url"], auth.Disabled)))
}

func (t *codexInferenceTransport) current(ctx context.Context, lifecycle coreauth.InferenceTransportLifecycle, snapshot *CodexIdentitySnapshot, headers http.Header) bool {
	current, found := lifecycle.Lookup(t.auth.ID)
	if !found || current == nil || current.Disabled || current.Status == coreauth.StatusDisabled || codexTransportAuthFingerprint(current) != codexTransportAuthFingerprint(t.auth) {
		return false
	}
	liveCtx := coreauth.WithWebsocketAuthSnapshot(ctx, lifecycle.Lookup)
	return MatchesLiveCodexIdentity(liveCtx, t.cfg, t.auth, headers, snapshot)
}

func (t *codexInferenceTransport) eligibleConfig() bool {
	if t.cfg == nil || t.cfg.ProxyPoolGeneration == 0 {
		return true
	}
	proxyPoolFence.RLock()
	defer proxyPoolFence.RUnlock()
	return proxyPoolFence.current[t.cfg.ProxyPoolPublisher] == t.cfg.ProxyPoolGeneration
}

func (t *codexInferenceTransport) key(req *http.Request, identity *CodexIdentitySnapshot) [32]byte {
	lifecycle, _ := coreauth.InferenceTransportLifecycleFrom(req.Context())
	parts := []string{"Chrome_Auto/default-roots/no-session-cache/v1", lifecycle.Namespace, identity.Binding(), t.auth.ID, strconv.FormatUint(t.auth.RegistrationEpoch, 10), strconv.FormatUint(t.auth.CredentialVersion, 10), t.proxy, req.URL.Scheme, req.URL.Host, req.Header.Get("Authorization")}
	if t.cfg != nil {
		parts = append(parts, strconv.FormatUint(t.cfg.ProxyPoolPublisher, 10), strconv.FormatUint(t.cfg.ProxyPoolGeneration, 10))
	}
	for _, name := range []string{"User-Agent", "Originator", "Version", "OpenAI-Beta", "X-Codex-Beta-Features", "X-Codex-Installation-Id", "Chatgpt-Account-Id"} {
		parts = append(parts, name, req.Header.Get(name))
	}
	var raw strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&raw, "%d:%s", len(part), part)
	}
	return sha256.Sum256([]byte(raw.String()))
}

func (p *codexPool) retireLocked(entry *codexPoolEntry) {
	if entry.retired {
		return
	}
	entry.retired = true
	if p.entries[entry.key] == entry {
		delete(p.entries, entry.key)
	}
	if entry.stop != nil {
		entry.stop()
		entry.stop = nil
	}
	if entry.conn != nil {
		entry.conn.SetDoNotReuse()
		if entry.refs == 0 {
			_ = entry.conn.Close()
		}
	}
}

func (p *codexPool) release(entry *codexPoolEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry.refs--
	if entry.refs == 0 && (entry.retired || entry.conn.State().Closing || entry.conn.State().Closed) {
		p.retireLocked(entry)
		_ = entry.conn.Close()
	}
}

func retireCodexInferencePublisher(publisher uint64) {
	p := &codexDevicePool
	p.mu.Lock()
	defer p.mu.Unlock()
	proxyPoolFence.RLock()
	current := proxyPoolFence.current[publisher]
	proxyPoolFence.RUnlock()
	for _, entry := range p.entries {
		if entry.publisher == publisher && entry.generation != current {
			p.retireLocked(entry)
		}
	}
}

type codexPoolBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
	retire  func()
}

func (b *codexPoolBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.retire()
	}
	return n, err
}

func (b *codexPoolBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}

// RoundTrip calls exactly one HTTP exchange. It never resubmits after a write,
// stream reset, GOAWAY, cancellation or response-body failure.
func (t *codexInferenceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	identity := CodexIdentityFromContext(req.Context())
	lifecycle, managed := coreauth.InferenceTransportLifecycleFrom(req.Context())
	if !managed || t.cfg == nil || t.cfg.ProxyPoolPublisher == 0 || t.cfg.ProxyPoolGeneration == 0 || t.auth == nil || identity == nil || identity.Mode() != config.CodexConvergenceDevice || identity.Binding() == "" || req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/backend-api/codex/responses") {
		return t.fresh.RoundTrip(req)
	}
	if !t.current(req.Context(), lifecycle, identity, req.Header) || !t.eligibleConfig() {
		return nil, fmt.Errorf("codex transport: credential changed before send")
	}
	return t.roundTripScoped(req, identity, lifecycle)
}

func (t *codexInferenceTransport) roundTripScoped(req *http.Request, identity *CodexIdentitySnapshot, lifecycle coreauth.InferenceTransportLifecycle) (*http.Response, error) {
	key := t.key(req, identity)
	p := &codexDevicePool
	for {
		p.mu.Lock()
		p.clock++
		// Admission is the final live lookup before reserving the connection.
		// A structural update committed before this read cannot use an old entry,
		// even if the asynchronous invalidation watcher has not run yet.
		if !t.current(req.Context(), lifecycle, identity, req.Header) || !t.eligibleConfig() {
			p.mu.Unlock()
			return nil, fmt.Errorf("codex transport: credential changed before admission")
		}
		if entry := p.entries[key]; entry != nil {
			if entry.ready != nil {
				ready := entry.ready
				p.mu.Unlock()
				select {
				case <-ready:
					continue
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
			if entry.h1 {
				entry.used = p.clock
				p.mu.Unlock()
				response, err := t.roundTripDedicated(req, identity, lifecycle)
				// A later upstream ALPN upgrade gets a pooled attempt on the
				// next request; this request keeps its dedicated connection.
				if response != nil && response.ProtoMajor == 2 {
					p.mu.Lock()
					p.retireLocked(entry)
					p.mu.Unlock()
				}
				return response, err
			}
			state := entry.conn.State()
			if state.Closed || state.Closing {
				p.retireLocked(entry)
				p.mu.Unlock()
				continue
			}
			if !entry.conn.ReserveNewRequest() {
				p.mu.Unlock()
				return t.roundTripDedicated(req, identity, lifecycle)
			}
			entry.refs++
			entry.used = p.clock
			p.mu.Unlock()
			return codexInferenceExchange(req, entry)
		}
		if len(p.entries) >= codexInferencePoolCapacity {
			var oldest *codexPoolEntry
			for _, candidate := range p.entries {
				if candidate.refs == 0 && candidate.ready == nil && (oldest == nil || candidate.used < oldest.used) {
					oldest = candidate
				}
			}
			if oldest == nil {
				p.mu.Unlock()
				return t.roundTripDedicated(req, identity, lifecycle)
			}
			p.retireLocked(oldest)
		}
		entry := &codexPoolEntry{key: key, used: p.clock, ready: make(chan struct{})}
		if t.cfg != nil {
			entry.publisher = t.cfg.ProxyPoolPublisher
			entry.generation = t.cfg.ProxyPoolGeneration
		}
		changes, unsubscribe := lifecycle.Watch(t.auth.ID)
		watchCtx, cancelWatch := context.WithCancel(context.Background())
		entry.stop = cancelWatch
		p.entries[key] = entry
		p.mu.Unlock()
		go func() {
			defer unsubscribe()
			select {
			case <-watchCtx.Done():
				return
			case <-changes:
				p.mu.Lock()
				p.retireLocked(entry)
				p.mu.Unlock()
			}
		}()
		host := req.URL.Hostname()
		port := req.URL.Port()
		if port == "" {
			port = "443"
		}
		conn, errDial := t.fresh.createConnection(req.Context(), host, net.JoinHostPort(host, port))
		var h2 *http2.ClientConn
		if errDial == nil && conn.ConnectionState().NegotiatedProtocol == "h2" {
			h2, errDial = (&http2.Transport{}).NewClientConn(conn)
		}
		p.mu.Lock()
		stillCurrent := t.current(req.Context(), lifecycle, identity, req.Header) && t.eligibleConfig()
		close(entry.ready)
		entry.ready = nil
		if errDial != nil || !stillCurrent || entry.retired {
			p.retireLocked(entry)
			p.mu.Unlock()
			if conn != nil {
				_ = conn.Close()
			}
			if errDial != nil {
				return nil, errDial
			}
			return nil, fmt.Errorf("codex transport: obsolete connection establishment")
		}
		if h2 == nil {
			entry.h1 = true
			p.mu.Unlock()
			return roundTripUtlsConnection(req, conn)
		}
		entry.conn = h2
		if !h2.ReserveNewRequest() {
			p.retireLocked(entry)
			p.mu.Unlock()
			return nil, fmt.Errorf("codex transport: fresh HTTP/2 connection unavailable")
		}
		entry.refs = 1
		p.mu.Unlock()
		return codexInferenceExchange(req, entry)
	}
}

// Dedicated fallbacks have the same final admission check after TLS as pooled
// dials, so a delayed handshake cannot publish obsolete authorization or config.
func (t *codexInferenceTransport) roundTripDedicated(req *http.Request, identity *CodexIdentitySnapshot, lifecycle coreauth.InferenceTransportLifecycle) (*http.Response, error) {
	host := req.URL.Hostname()
	port := req.URL.Port()
	if port == "" {
		port = "443"
	}
	conn, err := t.fresh.createConnection(req.Context(), host, net.JoinHostPort(host, port))
	if err != nil {
		return nil, err
	}
	codexDevicePool.mu.Lock()
	current := t.current(req.Context(), lifecycle, identity, req.Header) && t.eligibleConfig()
	codexDevicePool.mu.Unlock()
	if !current {
		_ = conn.Close()
		return nil, fmt.Errorf("codex transport: credential or configuration changed before dedicated admission")
	}
	return roundTripUtlsConnection(req, conn)
}

func codexInferenceExchange(req *http.Request, entry *codexPoolEntry) (*http.Response, error) {
	codexBusinessReady(req.Context())
	retire := func() {
		codexDevicePool.mu.Lock()
		codexDevicePool.retireLocked(entry)
		codexDevicePool.mu.Unlock()
	}
	response, err := entry.conn.RoundTrip(req)
	err = codexHTTP2RequestError(err)
	if err != nil {
		retire()
		codexDevicePool.release(entry)
		return nil, err
	}
	if response.Body == nil {
		response.Body = http.NoBody
	}
	response.Body = &codexPoolBody{ReadCloser: response.Body, retire: retire, release: func() {
		if req.Context().Err() != nil {
			retire()
		}
		codexDevicePool.release(entry)
	}}
	return response, nil
}

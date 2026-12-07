package helps

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"golang.org/x/net/http2"
)

func codexPoolTestRequest(t *testing.T) (*http.Request, *codexInferenceTransport, *CodexIdentitySnapshot, coreauth.InferenceTransportLifecycle) {
	t.Helper()
	manager := coreauth.NewManager(nil, nil, nil)
	cfg := identityTestConfig()
	publisher := RegisterProxyPoolPublisher()
	AdvanceProxyPoolGeneration(publisher, cfg)
	t.Cleanup(func() { RetireProxyPoolPublisher(publisher) })
	auth, err := manager.Register(coreauth.WithSkipPersist(t.Context()), identityTestAuth())
	if err != nil {
		t.Fatal(err)
	}
	ctx := manager.WithAuthTransport(t.Context(), auth)
	doc := ojson.NewDocString(`{"input":[]}`)
	identity, err := PrepareCodexIdentity(ctx, cfg, auth, false, http.Header{}, doc.Bytes(), doc)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(WithCodexIdentity(ctx, identity), http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(doc.String()))
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, ok := coreauth.InferenceTransportLifecycleFrom(req.Context())
	if !ok {
		t.Fatal("missing manager transport lifecycle")
	}
	return req, &codexInferenceTransport{cfg: cfg, auth: auth}, identity, lifecycle
}

func TestCodexInferenceFinalAdmissionRejectsCommittedChanges(t *testing.T) {
	for _, change := range []string{"auth", "config", "publisher-shutdown"} {
		t.Run(change, func(t *testing.T) {
			req, tr, identity, lifecycle := codexPoolTestRequest(t)
			if !tr.current(req.Context(), lifecycle, identity, req.Header) || !tr.eligibleConfig() {
				t.Fatal("invalid starting fixture")
			}
			if change == "auth" {
				current, _ := lifecycle.Lookup(tr.auth.ID)
				current.Disabled = true
				original := lifecycle.Lookup
				lifecycle.Lookup = func(id string) (*coreauth.Auth, bool) {
					if id == current.ID {
						return current, true
					}
					return original(id)
				}
			} else if change == "config" {
				next := *tr.cfg
				AdvanceProxyPoolGeneration(tr.cfg.ProxyPoolPublisher, &next)
			} else {
				RetireProxyPoolPublisher(tr.cfg.ProxyPoolPublisher)
			}
			// Enter immediately after the optimistic precheck. No watcher retirement is
			// involved: admission must independently read the committed state.
			if _, err := tr.roundTripScoped(req, identity, lifecycle); err == nil {
				t.Fatal("obsolete request passed final admission")
			}
		})
	}
}

func TestCodexInferenceDelayedSweepKeepsCurrentGeneration(t *testing.T) {
	publisher := RegisterProxyPoolPublisher()
	cfg := identityTestConfig()
	AdvanceProxyPoolGeneration(publisher, cfg)
	t.Cleanup(func() { RetireProxyPoolPublisher(publisher) })
	next := *cfg
	AdvanceProxyPoolGeneration(publisher, &next)
	oldKey, newKey := [32]byte{1}, [32]byte{2}
	oldEntry := &codexPoolEntry{key: oldKey, publisher: publisher, generation: cfg.ProxyPoolGeneration, h1: true}
	newEntry := &codexPoolEntry{key: newKey, publisher: publisher, generation: next.ProxyPoolGeneration, h1: true}
	codexDevicePool.mu.Lock()
	codexDevicePool.entries[oldKey] = oldEntry
	codexDevicePool.entries[newKey] = newEntry
	codexDevicePool.mu.Unlock()
	retireCodexInferencePublisher(publisher)
	codexDevicePool.mu.Lock()
	oldPresent, newPresent := codexDevicePool.entries[oldKey] != nil, codexDevicePool.entries[newKey] == newEntry
	codexDevicePool.mu.Unlock()
	if oldPresent || !newPresent {
		t.Fatalf("old=%t current=%t", oldPresent, newPresent)
	}
	RetireProxyPoolPublisher(publisher)
	codexDevicePool.mu.Lock()
	remaining := codexDevicePool.entries[newKey] != nil
	codexDevicePool.mu.Unlock()
	if remaining {
		t.Fatal("shutdown retained current-generation hint")
	}
}

func TestCodexInferenceRetiredActiveConnectionDrains(t *testing.T) {
	// This low-level ownership test uses real H2 streams; the executor integration
	// test independently covers the real Chrome uTLS handshake and verification.
	client, server := net.Pipe()
	serverDone := make(chan struct{})
	held, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int64
	go func() {
		defer close(serverDone)
		(&http2.Server{}).ServeConn(server, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sends.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "partial")
			w.(http.Flusher).Flush()
			close(held)
			<-release
			_, _ = io.WriteString(w, "completed")
		})})
	}()
	conn, err := (&http2.Transport{}).NewClientConn(client)
	if err != nil {
		t.Fatal(err)
	}
	key := [32]byte{3}
	entry := &codexPoolEntry{key: key, conn: conn, refs: 1}
	codexDevicePool.mu.Lock()
	codexDevicePool.entries[key] = entry
	codexDevicePool.mu.Unlock()
	if !conn.ReserveNewRequest() {
		t.Fatal("fresh H2 reservation rejected")
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://test.invalid/responses", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := codexInferenceExchange(req, entry)
	if err != nil {
		t.Fatal(err)
	}
	<-held
	codexDevicePool.mu.Lock()
	codexDevicePool.retireLocked(entry)
	codexDevicePool.mu.Unlock()
	if conn.State().Closed {
		t.Fatal("retirement killed admitted stream")
	}
	close(release)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err = response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	<-serverDone
	if string(body) != "partialcompleted" || sends.Load() != 1 || !conn.State().Closed {
		t.Fatalf("body=%q sends%d state%+v", body, sends.Load(), conn.State())
	}
}

type codexPoolGateDialer struct {
	entered chan struct{}
	release chan struct{}
	err     error
	calls   atomic.Int64
}

func (d *codexPoolGateDialer) Dial(string, string) (net.Conn, error) { return nil, d.err }
func (d *codexPoolGateDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	d.calls.Add(1)
	close(d.entered)
	<-d.release
	return nil, d.err
}

func TestCodexInferenceCapacityFallbackUsesDedicatedAdmission(t *testing.T) {
	req, tr, identity, lifecycle := codexPoolTestRequest(t)
	failure := errors.New("synthetic dial failure before TLS")
	dialer := &codexPoolGateDialer{entered: make(chan struct{}), release: make(chan struct{}), err: failure}
	tr.fresh = &utlsRoundTripper{dialer: dialer}
	var keys [][32]byte
	codexDevicePool.mu.Lock()
	for i := 0; i < codexInferencePoolCapacity; i++ {
		key := [32]byte{byte(i + 4)}
		keys = append(keys, key)
		codexDevicePool.entries[key] = &codexPoolEntry{key: key, refs: 1, ready: make(chan struct{})}
	}
	codexDevicePool.mu.Unlock()
	t.Cleanup(func() {
		codexDevicePool.mu.Lock()
		for _, key := range keys {
			delete(codexDevicePool.entries, key)
		}
		codexDevicePool.mu.Unlock()
	})
	done := make(chan error, 1)
	go func() { _, err := tr.roundTripScoped(req, identity, lifecycle); done <- err }()
	<-dialer.entered
	close(dialer.release)
	if err := <-done; !errors.Is(err, failure) {
		t.Fatalf("saturation did not use dedicated dial: %v", err)
	}
	if dialer.calls.Load() != 1 {
		t.Fatalf("dial attempts%d", dialer.calls.Load())
	}
}

type codexPoolFixedDialer struct{ address string }

func (d codexPoolFixedDialer) Dial(network, _ string) (net.Conn, error) {
	return net.Dial(network, d.address)
}
func (d codexPoolFixedDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, d.address)
}

func TestCodexInferenceSaturatedLateTLSRejectsObsoleteAuth(t *testing.T) {
	const child = "CLIPROXY_CODEX_SATURATED_TLS_TEST"
	if os.Getenv(child) != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), executable, "-test.run=^TestCodexInferenceSaturatedLateTLSRejectsObsoleteAuth$", "-test.count=1")
		command.Env = append(os.Environ(), child+"=1", "GODEBUG="+os.Getenv("GODEBUG")+",x509usefallbackroots=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated verified-TLS fixture: %v\n%s", err, output)
		}
		return
	}
	certificate := newResumptionTestCertificate(t)
	roots := x509.NewCertPool()
	roots.AddCert(certificate.Leaf)
	x509.SetFallbackRoots(roots)
	entered, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); _, _ = io.WriteString(w, "unexpected") }))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { close(entered); <-release; return nil, nil }}
	server.StartTLS()
	defer server.Close()
	req, tr, identity, lifecycle := codexPoolTestRequest(t)
	req.URL.Host = "api.anthropic.com"
	tr.fresh = &utlsRoundTripper{dialer: codexPoolFixedDialer{server.Listener.Addr().String()}}
	var current atomic.Pointer[coreauth.Auth]
	current.Store(tr.auth.Clone())
	lifecycle.Lookup = func(string) (*coreauth.Auth, bool) { return current.Load().Clone(), true }
	var keys [][32]byte
	codexDevicePool.mu.Lock()
	for i := 0; i < codexInferencePoolCapacity; i++ {
		key := [32]byte{byte(i + 4)}
		keys = append(keys, key)
		codexDevicePool.entries[key] = &codexPoolEntry{key: key, refs: 1, ready: make(chan struct{})}
	}
	codexDevicePool.mu.Unlock()
	t.Cleanup(func() {
		codexDevicePool.mu.Lock()
		for _, key := range keys {
			delete(codexDevicePool.entries, key)
		}
		codexDevicePool.mu.Unlock()
	})
	done := make(chan error, 1)
	go func() { _, err := tr.roundTripScoped(req, identity, lifecycle); done <- err }()
	<-entered
	disabled := tr.auth.Clone()
	disabled.Disabled = true
	current.Store(disabled)
	close(release)
	err := <-done
	if err == nil || coreauth.IsRequestStopError(err) || sends.Load() != 0 {
		t.Fatalf("stale dedicated result err=%v sends%d", err, sends.Load())
	}
}

package helps

import (
	"context"
	stdtls "crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	tls "github.com/refraction-networking/utls"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConvergenceWebsocketTLSHTTP1AndVerification(t *testing.T) {
	for _, trusted := range []bool{true, false} {
		t.Run(map[bool]string{true: "verified", false: "untrusted"}[trusted], func(t *testing.T) {
			hellos := make(chan *stdtls.ClientHelloInfo, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "ok")
			}))
			server.TLS = &stdtls.Config{NextProtos: []string{"h2", "http/1.1"}, GetConfigForClient: func(hello *stdtls.ClientHelloInfo) (*stdtls.Config, error) {
				hellos <- hello
				return nil, nil
			}}
			server.StartTLS()
			t.Cleanup(server.Close)
			target, _ := url.Parse(server.URL)
			conn, errDial := (&net.Dialer{}).DialContext(t.Context(), "tcp", target.Host)
			if errDial != nil {
				t.Fatal(errDial)
			}
			defer func() { _ = conn.Close() }()
			roots := x509.NewCertPool()
			if trusted {
				roots.AddCert(server.Certificate())
			}
			client, errTLS := codexWebsocketTLSConn(conn, &tls.Config{ServerName: "example.com", RootCAs: roots})
			if errTLS != nil {
				t.Fatal(errTLS)
			}
			errHandshake := client.HandshakeContext(t.Context())
			if trusted && errHandshake != nil || !trusted && errHandshake == nil {
				t.Fatalf("verification trusted=%v error=%v", trusted, errHandshake)
			}
			hello := <-hellos
			if hello.ServerName != "example.com" || !reflect.DeepEqual(hello.SupportedProtos, []string{"http/1.1"}) {
				t.Fatalf("WSS ClientHello SNI=%q protocols=%v", hello.ServerName, hello.SupportedProtos)
			}
			if trusted && client.ConnectionState().NegotiatedProtocol != "http/1.1" {
				t.Fatalf("upgrade selected %q", client.ConnectionState().NegotiatedProtocol)
			}
		})
	}
}

func TestCodexConvergenceProxyFailsClosed(t *testing.T) {
	for _, raw := range []string{"bad-proxy", "ftp://127.0.0.1:9", "http://"} {
		t.Run(raw, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.ProxyURL = raw
			if _, errClient := NewCodexConvergedAuthHTTPClient(t.Context(), cfg, nil); errClient == nil {
				t.Fatal("invalid auth proxy fell back to a client")
			}
			if _, errDialer := NewCodexConvergedWebsocketDialer(t.Context(), cfg, nil, "wss://chatgpt.com/backend-api/codex/responses"); errDialer == nil {
				t.Fatal("invalid websocket proxy fell back to a dialer")
			}
		})
	}
}

func TestCodexConvergenceWebsocketSingleCONNECT(t *testing.T) {
	var upgrades, connects atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrades.Add(1)
		upgrader := websocket.Upgrader{}
		conn, errUpgrade := upgrader.Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer func() { _ = conn.Close() }()
		kind, body, errRead := conn.ReadMessage()
		if errRead == nil {
			_ = conn.WriteMessage(kind, body)
		}
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "chatgpt.com:80" {
			t.Errorf("unexpected proxy request: %s %s", r.Method, r.Host)
			w.WriteHeader(400)
			return
		}
		connects.Add(1)
		up, errDial := net.Dial("tcp", target.Host)
		if errDial != nil {
			t.Error(errDial)
			return
		}
		defer func() { _ = up.Close() }()
		down, _, errHijack := w.(http.Hijacker).Hijack()
		if errHijack != nil {
			t.Error(errHijack)
			return
		}
		defer func() { _ = down.Close() }()
		_, _ = io.WriteString(down, "HTTP/1.1 200 Connection Established\r\n\r\n")
		done := make(chan struct{})
		go func() { _, _ = io.Copy(up, down); _ = up.Close(); close(done) }()
		_, _ = io.Copy(down, up)
		_ = down.Close()
		<-done
	}))
	t.Cleanup(proxyServer.Close)
	cfg := &config.Config{}
	cfg.ProxyURL = proxyServer.URL
	dialer, errDialer := NewCodexConvergedWebsocketDialer(t.Context(), cfg, nil, "ws://chatgpt.com/responses")
	if errDialer != nil {
		t.Fatal(errDialer)
	}
	if dialer.Proxy != nil {
		t.Fatal("a second CONNECT layer was configured")
	}
	conn, _, errDial := dialer.DialContext(t.Context(), "ws://chatgpt.com/responses", nil)
	if errDial != nil {
		t.Fatal(errDial)
	}
	defer func() { _ = conn.Close() }()
	if errWrite := conn.WriteMessage(websocket.TextMessage, []byte("probe")); errWrite != nil {
		t.Fatal(errWrite)
	}
	_, body, errRead := conn.ReadMessage()
	if errRead != nil || string(body) != "probe" || connects.Load() != 1 || upgrades.Load() != 1 {
		t.Fatalf("CONNECT/upgrade chain: %d/%d, body=%q, err=%v", connects.Load(), upgrades.Load(), body, errRead)
	}
}

func TestCodexConvergenceProxyCancellationClosesTunnel(t *testing.T) {
	entered, closed := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, errHijack := w.(http.Hijacker).Hijack()
		if errHijack != nil {
			t.Error(errHijack)
			return
		}
		defer func() { _ = conn.Close(); close(closed) }()
		close(entered)
		var one [1]byte
		_, _ = conn.Read(one[:])
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{}
	cfg.ProxyURL = server.URL
	dialer, errDialer := NewCodexConvergedWebsocketDialer(t.Context(), cfg, nil, "wss://chatgpt.com/responses")
	if errDialer != nil {
		t.Fatal(errDialer)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, errDial := dialer.DialContext(ctx, "wss://chatgpt.com/responses", nil)
		done <- errDial
	}()
	<-entered
	cancel()
	if errDial := <-done; errDial == nil || !errors.Is(errDial, context.Canceled) && !strings.Contains(errDial.Error(), "closed network connection") {
		t.Fatalf("canceled proxy handshake returned %v", errDial)
	}
	<-closed
}

func TestCodexConvergenceAuthCONNECTFailureIsPreSend(t *testing.T) {
	var connects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "auth.openai.com:443" {
			t.Errorf("unexpected auth connection request %s %s", r.Method, r.Host)
		}
		connects.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{AuthDir: t.TempDir()}
	cfg.ProxyURL = server.URL
	client, errClient := NewCodexConvergedAuthHTTPClient(t.Context(), cfg, nil)
	if errClient != nil {
		t.Fatal(errClient)
	}
	svc := codexauth.NewCodexAuth(cfg).WithRefreshRequestPolicy("codex_cli_rs/0.200.0", "codex_cli_rs", codexauth.RefreshReasonScheduled, client)
	for i := 0; i < 2; i++ {
		_, errRefresh := svc.RefreshTokens(t.Context(), "synthetic-presend-070")
		if !codexauth.IsRefreshPreSendError(errRefresh) || codexauth.IsRefreshOutcomeUnknown(errRefresh) {
			t.Fatalf("failed CONNECT locked a grant that was never sent: %v", errRefresh)
		}
	}
	if connects.Load() != 2 {
		t.Fatalf("safe pre-send failure did not release the journal: connects=%d", connects.Load())
	}
}

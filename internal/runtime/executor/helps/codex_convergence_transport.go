package helps

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"
	tls "github.com/refraction-networking/utls"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
	"golang.org/x/net/proxy"
)

// codexConvergenceDialer resolves the same credential/config proxy policy for
// auth and WSS. Invalid explicit proxies fail closed. The returned dialer owns
// CONNECT, so its callers must not install a second HTTP proxy layer.
type codexContextDialer interface {
	proxy.Dialer
	proxy.ContextDialer
}

func codexConvergenceDialer(raw string, target *url.URL) (codexContextDialer, error) {
	if strings.TrimSpace(raw) == "" {
		inherited, errProxy := http.ProxyFromEnvironment(&http.Request{URL: target})
		if errProxy != nil {
			return nil, fmt.Errorf("resolve Codex environment proxy: %w", errProxy)
		}
		if inherited != nil {
			raw = inherited.String()
		}
	}
	dialer, _, errBuild := proxyutil.BuildDialer(raw)
	if errBuild != nil {
		return nil, fmt.Errorf("configure Codex proxy: %w", errBuild)
	}
	if dialer == nil {
		dialer = proxy.Direct
	}
	contextDialer, ok := dialer.(codexContextDialer)
	if !ok {
		return nil, fmt.Errorf("Codex proxy does not support context cancellation")
	}
	return contextDialer, nil
}

// NewCodexConvergedAuthHTTPClient reuses the inference Chrome uTLS transport
// for the ordinary OAuth token endpoint. Callers opt in after resolving the
// outer partition's policy; SIWC and off retain their original clients.
func NewCodexConvergedAuthHTTPClient(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth) (*http.Client, error) {
	proxyURL := effectiveProxyURL(ctx, cfg, auth)
	target := &url.URL{Scheme: "https", Host: "auth.openai.com"}
	dialer, errDialer := codexConvergenceDialer(proxyURL, target)
	if errDialer != nil {
		return nil, errDialer
	}
	var transport http.RoundTripper = &codexAuthRoundTripper{transport: &utlsRoundTripper{dialer: dialer}}
	if proxyURL == "" && ctx != nil {
		if injected, ok := ctx.Value("cliproxy.roundtripper").(http.RoundTripper); ok && injected != nil {
			transport = injected
		}
	}
	if cfg != nil && cfg.TLSHandshakeTimeout() > 0 {
		transport = &tlsHandshakeTimeoutRoundTripper{base: transport, timeout: cfg.TLSHandshakeTimeout()}
	}
	return &http.Client{Transport: transport}, nil
}

// The renewal journal must distinguish failed CONNECT/TLS establishment from
// a request whose single-use grant may have been sent. A custom uTLS transport
// performs this part outside net/http, so publish the real connection boundary
// explicitly. Once connected, all uncertain failures remain non-replayable.
type codexAuthRoundTripper struct {
	transport *utlsRoundTripper
}

type codexConnectionContext struct{ context.Context }

func (ctx codexConnectionContext) Value(key any) any {
	value := ctx.Context.Value(key)
	if _, isTrace := value.(*httptrace.ClientTrace); isTrace {
		// A proxy CONNECT writes its own HTTP headers. Those are not token
		// request bytes and must not reach the grant journal's request trace.
		return nil
	}
	return value
}

func (t *codexAuthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	port := req.URL.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(req.URL.Hostname(), port)
	trace := httptrace.ContextClientTrace(req.Context())
	if trace != nil && trace.GetConn != nil {
		trace.GetConn(addr)
	}
	conn, errConnect := t.transport.createConnection(codexConnectionContext{req.Context()}, req.URL.Hostname(), addr)
	if errConnect != nil {
		return nil, errConnect
	}
	if trace != nil && trace.GotConn != nil {
		trace.GotConn(httptrace.GotConnInfo{Conn: conn})
	}
	return roundTripUtlsConnection(req, conn)
}

// NewCodexConvergedWebsocketDialer uses a single context-aware proxy tunnel and
// a Chrome ClientHello restricted to HTTP/1.1. Gorilla owns the upgrade after
// NetDialTLSContext returns; it must not run another TLS or CONNECT handshake.
func NewCodexConvergedWebsocketDialer(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth, wsURL string) (*websocket.Dialer, error) {
	target, errURL := url.Parse(wsURL)
	if errURL != nil || target.Hostname() == "" || (target.Scheme != "ws" && target.Scheme != "wss") {
		return nil, fmt.Errorf("invalid Codex websocket URL")
	}
	if target.Scheme == "wss" {
		target.Scheme = "https"
	} else {
		target.Scheme = "http"
	}
	base, errDialer := codexConvergenceDialer(effectiveProxyURL(ctx, cfg, auth), target)
	if errDialer != nil {
		return nil, errDialer
	}
	dialer := &websocket.Dialer{NetDialContext: base.DialContext, EnableCompression: true}
	dialer.NetDialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, errDial := base.DialContext(ctx, network, addr)
		if errDial != nil {
			return nil, errDial
		}
		tlsConn, errTLS := codexWebsocketTLSConn(conn, &tls.Config{ServerName: target.Hostname()})
		if errTLS != nil {
			_ = conn.Close()
			return nil, errTLS
		}
		if cfg != nil {
			ctx = withTLSHandshakeTimeout(ctx, cfg.TLSHandshakeTimeout())
		}
		handshakeCtx, cancel := handshakeContext(ctx)
		defer cancel()
		if errHandshake := tlsConn.HandshakeContext(handshakeCtx); errHandshake != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("Codex WSS TLS handshake: %w", classifyHandshakeError(ctx, handshakeCtx, errHandshake))
		}
		if negotiated := tlsConn.ConnectionState().NegotiatedProtocol; negotiated != "" && negotiated != "http/1.1" {
			_ = tlsConn.Close()
			return nil, fmt.Errorf("Codex WSS negotiated unsupported protocol %q", negotiated)
		}
		return tlsConn, nil
	}
	return dialer, nil
}

func codexWebsocketTLSConn(conn net.Conn, cfg *tls.Config) (*tls.UConn, error) {
	spec, errSpec := tls.UTLSIdToSpec(tls.HelloChrome_Auto)
	if errSpec != nil {
		return nil, fmt.Errorf("build Codex WSS TLS profile: %w", errSpec)
	}
	extensions := spec.Extensions[:0]
	for _, extension := range spec.Extensions {
		switch typed := extension.(type) {
		case *tls.ALPNExtension:
			typed.AlpnProtocols = []string{"http/1.1"}
		case *tls.ApplicationSettingsExtension, *tls.ApplicationSettingsExtensionNew:
			// Chrome's HTTP/2 ALPS cannot describe an HTTP/1.1 upgrade.
			continue
		}
		extensions = append(extensions, extension)
	}
	spec.Extensions = extensions
	client := tls.UClient(conn, cfg, tls.HelloCustom)
	if errPreset := client.ApplyPreset(&spec); errPreset != nil {
		return nil, fmt.Errorf("apply Codex WSS TLS profile: %w", errPreset)
	}
	return client, nil
}

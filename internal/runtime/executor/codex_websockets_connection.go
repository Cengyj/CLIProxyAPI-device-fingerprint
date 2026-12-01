package executor

import (
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
	log "github.com/sirupsen/logrus"
	"golang.org/x/net/proxy"
)

const (
	codexResponsesWebsocketBetaHeaderValue = "responses_websockets=2026-02-06"
	codexResponsesWebsocketIdleTimeout     = 5 * time.Minute
	codexResponsesWebsocketHandshakeTO     = 30 * time.Second
)

func (e *CodexWebsocketsExecutor) dialCodexWebsocket(ctx context.Context, auth *cliproxyauth.Auth, wsURL string, headers http.Header, protectDial bool) (*websocket.Conn, *websocketConnectionCloser, *http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dialer := newProxyAwareWebsocketDialerForHandshake(ctx, e.cfg, auth, protectDial)
	dialer.HandshakeTimeout = codexResponsesWebsocketHandshakeTO
	dialer.EnableCompression = true
	var stop func() bool
	if protectDial {
		// Gorilla can block reading an HTTP proxy CONNECT or a 101 even
		// after DialContext's caller is cancelled. Watch the raw socket
		// until the handshake ends. SOCKS negotiation uses its own context.
		dial := dialer.NetDialContext
		dialer.NetDialContext = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(dialCtx, network, addr)
			if err == nil {
				stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
			}
			return conn, err
		}
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if stop != nil {
		stop()
	}
	if protectDial && ctx.Err() != nil {
		if conn != nil {
			_ = conn.Close()
		}
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, nil, nil, context.Cause(ctx)
	}
	if err != nil {
		cliproxyexecutor.MarkUpstreamAttempt(ctx)
	}
	closer := newWebsocketConnectionCloser(conn)
	if conn != nil {
		enabled := e.cfg == nil || e.cfg.Codex.WebsocketCompressionEnabled()
		conn.EnableWriteCompression(enabled)
		if enabled {
			// DefaultCompression avoids the fast flate tail path; configuration remains an escape hatch.
			if errSetCompressionLevel := conn.SetCompressionLevel(flate.DefaultCompression); errSetCompressionLevel != nil {
				log.Errorf("set Codex websocket compression level: %v", errSetCompressionLevel)
			}
		}
	}
	return conn, closer, resp, err
}

func writeWebsocketPayloadMessage(provider string, sess *codexWebsocketSession, conn *websocket.Conn, payload []byte, beforeWrite ...func() error) error {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "codex"
	}
	sessionID := ""
	if sess != nil {
		sessionID = sess.sessionID
	}
	sessionKind := sessionObjectKind(sess)
	payloadBytes := len(payload)
	start := time.Now()
	log.Debugf("%s websockets: write payload started session=%s session_object=%s bytes=%d", provider, sessionID, sessionKind, payloadBytes)
	var errSend error
	if sess != nil {
		errSend = sess.writeMessage(conn, websocket.TextMessage, payload, beforeWrite...)
	} else if conn == nil {
		errSend = fmt.Errorf("%s websockets executor: websocket conn is nil", provider)
	} else {
		errSend = conn.WriteMessage(websocket.TextMessage, payload)
	}
	if errSend != nil {
		log.Warnf("%s websockets: write payload failed session=%s session_object=%s bytes=%d duration=%v err=%v", provider, sessionID, sessionKind, payloadBytes, time.Since(start), errSend)
	} else {
		log.Debugf("%s websockets: write payload completed session=%s session_object=%s bytes=%d duration=%v", provider, sessionID, sessionKind, payloadBytes, time.Since(start))
	}
	return errSend
}

func writeCodexWebsocketMessage(sess *codexWebsocketSession, conn *websocket.Conn, payload []byte) error {
	return writeWebsocketPayloadMessage("codex", sess, conn, payload)
}

// Commit the physical socket's identity and frame bookkeeping only after the
// writer has acquired its lock. A failure before that point sent no bytes;
// once it starts, an I/O failure can mean the upstream saw a partial frame.
func writeCodexWebsocketDeviceFrame(ctx context.Context, sess *codexWebsocketSession, conn *websocket.Conn, payload []byte, device codexWebsocketDeviceSnapshot, commit func() error) (bool, error) {
	if !device.policy.Enabled {
		if err := commit(); err != nil {
			return false, err
		}
		return true, writeCodexWebsocketMessage(sess, conn, payload)
	}
	started := false
	err := writeWebsocketPayloadMessage("codex", sess, conn, payload, func() error {
		// The manager callback may block while this attempt is cancelled.
		enabled := cliproxyexecutor.WebsocketAuthEnabled(ctx, device.authID)
		current := sess.registrationsCurrent(conn, device.codexWebsocketRegistration)
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if !current {
			return cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
		if !enabled {
			return fmt.Errorf("websocket credential is no longer enabled")
		}
		if err := commit(); err != nil {
			return err
		}
		started = true
		return nil
	})
	return started, err
}

func writeCodexWebsocketCreate(ctx context.Context, sess *codexWebsocketSession, conn *websocket.Conn, payload []byte, turn helps.CodexInstructionTurn, device codexWebsocketDeviceSnapshot) (helps.CodexInstructionReceipt, bool, error) {
	var receipt helps.CodexInstructionReceipt
	started, err := writeCodexWebsocketDeviceFrame(ctx, sess, conn, payload, device, func() error {
		if device.policy.Enabled && !sess.bindDevice(conn, device) {
			return cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
		receipt = sess.sessionInstructions.Sent(conn, turn)
		cliproxyexecutor.MarkUpstreamAttempt(ctx)
		return nil
	})
	return receipt, started, err
}

func mapCodexWebsocketWriteError(sess *codexWebsocketSession, conn *websocket.Conn, err error) error {
	if err == nil || sess == nil || conn == nil {
		return err
	}
	upstreamErr := sess.upstreamDisconnectError(conn)
	var closeErr *websocket.CloseError
	if !errors.As(upstreamErr, &closeErr) || closeErr.Code != websocket.CloseMessageTooBig {
		return err
	}
	return mapCodexWebsocketReadError(upstreamErr)
}

func shouldRetryCodexWebsocketSend(err error) bool {
	if err == nil {
		return false
	}
	var requestErr cliproxyexecutor.RequestScopedError
	return !errors.As(err, &requestErr) || !requestErr.IsRequestScoped()
}

type codexWebsocketMessageTooBigError struct {
	statusErr
}

func (codexWebsocketMessageTooBigError) IsRequestScoped() bool {
	return true
}

func mapCodexWebsocketReadError(err error) error {
	if err == nil {
		return nil
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) && closeErr.Code == websocket.CloseMessageTooBig {
		return codexWebsocketMessageTooBigError{statusErr: statusErr{
			code: http.StatusRequestEntityTooLarge,
			msg:  `{"error":{"message":"upstream websocket message too big","type":"invalid_request_error","code":"message_too_big"}}`,
		}}
	}
	return err
}

// codexWebsocketTurnTransportError turns a transport loss (EOF, reset, close 1006) into
// the turn error that keeps the downstream websocket open. Status, policy and other
// close codes are returned unchanged and keep ending the downstream socket.
func codexWebsocketTurnTransportError(err error) error {
	if err == nil || cliproxyexecutor.IsUpstreamWebsocketTurnError(err) {
		return err
	}
	var status interface{ StatusCode() int }
	if errors.As(err, &status) && status.StatusCode() != 0 {
		return err
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		if closeErr.Code != websocket.CloseAbnormalClosure {
			return err
		}
	} else if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) &&
		!errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) &&
		!errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, syscall.ECONNABORTED) &&
		!errors.Is(err, syscall.EPIPE) {
		return err
	}
	return &cliproxyexecutor.UpstreamWebsocketTurnError{Cause: err}
}

// codexWebsocketTurnEventID lets a lost turn's error carry the create's event_id.
func codexWebsocketTurnEventID(err error, payload []byte) error {
	var turnErr *cliproxyexecutor.UpstreamWebsocketTurnError
	if !errors.As(err, &turnErr) || turnErr.EventID != "" {
		return err
	}
	withID := *turnErr
	withID.EventID = strings.Clone(ojson.GetBytesNoCopy(payload, "event_id").String())
	return &withID
}

func normalizeCodexWebsocketParallelToolCalls(body []byte, headers http.Header) []byte {
	if !util.IsCodexResponsesLiteRequest(body, headers) {
		return body
	}
	body = helps.SetBoolIfDifferent(body, "parallel_tool_calls", false)
	return body
}

func normalizeCodexWebsocketParallelToolCallsDoc(doc *ojson.Doc, headers http.Header) bool {
	if !isCodexResponsesLiteRequestDoc(doc, headers) {
		return false
	}
	return helps.SetBoolIfDifferentDoc(doc, "parallel_tool_calls", false)
}

func buildCodexWebsocketRequestBody(body []byte) []byte {
	return frameCodexWebsocketRequestBody(helps.SanitizeCodexInputItemIDs(body))
}

// Framing must not normalize the configured business payload.
func frameCodexWebsocketRequestBody(body []byte) []byte {
	if len(body) == 0 {
		return nil
	}
	wsReqBody, errSet := ojson.SetBytes(body, "type", "response.create")
	if errSet == nil && len(wsReqBody) > 0 {
		return wsReqBody
	}
	return body
}

func readCodexWebsocketMessage(ctx context.Context, sess *codexWebsocketSession, conn *websocket.Conn, readCh chan codexWebsocketRead) (int, []byte, error) {
	event := readCodexWebsocketEvent(ctx, sess, conn, readCh)
	return event.msgType, event.payload, event.err()
}

// Duplex consumes the reader's immutable ownership observation alongside the
// wire payload. Other protocols retain the existing message-only contract.
func readCodexWebsocketEvent(ctx context.Context, sess *codexWebsocketSession, conn *websocket.Conn, readCh chan codexWebsocketRead) codexWebsocketRead {
	if conn == nil {
		return websocketReadError(nil, fmt.Errorf("codex websockets executor: websocket conn is nil"))
	}
	if sess == nil {
		_ = conn.SetReadDeadline(time.Now().Add(codexResponsesWebsocketIdleTimeout))
		msgType, payload, errRead := conn.ReadMessage()
		event := websocketReadError(conn, errRead)
		event.msgType, event.payload = msgType, payload
		return event
	}
	if readCh == nil {
		return websocketReadError(nil, fmt.Errorf("codex websockets executor: session read channel is nil"))
	}
	for {
		select {
		case <-ctx.Done():
			return websocketReadError(nil, ctx.Err())
		case ev, ok := <-readCh:
			if !ok {
				return websocketReadError(nil, fmt.Errorf("codex websockets executor: session read channel closed"))
			}
			if ev.outcome != nil {
				ev.outcome.budget.release(cap(ev.payload))
			}
			ev.payload = bytes.TrimSpace(ev.payload)
			if ev.conn != conn {
				continue
			}
			return ev
		}
	}
}

func executionProxyURL(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth) string {
	proxyURL := cliproxyexecutor.RequestProxyURL(ctx)
	if proxyURL == "" && auth != nil {
		proxyURL = strings.TrimSpace(auth.ProxyURL)
	}
	if proxyURL == "" && cfg != nil {
		proxyURL = strings.TrimSpace(cfg.ProxyURL)
	}
	return proxyURL
}

func newProxyAwareWebsocketDialer(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth) *websocket.Dialer {
	return newProxyAwareWebsocketDialerForHandshake(ctx, cfg, auth, false)
}

func newProxyAwareWebsocketDialerForHandshake(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth, protectDial bool) *websocket.Dialer {
	dialer := &websocket.Dialer{
		Proxy:             http.ProxyFromEnvironment,
		HandshakeTimeout:  codexResponsesWebsocketHandshakeTO,
		EnableCompression: true,
		NetDialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}

	proxyURL := executionProxyURL(ctx, cfg, auth)
	if proxyURL == "" {
		return dialer
	}

	setting, errParse := proxyutil.Parse(proxyURL)
	if errParse != nil {
		log.Errorf("codex websockets executor: %v", errParse)
		return dialer
	}

	switch setting.Mode {
	case proxyutil.ModeDirect:
		dialer.Proxy = nil
		return dialer
	case proxyutil.ModeProxy:
	default:
		return dialer
	}

	switch setting.URL.Scheme {
	case "socks5", "socks5h":
		var proxyAuth *proxy.Auth
		if setting.URL.User != nil {
			username := setting.URL.User.Username()
			password, _ := setting.URL.User.Password()
			proxyAuth = &proxy.Auth{User: username, Password: password}
		}
		socksDialer, errSOCKS5 := proxy.SOCKS5("tcp", setting.URL.Host, proxyAuth, proxy.Direct)
		if errSOCKS5 != nil {
			log.Errorf("codex websockets executor: create SOCKS5 dialer failed: %v", errSOCKS5)
			return dialer
		}
		dialer.Proxy = nil
		if contextDialer, ok := socksDialer.(proxy.ContextDialer); ok && protectDial {
			dialer.NetDialContext = contextDialer.DialContext
		} else {
			dialer.NetDialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
				return socksDialer.Dial(network, addr)
			}
		}
	case "http", "https":
		dialer.Proxy = http.ProxyURL(setting.URL)
	default:
		log.Errorf("codex websockets executor: unsupported proxy scheme: %s", setting.URL.Scheme)
	}

	return dialer
}

func buildCodexResponsesWebsocketURL(httpURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(httpURL))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return "", fmt.Errorf("codex websockets executor: unsupported responses websocket URL scheme %q", parsed.Scheme)
	}
	if strings.TrimSpace(parsed.Host) == "" {
		return "", fmt.Errorf("codex websockets executor: responses websocket URL host is empty")
	}
	return parsed.String(), nil
}

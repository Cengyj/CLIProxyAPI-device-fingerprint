package helps

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"golang.org/x/net/http2"
)

type codexBusinessWriteKey struct{}
type codexBusinessWriteState struct{ ready, wrote atomic.Bool }

func codexBusinessReady(ctx context.Context) {
	if state, _ := ctx.Value(codexBusinessWriteKey{}).(*codexBusinessWriteState); state != nil {
		state.ready.Store(true)
	}
}

type codexAmbiguousRequestError struct{ cause error }

func (e *codexAmbiguousRequestError) Error() string         { return e.cause.Error() }
func (e *codexAmbiguousRequestError) Unwrap() error         { return e.cause }
func (e *codexAmbiguousRequestError) IsRequestStop() bool   { return true }
func (e *codexAmbiguousRequestError) IsRequestScoped() bool { return true }

// HasCodexBusinessWrite identifies a device response whose transport
// observed an attempted business write. HTTP status recovery remains unchanged.
func HasCodexBusinessWrite(response *http.Response) bool {
	if response == nil || response.Request == nil {
		return false
	}
	state, _ := response.Request.Context().Value(codexBusinessWriteKey{}).(*codexBusinessWriteState)
	return state != nil && state.wrote.Load()
}
func CodexResponseFailure(response *http.Response, err error) error {
	if err == nil || response == nil || response.StatusCode < 200 || response.StatusCode >= 300 || !HasCodexBusinessWrite(response) {
		return err
	}
	return &codexAmbiguousRequestError{cause: err}
}

type codexReplayGuardTransport struct{ base http.RoundTripper }

func (t *codexReplayGuardTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	identity := CodexIdentityFromContext(request.Context())
	if identity == nil || identity.Mode() != config.CodexConvergenceDevice {
		return t.base.RoundTrip(request)
	}
	state := &codexBusinessWriteState{}
	ctx := context.WithValue(request.Context(), codexBusinessWriteKey{}, state)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { state.ready.Store(true) }, WroteHeaders: func() {
		if state.ready.Load() {
			state.wrote.Store(true)
		}
	}})
	request = request.WithContext(ctx)
	response, err := t.base.RoundTrip(request)
	if err != nil && state.wrote.Load() && !codexRequestDefinitelyUnprocessed(err) {
		return nil, &codexAmbiguousRequestError{cause: err}
	}
	if response != nil {
		response.Request = request
		if response.Body != nil && response.StatusCode >= 200 && response.StatusCode < 300 {
			response.Body = &codexReplayGuardBody{ReadCloser: response.Body, response: response}
		}
	}
	return response, err
}

type codexReplayGuardBody struct {
	io.ReadCloser
	response *http.Response
}

func (b *codexReplayGuardBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = CodexResponseFailure(b.response, err)
	}
	return n, err
}

// The private GOAWAY sentinel is accepted only at our explicit x/net
// ClientConn.RoundTrip boundaries. Generic errors with this text are not trusted.
type codexUnprocessedRequestError struct{ cause error }

func (e *codexUnprocessedRequestError) Error() string { return e.cause.Error() }
func (e *codexUnprocessedRequestError) Unwrap() error { return e.cause }
func codexHTTP2RequestError(err error) error {
	if err != nil && err.Error() == "http2: Transport received Server's graceful shutdown GOAWAY" {
		return &codexUnprocessedRequestError{cause: err}
	}
	return err
}
func codexRequestDefinitelyUnprocessed(err error) bool {
	var unprocessed *codexUnprocessedRequestError
	if errors.As(err, &unprocessed) {
		return true
	}
	var stream http2.StreamError
	return errors.As(err, &stream) && stream.Code == http2.ErrCodeRefusedStream
}

func ProtectCodexResponseBody(response *http.Response) {
	if response == nil || response.Body == nil || response.StatusCode < 200 || response.StatusCode >= 300 || !HasCodexBusinessWrite(response) {
		return
	}
	if _, wrapped := response.Body.(*codexReplayGuardBody); !wrapped {
		response.Body = &codexReplayGuardBody{ReadCloser: response.Body, response: response}
	}
}

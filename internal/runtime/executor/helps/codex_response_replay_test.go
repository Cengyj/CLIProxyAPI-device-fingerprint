package helps

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"golang.org/x/net/http2"
)

type codexReplayTestTransport func(*http.Request) (*http.Response, error)

func (f codexReplayTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type codexReplayTestBody struct{}

func (codexReplayTestBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (codexReplayTestBody) Close() error             { return nil }

func TestCodexReplayGuardWriteAndProtocolEvidence(t *testing.T) {
	const sentinel = "http2: Transport received Server's graceful shutdown GOAWAY"
	for _, tc := range []struct {
		name         string
		ready, write bool
		failure      error
		stop         bool
	}{
		{name: "dial failure", failure: io.ErrUnexpectedEOF},
		{name: "proxy CONNECT is not a business write", write: true, failure: io.ErrUnexpectedEOF},
		{name: "ambiguous business write", ready: true, write: true, failure: io.ErrUnexpectedEOF, stop: true},
		{name: "untrusted same text", ready: true, write: true, failure: errors.New(sentinel), stop: true},
		{name: "known unprocessed GOAWAY", ready: true, write: true, failure: codexHTTP2RequestError(errors.New(sentinel))},
		{name: "explicit refused stream", ready: true, write: true, failure: http2.StreamError{StreamID: 1, Code: http2.ErrCodeRefusedStream}},
		{name: "processed GOAWAY with matching debug", ready: true, write: true, failure: http2.GoAwayError{LastStreamID: 1, ErrCode: http2.ErrCodeNo, DebugData: sentinel}, stop: true},
		{name: "ordinary stream reset", ready: true, write: true, failure: http2.StreamError{StreamID: 1, Code: http2.ErrCodeCancel}, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithCodexIdentity(t.Context(), &CodexIdentitySnapshot{mode: config.CodexConvergenceDevice})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			tr := &codexReplayGuardTransport{base: codexReplayTestTransport(func(r *http.Request) (*http.Response, error) {
				if tc.ready {
					codexBusinessReady(r.Context())
				}
				if tc.write {
					httptrace.ContextClientTrace(r.Context()).WroteHeaders()
				}
				return nil, tc.failure
			})}
			_, err = tr.RoundTrip(req)
			if coreauth.IsRequestStopError(err) != tc.stop {
				t.Fatalf("stop=%t, want%t: %v", coreauth.IsRequestStopError(err), tc.stop, err)
			}
			if !errors.Is(err, tc.failure) {
				t.Fatal("lost original cause")
			}
			if tc.stop {
				var scoped interface{ IsRequestScoped() bool }
				if !errors.As(err, &scoped) || !scoped.IsRequestScoped() {
					t.Fatal("ambiguous request must not invalidate credential")
				}
			}
		})
	}
}

func TestCodexReplayGuardDecodedBodyAndExplicitStatus(t *testing.T) {
	for _, status := range []int{200, 401, 503} {
		ctx := WithCodexIdentity(t.Context(), &CodexIdentitySnapshot{mode: config.CodexConvergenceDevice})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		tr := &codexReplayGuardTransport{base: codexReplayTestTransport(func(r *http.Request) (*http.Response, error) {
			codexBusinessReady(r.Context())
			httptrace.ContextClientTrace(r.Context()).WroteHeaders()
			return &http.Response{StatusCode: status, Header: make(http.Header), Body: codexReplayTestBody{}}, nil
		})}
		response, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		// A decoder may replace the transport body and synthesize its own error.
		response.Body = codexReplayTestBody{}
		ProtectCodexResponseBody(response)
		_, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
		if coreauth.IsRequestStopError(err) != (status == 200) {
			t.Fatalf("status%d error%v", status, err)
		}
		setupErr := CodexResponseFailure(response, errors.New("invalid decoder header"))
		if coreauth.IsRequestStopError(setupErr) != (status == 200) {
			t.Fatalf("decoder setup status%d: %v", status, setupErr)
		}
	}
}

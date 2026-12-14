package executor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexWebsocketUpgradeCooldown(t *testing.T) {
	for _, code := range []int{http.StatusUpgradeRequired, http.StatusUnauthorized, http.StatusTooManyRequests} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("Upgrade") != "websocket" {
					t.Error("unexpected inline HTTP fallback")
				}
				http.Error(w, "fixture", code)
			}))
			defer server.Close()
			executor := NewCodexWebsocketsExecutor(&config.Config{})
			auth := &cliproxyauth.Auth{Provider: "codex", Attributes: map[string]string{
				"api_key": "synthetic", "base_url": server.URL,
			}}
			ctx := cliproxyexecutor.WithDownstreamWebsocket(context.Background())
			req := cliproxyexecutor.Request{Model: "gpt-5-codex", Payload: []byte(`{"model":"gpt-5-codex","input":[]}`)}
			opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
			_, errExecute := executor.Execute(ctx, auth, req, opts)
			opts.Stream = true
			_, errStream := executor.ExecuteStream(ctx, auth, req, opts)
			for name, err := range map[string]error{"execute": errExecute, "stream": errStream} {
				var status interface{ StatusCode() int }
				if !errors.As(err, &status) || status.StatusCode() != code {
					t.Errorf("%s status for %d: %v", name, code, err)
					continue
				}
				var classified interface{ ErrorCode() string }
				lifecycle := errors.As(err, &classified) && classified.ErrorCode() == cliproxyauth.ErrorCodeConnectionLifecycle
				if lifecycle != (code == http.StatusUpgradeRequired) {
					t.Errorf("%s lifecycle = %v for %d", name, lifecycle, code)
				}
				if code == http.StatusUpgradeRequired && err.Error() != "fixture\n" {
					t.Errorf("%s changed upstream body: %q", name, err)
				}
			}
			if requests.Load() != 2 {
				t.Errorf("handshakes = %d, want two", requests.Load())
			}
		})
	}
}

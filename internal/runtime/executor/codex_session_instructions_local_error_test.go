package executor

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexSessionInstructionLocalErrorReentry(t *testing.T) {
	for _, route := range []struct {
		name                string
		ws, stream, compact bool
	}{
		{name: "http"}, {name: "http_stream", stream: true},
		{name: "ws", ws: true}, {name: "ws_stream", ws: true, stream: true},
		{name: "compact_final_marker", compact: true},
	} {
		for _, mode := range []string{"device", "credential_off", "api_key", "siwc"} {
			for _, final := range []bool{false, true} {
				if route.compact && !final {
					// Compact strips the input-only extension and does not load a baseline.
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/final=%t", route.name, mode, final), func(t *testing.T) {
					var sends atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						sends.Add(1)
						w.WriteHeader(http.StatusInternalServerError)
					}))
					t.Cleanup(server.Close)
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
					auth := &coreauth.Auth{ID: t.Name(), Provider: "codex", Attributes: map[string]string{"base_url": server.URL}, Metadata: map[string]any{"access_token": "synthetic-outer", "account_id": "synthetic-account"}}
					switch mode {
					case "credential_off":
						auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
					case "api_key":
						auth.Attributes["api_key"] = "synthetic-api-key"
					case "siwc":
						auth.Metadata["use_siwc"] = true
						auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
					}
					payload := []byte(`{"model":"gpt-5.4","input":"hello","client_metadata":{"cpa_session_instructions":"invalid"}}`)
					message := "cpa_session_instructions must be start or reuse"
					if final {
						payload = []byte(`{"model":"gpt-5.4","input":"hello","instructions":"caller"}`)
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata.cpa_session_instructions": "operator-final"}}}
						message = "outbound payload contains the reserved session instructions marker"
					}
					original := bytes.Clone(payload)
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
					var executor coreauth.ProviderExecutor = NewCodexExecutor(cfg)
					if route.ws {
						executor = NewCodexWebsocketsExecutor(cfg)
					}
					if route.compact {
						opts.Alt = "responses/compact"
					}
					// An earlier device attempt must not leak its context into the
					// current off, API-key, or actual SIWC execution branch.
					ctx := translatorcommon.WithCodexRequestPath(t.Context(), translatorcommon.CodexReferenceHTTP)
					req := core.Request{Model: "gpt-5.4", Payload: payload}
					var err error
					if route.stream {
						_, err = executor.ExecuteStream(ctx, auth, req, opts)
					} else {
						_, err = executor.Execute(ctx, auth, req, opts)
					}
					var status interface{ StatusCode() int }
					if err == nil || !errors.As(err, &status) || status.StatusCode() != 400 || !strings.Contains(err.Error(), message) || sends.Load() != 0 {
						t.Fatalf("wrong preparation boundary: err=%v sends=%d", err, sends.Load())
					}
					wrapped := fmt.Errorf("executor: %w", err)
					wantLocal := mode == "device"
					if codexrequest.IsLocalValidationError(wrapped) != wantLocal || coreauth.IsRequestStopError(wrapped) != wantLocal {
						t.Fatalf("stale attempt policy was reused: mode=%s err=%v", mode, wrapped)
					}
					if !bytes.Equal(original, payload) {
						t.Fatal("executor modified shared input")
					}
				})
			}
		}
	}
}

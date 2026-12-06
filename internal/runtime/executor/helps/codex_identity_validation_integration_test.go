package helps_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func identityValidationReceiver(t *testing.T, ws bool) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var modelSends, handshakes atomic.Int32
	events := []string{
		`{"type":"response.created","response":{"id":"identity_validation","status":"in_progress","output":[]}}`,
		`{"type":"response.completed","response":{"id":"identity_validation","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":0,"total_tokens":1}}}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ws {
			handshakes.Add(1)
			conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if errUpgrade != nil {
				t.Error(errUpgrade)
				return
			}
			defer func() {
				if errClose := conn.Close(); errClose != nil {
					t.Log(errClose)
				}
			}()
			if _, _, errRead := conn.ReadMessage(); errRead != nil {
				t.Error(errRead)
				return
			}
			modelSends.Add(1)
			for _, event := range events {
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(event)); errWrite != nil {
					t.Error(errWrite)
					return
				}
			}
			return
		}
		modelSends.Add(1)
		if _, errRead := io.Copy(io.Discard, r.Body); errRead != nil {
			t.Error(errRead)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			if _, errWrite := fmt.Fprintf(w, "data: %s\n\n", event); errWrite != nil {
				t.Error(errWrite)
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server, &modelSends, &handshakes
}

func identityValidationExecute(t *testing.T, cfg *config.Config, auth *coreauth.Auth, ws, stream bool, payload string, headers http.Header, finalized *int) error {
	t.Helper()
	var executor coreauth.ProviderExecutor = runtimeexecutor.NewCodexExecutor(cfg)
	if ws {
		executor = runtimeexecutor.NewCodexWebsocketsExecutor(cfg)
	}
	opts := core.Options{Stream: stream, SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers,
		Metadata: map[string]any{core.FinalizedResponseFormatCallbackMetadataKey: func(string) { *finalized++ }}}
	req := core.Request{Model: "gpt-5.5", Payload: []byte(payload)}
	if !stream {
		_, errExecute := executor.Execute(t.Context(), auth, req, opts)
		return errExecute
	}
	result, errStream := executor.ExecuteStream(t.Context(), auth, req, opts)
	if errStream != nil {
		return errStream
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			return chunk.Err
		}
	}
	return nil
}

func TestCodexIdentityValidationRejectsBeforeModelSend(t *testing.T) {
	for _, ws := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, scenario := range []string{"original_unknown", "original_tool_nested", "final_unknown", "final_turn_known", "final_missing_subject"} {
				t.Run(fmt.Sprintf("ws=%t/stream=%t/%s", ws, stream, scenario), func(t *testing.T) {
					server, modelSends, handshakes := identityValidationReceiver(t, ws)
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
					auth := &coreauth.Auth{ID: "validation.json", Provider: "codex", Attributes: map[string]string{"base_url": server.URL},
						Metadata: map[string]any{"access_token": "synthetic", "account_id": "account", "chatgpt_user_id": "user"}}
					payload := `{"model":"gpt-5.5","input":"hello"}`
					headers := make(http.Header)
					wantFinalized, reason := 0, "duplicate JSON key"
					switch scenario {
					case "original_unknown":
						payload = `{"model":"gpt-5.5","input":"hello","unknown":1,"unknown":2}`
					case "original_tool_nested":
						payload = `{"model":"gpt-5.5","input":"hello","tools":[{"type":"function","name":"lookup","parameters":{"properties":{"unknown":{"type":"string","type":"number"}}}}]}`
					case "final_turn_known":
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{
							"client_metadata.x-codex-turn-metadata": `{"session_id":"first","session_id":"second"}`,
						}}}
						wantFinalized = 1
					case "final_unknown", "final_missing_subject":
						cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"observer": `{"unknown":1,"unknown":2}`}}}
						wantFinalized = 1
						if scenario == "final_missing_subject" {
							auth.ID = ""
							delete(auth.Metadata, "account_id")
							delete(auth.Metadata, "chatgpt_user_id")
						}
					}
					finalized := 0
					errExecute := identityValidationExecute(t, cfg, auth, ws, stream, payload, headers, &finalized)
					var scoped interface {
						StatusCode() int
						IsRequestScoped() bool
					}
					if !errors.As(errExecute, &scoped) || scoped.StatusCode() != 400 || !scoped.IsRequestScoped() || !strings.Contains(errExecute.Error(), reason) {
						t.Fatalf("expected local request-scoped 400 %q, got %v", reason, errExecute)
					}
					if modelSends.Load() != 0 || handshakes.Load() != 0 || finalized != wantFinalized {
						t.Fatalf("send/finalizer boundary differs: model=%d handshake=%d finalizer=%d want=%d", modelSends.Load(), handshakes.Load(), finalized, wantFinalized)
					}
					t.Logf("component rejection: status=400 model_sends=0 handshakes=0 finalizer_calls=%d", finalized)
				})
			}
		}
	}
}

func TestCodexIdentityValidationAcceptsNormalizedAndOpaqueTurns(t *testing.T) {
	for _, ws := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, scenario := range []string{"original_turn_identity", "original_turn_unknown", "header_turn_identity", "header_turn_unknown", "unused_second_header", "subject_separator", "final_turn_unknown"} {
				t.Run(fmt.Sprintf("ws=%t/stream=%t/%s", ws, stream, scenario), func(t *testing.T) {
					server, modelSends, handshakes := identityValidationReceiver(t, ws)
					cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
					auth := &coreauth.Auth{ID: "validation.json", Provider: "codex", Attributes: map[string]string{"base_url": server.URL},
						Metadata: map[string]any{"access_token": "synthetic", "account_id": "account", "chatgpt_user_id": "user"}}
					payload := `{"model":"gpt-5.5","input":"hello"}`
					headers := make(http.Header)
					switch scenario {
					case "original_turn_identity":
						payload = `{"model":"gpt-5.5","input":"hello","client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"first\",\"session_id\":\"second\"}"}}`
					case "original_turn_unknown":
						payload = `{"model":"gpt-5.5","input":"hello","client_metadata":{"x-codex-turn-metadata":"{\"unknown\":1,\"unknown\":2}"}}`
					case "header_turn_identity":
						headers.Set("X-Codex-Turn-Metadata", `{"session_id":"first","session_id":"second"}`)
					case "header_turn_unknown":
						headers.Set("X-Codex-Turn-Metadata", `{"unknown":1,"unknown":2}`)
					case "unused_second_header":
						headers.Add("X-Codex-Turn-Metadata", `{"session_id":"first"}`)
						headers.Add("X-Codex-Turn-Metadata", `{"session_id":"second","session_id":"third"}`)
					case "subject_separator":
						auth.Metadata["chatgpt_user_id"] = "bad\x1fuser"
					case "final_turn_unknown":
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{
							"client_metadata.x-codex-turn-metadata": `{"unknown":1,"unknown":2}`,
						}}}
					}
					finalized := 0
					errExecute := identityValidationExecute(t, cfg, auth, ws, stream, payload, headers, &finalized)
					wantHandshakes := int32(0)
					if ws {
						wantHandshakes = 1
					}
					if errExecute != nil || modelSends.Load() != 1 || handshakes.Load() != wantHandshakes || finalized != 1 {
						t.Fatalf("accepted input did not complete exactly once: sends=%d handshake=%d finalizer=%d err=%v", modelSends.Load(), handshakes.Load(), finalized, errExecute)
					}
				})
			}
		}
	}
}

func TestCodexIdentityValidationKeepsExcludedRequests(t *testing.T) {
	for _, ws := range []bool{false, true} {
		for _, scope := range []string{"off", "api_key", "actual_siwc", "siwc_credential_original_oauth"} {
			t.Run(fmt.Sprintf("ws=%t/%s", ws, scope), func(t *testing.T) {
				server, modelSends, _ := identityValidationReceiver(t, ws)
				cfg := &config.Config{Codex: config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}}}
				auth := &coreauth.Auth{ID: "validation.json", Provider: "codex", Attributes: map[string]string{"base_url": server.URL},
					Metadata: map[string]any{"access_token": "synthetic", "account_id": "account", "chatgpt_user_id": "user"}}
				headers := make(http.Header)
				switch scope {
				case "off":
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
				case "api_key":
					auth.Attributes["api_key"] = "synthetic-key"
				case "actual_siwc", "siwc_credential_original_oauth":
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc", "client_id": "oaiapp_fixture"}
					if scope == "siwc_credential_original_oauth" {
						headers.Set("User-Agent", "codex_cli_rs/0.154.0")
					}
				}
				finalized := 0
				errExecute := identityValidationExecute(t, cfg, auth, ws, false, `{"model":"gpt-5.5","input":"hello","unknown":1,"unknown":2}`, headers, &finalized)
				if scope == "siwc_credential_original_oauth" {
					if errExecute == nil || !strings.Contains(errExecute.Error(), "duplicate JSON key") || modelSends.Load() != 0 {
						t.Fatalf("SIWC metadata incorrectly skipped original OAuth validation: sends=%d err=%v", modelSends.Load(), errExecute)
					}
				} else if errExecute != nil || modelSends.Load() != 1 || finalized != 1 {
					t.Fatalf("excluded scope changed: sends=%d finalizer=%d err=%v", modelSends.Load(), finalized, errExecute)
				}
			})
		}
	}
}

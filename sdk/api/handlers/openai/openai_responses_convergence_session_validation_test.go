package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type sessionValidationExecutor struct {
	*runtimeexecutor.CodexExecutor
	refreshes atomic.Int32
}

func (e *sessionValidationExecutor) Refresh(_ context.Context, auth *coreauth.Auth) (*coreauth.Auth, error) {
	e.refreshes.Add(1)
	return auth, errors.New("unexpected refresh for local session validation")
}

func newSessionValidationHarness(t *testing.T, cfg *config.Config, auths []*coreauth.Auth, respond func(http.ResponseWriter, *http.Request, int)) (*indexedImageHarness, *sessionValidationExecutor) {
	t.Helper()
	if respond == nil {
		respond = func(w http.ResponseWriter, _ *http.Request, _ int) { writeSessionValidationCompletion(w) }
	}
	h := newIndexedImageHarness(t, cfg, auths, respond)
	executor := &sessionValidationExecutor{CodexExecutor: runtimeexecutor.NewCodexExecutor(cfg)}
	h.manager.RegisterExecutor(executor)
	h.manager.SetRetryConfig(3, 0, 0)
	return h, executor
}

func writeSessionValidationCompletion(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"session-validation-response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered\"}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n")
}

func performSessionValidationRequest(t *testing.T, cfg *config.Config, h *indexedImageHarness, wire []byte, userAgent string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("userApiKey", "synthetic-session-validation-caller")
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Request.Header.Set("Session-Id", t.Name())
	if userAgent != "" {
		ctx.Request.Header.Set("User-Agent", userAgent)
	}
	NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, h.manager)).Responses(ctx)
	return recorder
}

func sessionValidationWire(t *testing.T, payload string, stream bool) []byte {
	t.Helper()
	doc := ojson.NewDocString(payload)
	if err := doc.Set("model", "gpt-5.4"); err != nil {
		t.Fatal(err)
	}
	if err := doc.Set("stream", stream); err != nil {
		t.Fatal(err)
	}
	return doc.Bytes()
}

func assertSessionValidationTerminal(t *testing.T, response *httptest.ResponseRecorder, stream bool) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if stream {
		if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") || strings.Count(response.Body.String(), `"type":"response.completed"`) != 1 || strings.Contains(response.Body.String(), "event: error") || !strings.Contains(response.Body.String(), `"text":"recovered"`) || !strings.Contains(response.Body.String(), `"total_tokens":3`) {
			t.Fatalf("missing successful stream terminal or usage: %s", response.Body.String())
		}
		return
	}
	doc := ojson.NewDoc(response.Body.Bytes())
	if doc.Get("status").String() != "completed" || doc.Get("output.0.content.0.text").String() != "recovered" || doc.Get("usage.total_tokens").Int() != 3 {
		t.Fatalf("missing successful terminal or usage: %s", response.Body.String())
	}
}

func sessionValidationErrorRules() []config.RequestScopedErrorRule {
	return []config.RequestScopedErrorRule{
		{Status: http.StatusBadRequest, Match: []string{"cpa_session_instructions", "session instructions"}, Action: "continue-and-cooldown"},
		{Status: http.StatusConflict, Match: []string{"session instructions"}, Action: "continue-and-cooldown"},
	}
}

func TestCodexDeviceSessionInstructionLocalRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, body, message string
		status              int
	}{
		{"invalid_marker", `{"input":"hello","client_metadata":{"cpa_session_instructions":"invalid"}}`, "cpa_session_instructions must be start or reuse", 400},
		{"empty_start", `{"input":"hello","client_metadata":{"cpa_session_instructions":"start"}}`, "start requires non-empty instructions", 400},
		{"missing_baseline", `{"input":"hello","client_metadata":{"cpa_session_instructions":"reuse"}}`, "session instructions are missing or expired", 409},
		{"final_reserved_marker", `{"input":"hello","audit_inject":true}`, "outbound payload contains the reserved session instructions marker", 400},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				cfg := indexedImageConfig(config.CodexConvergenceDevice)
				cfg.Payload.Default = nil
				cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"audit_inject": true}}}}, Params: map[string]any{"client_metadata.cpa_session_instructions": "operator-final"}})
				cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "prompt_cache_key")
				cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{"codex": sessionValidationErrorRules()}
				auths := []*coreauth.Auth{{Provider: "codex"}, {Provider: "codex"}}
				h, executor := newSessionValidationHarness(t, cfg, auths, nil)
				wire := sessionValidationWire(t, tc.body, stream)
				original := bytes.Clone(wire)
				response := performSessionValidationRequest(t, cfg, h, wire, "")
				message := ojson.GetBytesNoCopy(response.Body.Bytes(), "error.message").String()
				if response.Code != tc.status || !strings.Contains(message, tc.message) || len(h.sent()) != 0 || len(h.selector.selected()) != 1 || executor.refreshes.Load() != 0 {
					t.Fatalf("local input must stop with no send, refresh, or reselection: status=%d sends=%d picks=%v refresh=%d body=%s", response.Code, len(h.sent()), h.selector.selected(), executor.refreshes.Load(), response.Body.String())
				}
				assertBridgeValidationHealthy(t, h, auths)
				valid := sessionValidationWire(t, `{"input":"recovery","instructions":"caller-value","prompt_cache_key":"caller-cache"}`, stream)
				recovery := performSessionValidationRequest(t, cfg, h, valid, "")
				assertSessionValidationTerminal(t, recovery, stream)
				picks, sends := h.selector.selected(), h.sent()
				if len(picks) != 2 || picks[0] != auths[0].ID || picks[1] != auths[0].ID || len(sends) != 1 || executor.refreshes.Load() != 0 {
					t.Fatalf("next valid request lost first healthy credential: picks=%v sends=%d refresh=%d", picks, len(sends), executor.refreshes.Load())
				}
				body := ojson.NewDoc(sends[0].body)
				if body.Get("audit.#").Int() != 1 || body.Get("audit.0").String() != "once" || body.Get("instructions").String() != "operator-final" || body.Get("prompt_cache_key").Exists() || body.Get("client_metadata.cpa_session_instructions").Exists() {
					t.Fatalf("final rules were repeated, restored, or overwritten: %s", sends[0].body)
				}
				if sends[0].path != "/responses" || sends[0].headers.Get("Authorization") != "Bearer fixture-outer" || sends[0].headers.Get("Chatgpt-Account-Id") != "account-indexed" || body.Get("model").String() != "gpt-5.4" {
					t.Fatalf("wrong selected route or account: %s %v %s", sends[0].path, sends[0].headers, sends[0].body)
				}
				assertBridgeValidationHealthy(t, h, auths)
				if !bytes.Equal(original, wire) {
					t.Fatal("local validation modified shared raw input")
				}
			})
		}
	}
}

func TestCodexSessionInstructionSelectedScope(t *testing.T) {
	for _, tc := range []struct {
		name, override, kind, userAgent string
		global                          config.CodexConvergenceMode
		siwc, local                     bool
	}{
		{name: "default_off"},
		{name: "explicit_off", global: config.CodexConvergenceOff},
		{name: "credential_off", global: config.CodexConvergenceDevice, override: "off"},
		{name: "credential_device", global: config.CodexConvergenceOff, override: "device", local: true},
		{name: "global_device", global: config.CodexConvergenceDevice, local: true},
		{name: "api_key", global: config.CodexConvergenceDevice, kind: "api_key"},
		{name: "actual_siwc", global: config.CodexConvergenceDevice, siwc: true},
		{name: "outer_oauth_with_siwc", global: config.CodexConvergenceDevice, siwc: true, userAgent: "codex_cli_rs/0.100.0", local: true},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				cfg := indexedImageConfig(tc.global)
				cfg.Payload = config.PayloadConfig{}
				cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{"codex": sessionValidationErrorRules()}
				first := &coreauth.Auth{Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"}, Metadata: map[string]any{}}
				if tc.override != "" {
					first.Metadata[config.CodexConvergenceMetadataKey] = tc.override
				}
				if tc.kind != "" {
					first.Attributes["auth_kind"] = tc.kind
					first.Attributes["api_key"] = "synthetic-api-key"
				}
				if tc.siwc {
					first.Metadata["use_siwc"] = true
					first.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc-token"}
				}
				// A device candidate must not change the first selected branch.
				second := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{config.CodexConvergenceMetadataKey: "device"}}
				auths := []*coreauth.Auth{first, second}
				h, executor := newSessionValidationHarness(t, cfg, auths, nil)
				response := performSessionValidationRequest(t, cfg, h, sessionValidationWire(t, `{"input":"hello","client_metadata":{"cpa_session_instructions":"invalid"}}`, stream), tc.userAgent)
				if response.Code != 400 || !strings.Contains(response.Body.String(), "cpa_session_instructions must be start or reuse") || len(h.sent()) != 0 || executor.refreshes.Load() != 0 {
					t.Fatalf("wrong local error result: status=%d sends=%d refresh=%d body=%s", response.Code, len(h.sent()), executor.refreshes.Load(), response.Body.String())
				}
				picks := h.selector.selected()
				wantPicks := 2
				if tc.local || tc.kind == "api_key" {
					// OAuth-scoped operator rules do not apply to API keys.
					wantPicks = 1
				}
				if len(picks) != wantPicks || picks[0] != first.ID {
					t.Fatalf("selected mode leaked from candidate pool: picks=%v want=%d", picks, wantPicks)
				}
				if tc.local || tc.kind == "api_key" {
					assertBridgeValidationHealthy(t, h, auths)
				} else {
					stored, _ := h.manager.GetByID(first.ID)
					state := stored.ModelStates["gpt-5.4"]
					if state == nil || !state.Unavailable || state.NextRetryAfter.IsZero() {
						t.Fatalf("excluded branch lost its original configured policy: %+v", state)
					}
				}
			})
		}
	}
}

func TestCodexSessionInstructionSameTextUpstreamPolicy(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			cfg := indexedImageConfig(config.CodexConvergenceDevice)
			cfg.Payload = config.PayloadConfig{}
			cfg.OAuthRequestScopedErrors = map[string][]config.RequestScopedErrorRule{"codex": sessionValidationErrorRules()}
			auths := []*coreauth.Auth{{Provider: "codex"}, {Provider: "codex"}}
			h, executor := newSessionValidationHarness(t, cfg, auths, func(w http.ResponseWriter, _ *http.Request, sequence int) {
				if sequence == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"cpa_session_instructions must be start or reuse"}}`)
					return
				}
				writeSessionValidationCompletion(w)
			})
			response := performSessionValidationRequest(t, cfg, h, sessionValidationWire(t, `{"input":"valid request"}`, stream), "")
			assertSessionValidationTerminal(t, response, stream)
			picks := h.selector.selected()
			if len(h.sent()) != 2 || len(picks) != 2 || picks[0] != auths[0].ID || picks[1] != auths[1].ID || executor.refreshes.Load() != 0 {
				t.Fatalf("real upstream policy did not reselect once: sends=%d picks=%v refresh=%d", len(h.sent()), picks, executor.refreshes.Load())
			}
			stored, _ := h.manager.GetByID(auths[0].ID)
			state := stored.ModelStates["gpt-5.4"]
			if state == nil || !state.Unavailable || state.NextRetryAfter.IsZero() {
				t.Fatalf("same-text real upstream failure lost cooldown: %+v", state)
			}
		})
	}
}

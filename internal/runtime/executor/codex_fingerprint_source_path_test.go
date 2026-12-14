package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The fixture sets SDK and Gin inputs before calling the executor. The receiver
// reads the resulting HTTP request without access to the operation snapshot.
func TestCodexFingerprintLogicalSourceAtHTTPReceiver(t *testing.T) {
	captures := make(chan fingerprintRequestCapture, 1)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	seed, errSeed := uuid.Parse(fingerprintFixtureSeed)
	if errSeed != nil {
		t.Fatal(errSeed)
	}
	const emptyBody = `{"input":[]}`
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintSession, config.CodexFingerprintFull} {
		exec := NewCodexExecutor(fingerprintWebsocketConfig(mode))
		auth := fingerprintExecutorAuth(server.URL)
		for _, tc := range []struct {
			name, optionsSession, requestSession, ginSession, ginAgent string
			headers                                                    http.Header
			body, expectedSession, expectedThread                      string
		}{
			{name: "no-source", body: emptyBody},
			{name: "request-only", requestSession: "req", body: emptyBody, expectedSession: "req"},
			{name: "options-before-request", optionsSession: "opt", requestSession: "req", body: emptyBody, expectedSession: "opt"},
			{name: "gin-claude", ginSession: "s1", ginAgent: "a1", optionsSession: "opt", body: emptyBody, expectedSession: "claude:s1:agent:a1"},
			{name: "claude-header-before-gin", ginSession: "g", ginAgent: "a", headers: http.Header{"X-Claude-Code-Session-Id": {"raw"}}, body: emptyBody, expectedSession: "claude:raw:agent:a"},
			{name: "claude-body", body: `{"input":[],"metadata":{"user_id":"user_fixture_session_dead-beef"}}`, expectedSession: "claude:dead-beef:agent:main"},
			{name: "flat-before-logical", optionsSession: "opt", body: `{"input":[],"client_metadata":{"session_id":"s","thread_id":"t"}}`, expectedSession: "s", expectedThread: "t"},
			{name: "header-priority", headers: http.Header{"Session-Id": {"h"}, "Thread-Id": {"ht"}}, optionsSession: "opt", body: `{"input":[],"client_metadata":{"session_id":"s","thread_id":"t"}}`, expectedSession: "h", expectedThread: "ht"},
			{name: "thread-only-header-embedded", headers: http.Header{"X-Codex-Turn-Metadata": {`{"session_id":"not-a-source","thread_id":"embedded"}`}}, body: emptyBody, expectedThread: "embedded"},
			{name: "thread-only-body-embedded", body: `{"input":[],"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"not-a-source\",\"thread-id\":\"embedded-body\"}"}}`, expectedThread: "embedded-body"},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ginCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				ginCtx.Request.Header.Set(helps.ClaudeCodeSessionHeader, tc.ginSession)
				ginCtx.Request.Header.Set(helps.ClaudeCodeAgentHeader, tc.ginAgent)
				ctx := context.WithValue(t.Context(), "gin", ginCtx)
				req := core.Request{Model: "gpt-6-astra", Payload: []byte(tc.body), Metadata: map[string]any{core.ExecutionSessionMetadataKey: tc.requestSession}}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: tc.headers, OriginalRequest: []byte(tc.body), Metadata: map[string]any{core.ExecutionSessionMetadataKey: tc.optionsSession}}
				if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
					t.Fatal(err)
				}
				got := <-captures
				want := helps.DeriveCodexFingerprintID(seed, "session")
				if mode == config.CodexFingerprintSession {
					if tc.expectedThread != "" {
						want = helps.DeriveCodexFingerprintID(seed, "thread", tc.expectedSession, tc.expectedThread)
					} else if tc.expectedSession != "" {
						want = helps.DeriveCodexFingerprintID(seed, "thread", tc.expectedSession)
					}
				}
				tval := got.headers.Get("Thread-Id")
				if tval != want || got.headers.Get("X-Codex-Window-Id") != want+":0" || ojson.GetBytes(got.body, "client_metadata.x-client-request-id").String() != want {
					t.Fatal("receiver thread/window/request correlation differs from independent input selection")
				}
				record, err := json.Marshal(map[string]any{"mode": mode, "case": tc.name, "credential": auth.ID, "request": map[string]any{"header": tc.headers, "body": tc.body, "execution_context": map[string]any{"source": "controlled-sdk-input", "complete": true, "options_execution_session": tc.optionsSession, "request_execution_session": tc.requestSession, "gin_claude_session": tc.ginSession, "gin_claude_agent": tc.ginAgent}}, "source_session": tc.expectedSession, "source_thread": tc.expectedThread, "installation": got.headers.Get("X-Codex-Installation-Id"), "session": got.headers.Get("Session-Id"), "thread": tval, "window": got.headers.Get("X-Codex-Window-Id"), "turn": ojson.GetBytes(got.body, "client_metadata.turn_id").String(), "started_at": ojson.GetBytes(got.body, "client_metadata.turn_started_at_unix_ms").Int(), "received_body": string(got.body)})
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("SOURCE_RECEIPT %s", record)
			})
		}
	}
}

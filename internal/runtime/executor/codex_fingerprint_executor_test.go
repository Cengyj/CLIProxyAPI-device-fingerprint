package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const fingerprintFixtureSeed = "00112233-4455-6677-8899-aabbccddeeff"

func fingerprintExecutorAuth(baseURL string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{ID: "fingerprint-fixture", Provider: "codex", ProxyURL: "direct", Attributes: map[string]string{"base_url": baseURL}, Metadata: map[string]any{
		"access_token": "synthetic-oauth", "account_id": "synthetic-account",
		// Historical regressions explicitly retain the original projection.
		"codex_fingerprint": map[string]any{"seed": fingerprintFixtureSeed, "algorithm_version": 1, "identity_profile": "legacy-v1"},
	}}
}

type fingerprintRequestCapture struct {
	headers http.Header
	body    []byte
}

func fingerprintCaptureServer(t *testing.T, captures chan<- fingerprintRequestCapture) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Error(errRead)
			return
		}
		captures <- fingerprintRequestCapture{r.Header.Clone(), body}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
	}))
}

func TestCodexFingerprintHTTPModesAndSourceProtocols(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, source := range []sdktranslator.Format{sdktranslator.FormatCodex, sdktranslator.FormatOpenAIResponse, sdktranslator.FormatOpenAI, sdktranslator.FormatClaude} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", mode, source, stream), func(t *testing.T) {
					captures := make(chan fingerprintRequestCapture, 1)
					server := fingerprintCaptureServer(t, captures)
					defer server.Close()
					cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: mode}}, SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
					payload := []byte(`{"model":"gpt-6-astra","input":[],"client_metadata":{"installation_id":"old-i","session-id":"old-s","thread-id":"old-t","window_id":"old-w","turn-id":"old-u","sandbox":{"keep":"未知"}}}`)
					if source == sdktranslator.FormatOpenAI {
						payload = []byte(`{"model":"gpt-6-astra","messages":[{"role":"user","content":"hello"}]}`)
					}
					if source == sdktranslator.FormatClaude {
						payload = []byte(`{"model":"gpt-6-astra","messages":[{"role":"user","content":"hello"}],"max_tokens":32}`)
					}
					headers := http.Header{"Session-Id": {"client-session", "ignored-second"}, "Thread-Id": {"client-thread"}, "User-Agent": {"caller-ua"}, "Version": {"caller-version"}, "Originator": {"caller"}}
					originalHeaders := headers.Clone()
					originalBody := bytes.Clone(payload)
					exec := NewCodexExecutor(cfg)
					req := core.Request{Model: "gpt-6-astra", Payload: payload}
					opts := core.Options{SourceFormat: source, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: headers, OriginalRequest: payload}
					if stream {
						result, err := exec.ExecuteStream(t.Context(), fingerprintExecutorAuth(server.URL), req, opts)
						if err != nil {
							t.Fatal(err)
						}
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								t.Fatal(chunk.Err)
							}
						}
					} else if _, err := exec.Execute(t.Context(), fingerprintExecutorAuth(server.URL), req, opts); err != nil {
						t.Fatal(err)
					}
					got := <-captures
					if got.headers.Get("User-Agent") != helps.CodexFingerprintUserAgent || got.headers.Get("Version") != "0.154.0" || got.headers.Get("Originator") != "codex-tui" {
						t.Fatalf("profile not unified: %v", got.headers)
					}
					installation := got.headers.Get("X-Codex-Installation-Id")
					if installation != "3af1c24f-136d-4612-876a-bf12a2a5a6cd" || ojson.GetBytes(got.body, "client_metadata.x-codex-installation-id").String() != installation {
						t.Fatalf("installation header/body mismatch: %s", got.body)
					}
					if mode.Capabilities().Session {
						session := got.headers.Get("Session-Id")
						thread := got.headers.Get("Thread-Id")
						if session != "b383fc91-7289-4598-adcb-59d7f7554635" || got.headers.Get("session_id") != session || ojson.GetBytes(got.body, "client_metadata.session_id").String() != session || ojson.GetBytes(got.body, "client_metadata.thread_id").String() != thread {
							t.Fatalf("session/thread mismatch: headers=%v body=%s", got.headers, got.body)
						}
						if (thread == session) != mode.Capabilities().CollapseThread {
							t.Fatalf("mode thread contract: mode=%s thread=%s session=%s", mode, thread, session)
						}
						turn, errTurn := uuid.Parse(ojson.GetBytes(got.body, "client_metadata.turn_id").String())
						if errTurn != nil || turn.Version() != 7 {
							t.Fatalf("invalid turn: %s", got.body)
						}
					} else if ojson.GetBytes(got.body, "client_metadata.turn_id").Exists() {
						t.Fatal("device generated a turn")
					}
					if !bytes.Equal(originalBody, payload) || fmt.Sprint(headers) != fmt.Sprint(originalHeaders) {
						t.Fatal("original input mutated")
					}
				})
			}
		}
	}
}

func TestCodexFingerprintHTTPPayloadAndAuthHeadersStayFinal(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			captures := make(chan fingerprintRequestCapture, 1)
			server := fingerprintCaptureServer(t, captures)
			defer server.Close()
			models := []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}
			cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintFull}}, Payload: config.PayloadConfig{
				Override: []config.PayloadRule{{Models: models, Params: map[string]any{"client_metadata.thread_id": "operator-thread", "prompt_cache_key": "operator-cache"}}},
				Filter:   []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata.turn_id", "client_metadata.x-codex-installation-id"}}},
			}}
			auth := fingerprintExecutorAuth(server.URL)
			auth.Attributes["header:User-Agent"] = "operator-agent"
			auth.Attributes["header:Session-Id"] = "$Inbound-Session"
			var finalized atomic.Int32
			req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[]}`), Metadata: map[string]any{core.ExecutionSessionMetadataKey: "logical-session"}}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Inbound-Session": {"operator-session"}}, Metadata: map[string]any{core.FinalizedResponseFormatCallbackMetadataKey: func(string) { finalized.Add(1) }}}
			before := helps.PayloadConfigEvaluationCount()
			if stream {
				result, err := NewCodexExecutor(cfg).ExecuteStream(t.Context(), auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
				}
			} else if _, err := NewCodexExecutor(cfg).Execute(t.Context(), auth, req, opts); err != nil {
				t.Fatal(err)
			}
			got := <-captures
			if got.headers.Get("User-Agent") != "operator-agent" || got.headers.Get("Session-Id") != "operator-session" {
				t.Fatalf("operator headers overwritten: %v", got.headers)
			}
			if ojson.GetBytes(got.body, "client_metadata.thread_id").String() != "operator-thread" || ojson.GetBytes(got.body, "prompt_cache_key").String() != "operator-cache" || ojson.GetBytes(got.body, "client_metadata.turn_id").Exists() || ojson.GetBytes(got.body, "client_metadata.x-codex-installation-id").Exists() {
				t.Fatalf("payload was changed after rules: %s", got.body)
			}
			if finalized.Load() != 1 || helps.PayloadConfigEvaluationCount()-before != 1 {
				t.Fatal("payload rules evaluated more than once")
			}
		})
	}
}

func TestCodexFingerprintHTTPRetryScopeAndCredentialSwitch(t *testing.T) {
	captures := make(chan fingerprintRequestCapture, 5)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintFull}}}
	auth := fingerprintExecutorAuth(server.URL)
	ctx := core.WithCodexFingerprintOperation(t.Context(), &core.CodexFingerprintOperation{})
	req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[],"client_metadata":{"installation_id":"original-installation"}}`)}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"original-session"}, "Thread-Id": {"original-thread"}}}
	var firstTurn string
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := NewCodexExecutor(cfg).Execute(ctx, auth, req, opts); err != nil {
			t.Fatal(err)
		}
		got := <-captures
		turn := ojson.GetBytes(got.body, "client_metadata.turn_id").String()
		if attempt == 0 {
			firstTurn = turn
		} else if turn != firstTurn {
			t.Fatal("same-credential retry changed turn")
		}
	}
	other := auth.Clone()
	other.ID = "other-credential"
	other.Metadata["codex_fingerprint"] = map[string]any{"seed": "11223344-5566-7788-99aa-bbccddeeff00", "algorithm_version": 1}
	if _, err := NewCodexExecutor(cfg).Execute(ctx, other, req, opts); err != nil {
		t.Fatal(err)
	}
	otherCapture := <-captures
	if ojson.GetBytes(otherCapture.body, "client_metadata.turn_id").String() == firstTurn || otherCapture.headers.Get("X-Codex-Installation-Id") == "3af1c24f-136d-4612-876a-bf12a2a5a6cd" {
		t.Fatal("credential identities leaked across retry")
	}
	apiKey := &cliproxyauth.Auth{ID: "api-key", Provider: "codex", ProxyURL: "direct", Attributes: map[string]string{"api_key": "synthetic-key", "base_url": server.URL}}
	if _, err := NewCodexExecutor(cfg).Execute(ctx, apiKey, req, opts); err != nil {
		t.Fatal(err)
	}
	negative := <-captures
	if negative.headers.Get("X-Codex-Installation-Id") != "" || ojson.GetBytes(negative.body, "client_metadata.turn_id").Exists() || ojson.GetBytes(negative.body, "client_metadata.installation_id").String() != "original-installation" {
		t.Fatal("OAuth snapshot contaminated API key execution")
	}
}

func TestCodexFingerprintDuplicateInputDoesNotSendOrCoolCredential(t *testing.T) {
	captures := make(chan fingerprintRequestCapture, 1)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}}
	exec := NewCodexExecutor(cfg)
	auth := fingerprintExecutorAuth(server.URL)
	_, err := exec.Execute(context.Background(), auth, core.Request{Model: "gpt-6-astra", Payload: []byte(`{"client_metadata":{"session_id":"first","session_id":"second"},"input":[]}`)}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse})
	status, ok := err.(core.StatusError)
	if !ok || status.StatusCode() != 400 {
		t.Fatalf("duplicate error=%v", err)
	}
	scoped, ok := err.(core.RequestScopedError)
	if !ok || !scoped.IsRequestScoped() {
		t.Fatal("ambiguous input may cool credential")
	}
	select {
	case <-captures:
		t.Fatal("ambiguous duplicate input was sent")
	default:
	}
}

func TestCodexFingerprintModelHeadersRemainExplicitFinalValues(t *testing.T) {
	const model = "gpt-fingerprint-operator-model"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{
		"User-Agent": "model-operator-agent", "Originator": "model-operator", "Version": "model-version",
		"X-Codex-Installation-Id": "model-installation", "Session-Id": "model-session", "Thread-Id": "model-thread",
	}}}})
	t.Cleanup(func() { reg.UnregisterClient(t.Name()) })
	for _, transport := range []string{"http", "websocket"} {
		t.Run(transport, func(t *testing.T) {
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintFull)
			auth := fingerprintExecutorAuth("http://127.0.0.1")
			auth.Attributes["header:User-Agent"] = "auth-operator-agent"
			req := core.Request{Model: model, Payload: []byte(`{"input":[]}`)}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
			var headers http.Header
			if transport == "http" {
				captures := make(chan fingerprintRequestCapture, 1)
				server := fingerprintCaptureServer(t, captures)
				defer server.Close()
				auth.Attributes["base_url"] = server.URL
				if _, err := NewCodexExecutor(cfg).Execute(t.Context(), auth, req, opts); err != nil {
					t.Fatal(err)
				}
				headers = (<-captures).headers
			} else {
				prepared, err := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(t.Context(), auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				headers = prepared.wsHeaders
			}
			for name, want := range registry.ModelOverrideHeaders(model) {
				if headers.Get(name) != want {
					t.Fatalf("%s=%q, want explicit %q", name, headers.Get(name), want)
				}
			}
		})
	}

	// Reapplying explicit values after the profile must not invoke the legacy
	// Mac-UA implicit-session generator, including when an operator clears S.
	reg.RegisterClient(t.Name()+"-clear", "codex", []*registry.ModelInfo{{ID: model + "-clear", Config: &registry.ModelConfig{OverrideHeader: map[string]string{"User-Agent": helps.CodexFingerprintUserAgent, "Session-Id": ""}}}})
	t.Cleanup(func() { reg.UnregisterClient(t.Name() + "-clear") })
	headers := http.Header{"Session-Id": {"old-session"}}
	ctx := helps.WithCodexFingerprintSnapshot(t.Context(), &helps.CodexFingerprintSnapshot{Mode: config.CodexFingerprintDevice})
	if err := helps.FinalizeCodexFingerprintHeaders(ctx, headers, nil, nil, model+"-clear", helps.CodexResponses, nil); err != nil {
		t.Fatal(err)
	}
	if codexSessionHeaderValue(headers) != "" {
		t.Fatal("final operator values triggered implicit session generation")
	}
}

func TestCodexFingerprintSDK426FallbackKeepsTurnSnapshot(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			captures := make(chan fingerprintRequestCapture, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Error(errRead)
					return
				}
				captures <- fingerprintRequestCapture{r.Header.Clone(), body}
				if r.Header.Get("Upgrade") == "websocket" {
					w.WriteHeader(http.StatusUpgradeRequired)
					_, _ = io.WriteString(w, `{"error":{"message":"synthetic SDK fallback"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_sdk_fallback\",\"status\":\"completed\",\"output\":[]}}\n\n")
			}))
			defer server.Close()
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
			auth := fingerprintExecutorAuth(server.URL)
			// This existing SDK path is distinct from the public AutoExecutor,
			// whose downstream-WS condition makes HTTP fallback inapplicable.
			exec := NewCodexWebsocketsExecutor(cfg)
			req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[]}`)}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"sdk-session"}, "Thread-Id": {"sdk-thread"}, "X-Codex-Turn-Metadata": {`{"turn_id":"old"}`}}}
			if stream {
				result, err := exec.ExecuteStream(t.Context(), auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
				}
			} else if _, err := exec.Execute(t.Context(), auth, req, opts); err != nil {
				t.Fatal(err)
			}
			ws := <-captures
			httpRequest := <-captures
			firstTurn := ojson.Get(ws.headers.Get("X-Codex-Turn-Metadata"), "turn_id").String()
			if firstTurn == "" || firstTurn == "old" || ojson.Get(httpRequest.headers.Get("X-Codex-Turn-Metadata"), "turn_id").String() != firstTurn || ojson.GetBytes(httpRequest.body, "client_metadata.turn_id").String() != firstTurn {
				t.Fatal("SDK 426 fallback created another turn or leaked source identity")
			}
		})
	}
}

package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func isolationPathHeaders() http.Header {
	return http.Header{"Session-Id": {"source-s"}, "Thread-Id": {"source-t"}, "X-Codex-Window-Id": {"source-t:0"}, "X-Client-Request-Id": {"source-request"}}
}

func isolationPathExecute(t *testing.T, ctx context.Context, exec *CodexExecutor, auth *cliproxyauth.Auth, req core.Request, opts core.Options, stream bool) {
	t.Helper()
	if !stream {
		if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
			t.Fatal(err)
		}
		return
	}
	result, err := exec.ExecuteStream(ctx, auth, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
	}
}

func TestCodexFingerprintIsolationHTTPPathProjections(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, path := range []struct {
			name, body string
			source     sdktranslator.Format
			stream     bool
		}{
			{"responses-json", `{"input":[],"prompt_cache_key":"shared-cache"}`, sdktranslator.FormatOpenAIResponse, false},
			{"responses-sse", `{"input":[],"prompt_cache_key":"shared-cache"}`, sdktranslator.FormatOpenAIResponse, true},
			{"chat-json", `{"messages":[{"role":"user","content":"hello"}],"prompt_cache_key":"shared-cache"}`, sdktranslator.FormatOpenAI, false},
			{"messages-sse", `{"messages":[{"role":"user","content":"hello"}],"max_tokens":32,"prompt_cache_key":"shared-cache"}`, sdktranslator.FormatClaude, true},
			{"gemini-json", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"prompt_cache_key":"shared-cache"}`, sdktranslator.FormatGemini, false},
		} {
			t.Run(string(mode)+"/"+path.name, func(t *testing.T) {
				captures := make(chan fingerprintRequestCapture, 1)
				server := fingerprintCaptureServer(t, captures)
				defer server.Close()
				auth := isolationAuth(server.URL)
				exec := NewCodexExecutor(fingerprintWebsocketConfig(mode))
				body := []byte(path.body)
				opts := core.Options{SourceFormat: path.source, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: isolationPathHeaders(), OriginalRequest: body}
				isolationPathExecute(t, usage.WithAPIKey(t.Context(), "caller-a"), exec, auth, core.Request{Model: "gpt-6-astra", Payload: body}, opts, path.stream)
				got := <-captures
				if ojson.GetBytes(got.body, "prompt_cache_key").Str != "9bc3cd56-b8e7-4d43-8f7b-e1f16b35abbb" || got.headers.Get("Conversation_id") != "ed992abc4d95b7b9" {
					t.Fatalf("source/namespace projection differs: headers=%v body=%s", got.headers, got.body)
				}
				if got.headers.Get("X-Codex-Installation-Id") != "3af1c24f-136d-4612-876a-bf12a2a5a6cd" || got.headers.Get("User-Agent") != helps.CodexFingerprintUserAgent {
					t.Fatal("source bridge bypassed the selected OAuth device/application profile")
				}
				if mode == config.CodexFingerprintDevice {
					if got.headers.Get("Session_id") != "ed992abc4d95b7b9" || got.headers.Get("Session-Id") != "" || got.headers.Get("Thread-Id") != "" || got.headers.Get("X-Client-Request-Id") != "" {
						t.Fatal("device HTTP canonical association or legacy carrier cleanup differs")
					}
					if ojson.GetBytes(got.body, "client_metadata.session_id").Str != "567aa381-2fc1-4691-bdfe-be2f44ca2446" || ojson.GetBytes(got.body, "client_metadata.thread_id").Str != "84f33f76-cddc-4d2b-9ae6-617690679841" || ojson.GetBytes(got.body, "client_metadata.turn_id").Exists() {
						t.Fatal("device lost existing source identities or invented a logical turn")
					}
				} else {
					thread := "7159c074-be05-41d3-8ac9-ec09e27bcf34"
					if mode == config.CodexFingerprintFull {
						thread = "b383fc91-7289-4598-adcb-59d7f7554635"
					}
					if got.headers.Get("Session_id") != "b383fc91-7289-4598-adcb-59d7f7554635" || got.headers.Get("Thread-Id") != thread || ojson.GetBytes(got.body, "client_metadata.thread_id").Str != thread || ojson.GetBytes(got.body, "client_metadata.x-client-request-id").Str != thread || ojson.GetBytes(got.body, "client_metadata.x-codex-window-id").Str != thread+":0" {
						t.Fatalf("bridge cross-carrier identity mismatch: %s", got.body)
					}
					turn, err := uuid.Parse(ojson.GetBytes(got.body, "client_metadata.turn_id").Str)
					if err != nil || turn.Version() != 7 {
						t.Fatalf("logical turn missing: %s", got.body)
					}
				}
			})
		}
	}
}

func TestCodexFingerprintIsolationRestrictedAndTypedCache(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, endpoint := range []string{"responses", "compact", "siwc"} {
			for _, cache := range []string{`null`, `9007199254740993`, `false`, `[]`, `""`} {
				t.Run(fmt.Sprintf("%s/%s/cache=%s", mode, endpoint, cache), func(t *testing.T) {
					captures := make(chan fingerprintRequestCapture, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
							return
						}
						captures <- fingerprintRequestCapture{r.Header.Clone(), body}
						if endpoint == "compact" {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"resp_compact","object":"response.compaction","output":[]}`)
						} else {
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_typed\",\"status\":\"completed\",\"output\":[]}}\n\n")
						}
					}))
					defer server.Close()
					auth := isolationAuth(server.URL)
					if endpoint == "siwc" {
						auth.Metadata["use_siwc"] = true
						auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
					}
					body := []byte(`{"input":[],"prompt_cache_key":` + cache + `}`)
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body}
					if endpoint == "compact" {
						opts.Alt = "responses/compact"
					}
					isolationPathExecute(t, usage.WithAPIKey(t.Context(), "caller-a"), NewCodexExecutor(fingerprintWebsocketConfig(mode)), auth, core.Request{Model: "gpt-6-astra", Payload: body}, opts, false)
					got := <-captures
					wantCache := cache
					if endpoint == "compact" {
						wantCache = ""
					}
					if ojson.GetBytes(got.body, "prompt_cache_key").Raw != wantCache || got.headers.Get("Conversation_id") != "" {
						t.Fatalf("typed cache became an association ID: headers=%v body=%s", got.headers, got.body)
					}
					if endpoint != "responses" && ojson.GetBytes(got.body, "client_metadata").Exists() {
						t.Fatal("restricted endpoint synthesized metadata")
					}
					if endpoint == "siwc" && got.headers.Get("Authorization") != "Bearer synthetic-siwc" {
						t.Fatal("SIWC credential selection changed")
					}
				})
			}
		}
	}
}

func TestCodexFingerprintIsolationWSCallerAndContinuation(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			server, captures := fingerprintWebsocketServer(t)
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(mode))
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			auth := isolationAuth(server.URL)
			defer exec.CloseExecutionSession("owner-a")
			defer exec.CloseExecutionSession("owner-b")
			send := func(caller, owner, previous string, stream bool) fingerprintWebsocketCapture {
				t.Helper()
				doc := ojson.NewDocString(`{"input":[],"prompt_cache_key":"shared-cache","client_metadata":{"session_id":"source-s","thread_id":"source-t"}}`)
				if previous != "" {
					if err := doc.Set("previous_response_id", previous); err != nil {
						t.Fatal(err)
					}
				}
				payload := doc.Bytes()
				ctx := core.WithDownstreamWebsocket(usage.WithAPIKey(t.Context(), caller))
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: isolationPathHeaders(), OriginalRequest: payload, Metadata: map[string]any{core.ExecutionSessionMetadataKey: owner}}
				req := core.Request{Model: "gpt-6-astra", Payload: payload, Metadata: map[string]any{core.ExecutionSessionMetadataKey: owner}}
				if stream {
					result, err := exec.ExecuteStream(ctx, auth.Clone(), req, opts)
					if err != nil {
						t.Fatal(err)
					}
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
					}
				} else if _, err := exec.Execute(ctx, auth.Clone(), req, opts); err != nil {
					t.Fatal(err)
				}
				return <-captures
			}
			first := send("caller-a", "owner-a", "", false)
			second := send("caller-a", "owner-a", first.responseID, true)
			other := send("caller-b", "owner-b", "", false)
			if first.connection != second.connection || other.connection == first.connection || ojson.GetBytes(second.body, "previous_response_id").Str != first.responseID || first.responseID == other.responseID {
				t.Fatal("WS continuation or independent execution ownership differs")
			}
			cache := func(c fingerprintWebsocketCapture) string { return ojson.GetBytes(c.body, "prompt_cache_key").Str }
			if cache(first) != "9bc3cd56-b8e7-4d43-8f7b-e1f16b35abbb" || cache(first) != cache(second) || cache(first) == cache(other) || first.headers.Get("Conversation_id") != "ed992abc4d95b7b9" || first.headers.Get("Conversation_id") == other.headers.Get("Conversation_id") {
				t.Fatalf("WS cache/handshake caller isolation differs: first=%v body=%s", first.headers, first.body)
			}
			if mode != config.CodexFingerprintDevice {
				firstTurn := ojson.GetBytes(first.body, "client_metadata.turn_id").Str
				secondTurn := ojson.GetBytes(second.body, "client_metadata.turn_id").Str
				if firstTurn == "" || secondTurn == firstTurn || ojson.GetBytes(first.body, "client_metadata.thread_id").Str != ojson.GetBytes(second.body, "client_metadata.thread_id").Str {
					t.Fatal("new create changed stable thread or reused its prior turn")
				}
			}
		})
	}
}

func TestCodexFingerprintIsolationFinalPayloadAndHeaderOverrides(t *testing.T) {
	const model = "gpt-r6-isolated-operator"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"User-Agent": "model-agent", "Session_id": "model-session", "Conversation_id": "model-conversation"}}}})
	t.Cleanup(func() { reg.UnregisterClient(t.Name()) })
	for _, path := range []string{"http", "websocket"} {
		for _, filterCache := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/filter_cache=%t", path, filterCache), func(t *testing.T) {
				cfg := fingerprintWebsocketConfig(config.CodexFingerprintFull)
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}, Params: map[string]any{"prompt_cache_key": "payload-final", "audit.-1": "once"}}}
				filters := []string{"client_metadata"}
				if filterCache {
					filters = append(filters, "prompt_cache_key")
				}
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}, Params: filters}}
				var got fingerprintRequestCapture
				payload := []byte(`{"input":[],"prompt_cache_key":"shared-cache"}`)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: isolationPathHeaders(), OriginalRequest: payload}
				if path == "http" {
					captures := make(chan fingerprintRequestCapture, 1)
					server := fingerprintCaptureServer(t, captures)
					defer server.Close()
					auth := isolationAuth(server.URL)
					auth.Attributes["header:User-Agent"] = "auth-agent"
					auth.Attributes["header:Session_id"] = "auth-session"
					isolationPathExecute(t, usage.WithAPIKey(t.Context(), "caller-a"), NewCodexExecutor(cfg), auth, core.Request{Model: model, Payload: payload}, opts, true)
					got = <-captures
				} else {
					server, captures := fingerprintWebsocketServer(t)
					defer server.Close()
					exec := NewCodexWebsocketsExecutor(cfg)
					auth := isolationAuth(server.URL)
					auth.Attributes["header:User-Agent"] = "auth-agent"
					auth.Attributes["header:Session_id"] = "auth-session"
					if _, err := exec.Execute(core.WithDownstreamWebsocket(usage.WithAPIKey(t.Context(), "caller-a")), auth, core.Request{Model: model, Payload: payload}, opts); err != nil {
						t.Fatal(err)
					}
					wire := <-captures
					got = fingerprintRequestCapture{wire.headers, wire.body}
				}
				if got.headers.Get("User-Agent") != "model-agent" || got.headers.Get("Session_id") != "model-session" || got.headers.Get("Conversation_id") != "model-conversation" {
					t.Fatalf("final operator headers were projected again: %v", got.headers)
				}
				if ojson.GetBytes(got.body, "client_metadata").Exists() || ojson.GetBytes(got.body, "audit").Raw != `["once"]` {
					t.Fatalf("filter or single final evaluation failed: %s", got.body)
				}
				cache := ojson.GetBytes(got.body, "prompt_cache_key")
				if filterCache && cache.Exists() || !filterCache && cache.Str != "payload-final" {
					t.Fatalf("final cache was recovered or namespaced after the user rule: %s", got.body)
				}
			})
		}
	}
}

func TestCodexFingerprintIsolationCompressionRetryFinalHeaders(t *testing.T) {
	captures := make(chan fingerprintRequestCapture, 2)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("Content-Encoding") == "zstd" {
			decoder, err := zstd.NewReader(nil)
			if err != nil {
				t.Error(err)
				return
			}
			body, err = decoder.DecodeAll(body, nil)
			decoder.Close()
			if err != nil {
				t.Error(err)
				return
			}
		}
		captures <- fingerprintRequestCapture{r.Header.Clone(), body}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_retry\",\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	defer server.Close()
	local, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		mapped := req.Clone(req.Context())
		mapped.URL.Scheme, mapped.URL.Host, mapped.Host = local.Scheme, local.Host, local.Host
		return http.DefaultTransport.RoundTrip(mapped)
	})
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	cfg.Codex.UpstreamRequestCompression = true
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}, Params: map[string]any{"audit.-1": "once"}}}
	auth := isolationAuth("")
	delete(auth.Attributes, "base_url")
	auth.Attributes["header:Session_id"] = "operator-session"
	auth.Attributes["header:Conversation_id"] = "operator-conversation"
	body := []byte(`{"input":[{"role":"user","content":"` + strings.Repeat("compressible input ", 400) + `"}],"prompt_cache_key":"shared-cache"}`)
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Headers: isolationPathHeaders()}
	req := core.Request{Model: "gpt-6-astra", Payload: body}
	ctx := core.WithCodexFingerprintOperation(usage.WithAPIKey(t.Context(), "caller-a"), &core.CodexFingerprintOperation{})
	ctx, err = helps.PrepareCodexFingerprint(ctx, cfg, auth, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx = helps.WithPayloadFinalizer(ctx, helps.NewPayloadFinalizer(cfg, "codex", req.Model, "codex", "", body, req, opts, auth))
	exec := NewCodexExecutor(cfg)
	upstreamRequest, finalized, err := exec.cacheHelper(ctx, opts.SourceFormat, "https://chatgpt.com/backend-api/codex/responses", req, body, auth, opts.Headers)
	if err != nil {
		t.Fatal(err)
	}
	var headerPreparations atomic.Int32
	prepareHeaders := func(request *http.Request) {
		headerPreparations.Add(1)
		applyCodexHeaders(request, auth, "synthetic-oauth", true, cfg, opts.Headers)
	}
	finalizeHeaders := func(request *http.Request) error {
		return helps.FinalizeCodexFingerprintHeaders(request.Context(), request.Header, auth, opts.Headers, req.Model, helps.CodexResponses, nil)
	}
	prepareHeaders(upstreamRequest)
	if err = finalizeHeaders(upstreamRequest); err != nil {
		t.Fatal(err)
	}
	// Only this retry-function fixture maps the URL to the local receiver. The
	// ordinary executor tests above exercise the selected production transport.
	response, err := doCodexRequest(&http.Client{Transport: transport}, upstreamRequest, finalized, prepareHeaders, nil, finalizeHeaders)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	if err = response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	first, retry := <-captures, <-captures
	if attempts.Load() != 2 || headerPreparations.Load() != 1 || first.headers.Get("Content-Encoding") != "zstd" || retry.headers.Get("Content-Encoding") != "" || !bytes.Equal(first.body, retry.body) {
		t.Fatal("compression fallback lost the exact finalized business payload")
	}
	first.headers.Del("Content-Encoding")
	first.headers.Del("Content-Length")
	retry.headers.Del("Content-Length")
	if !reflect.DeepEqual(first.headers, retry.headers) || retry.headers.Get("Session_id") != "operator-session" || retry.headers.Get("Conversation_id") != "operator-conversation" {
		t.Fatalf("fallback projected final headers again: first=%v retry=%v", first.headers, retry.headers)
	}
	if ojson.GetBytes(retry.body, "audit").Raw != `["once"]` || ojson.GetBytes(retry.body, "prompt_cache_key").Str != "9bc3cd56-b8e7-4d43-8f7b-e1f16b35abbb" || ojson.GetBytes(retry.body, "client_metadata.turn_id").Str == "" {
		t.Fatal("retry reevaluated user rules or changed its identity snapshot")
	}
}

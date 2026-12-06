package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	internalcache "github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const (
	codexIdentityOriginalUUID = "019b2000-1234-7abc-8def-0123456789ab"
	// These vectors independently reproduce the reference seeds and UUID bits in Python.
	codexIdentityDeviceMappedUUID   = "019b2000-1234-71b7-9728-916009143667"
	codexIdentityDeviceInstallation = "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"
	codexIdentityDeviceCacheKey     = "user-cache-key-4ef1f6266d4cba1d"
)

type codexIdentityIntegrationCapture struct {
	body    []byte
	headers http.Header
	path    string
}

func codexIdentityIntegrationPayload(t *testing.T) []byte {
	t.Helper()
	doc := ojson.NewDocString(`{"model":"gpt-5.4","instructions":"original instructions","prompt_cache_key":"user-cache-key","input":[{"role":"user","content":"first"},{"role":"user","content":"second"}],"client_metadata":{"untouched":{"tag":"user-data"}}}`)
	for path, value := range map[string]any{
		"client_metadata.x-codex-installation-id": "client-installation",
		"client_metadata.session_id":              codexIdentityOriginalUUID,
		"client_metadata.thread_id":               codexIdentityOriginalUUID,
		"client_metadata.x-codex-window-id":       codexIdentityOriginalUUID + ":0007",
		"client_metadata.x-client-request-id":     codexIdentityOriginalUUID,
		"client_metadata.x-codex-turn-metadata":   `{"installation_id":"client-installation","session_id":"` + codexIdentityOriginalUUID + `","thread_id":"` + codexIdentityOriginalUUID + `","window_id":"` + codexIdentityOriginalUUID + `:0007","turn_id":"client-turn","turn_started_at_unix_ms":1796160000123,"unknown":[1,2]}`,
	} {
		if errSet := doc.Set(path, value); errSet != nil {
			t.Fatal(errSet)
		}
	}
	return doc.Bytes()
}

func codexIdentityIntegrationHeaders() http.Header {
	return http.Header{
		"Session-Id":          []string{codexIdentityOriginalUUID},
		"Thread-Id":           []string{codexIdentityOriginalUUID},
		"X-Codex-Window-Id":   []string{codexIdentityOriginalUUID + ":0007"},
		"X-Client-Request-Id": []string{codexIdentityOriginalUUID},
	}
}

func codexIdentityIntegrationRules(mode config.CodexConvergenceMode, removeWhole bool) config.PayloadConfig {
	wantSession := codexIdentityDeviceMappedUUID
	if mode == config.CodexConvergenceOff {
		wantSession = codexIdentityOriginalUUID
	}
	filters := []string{"client_metadata.thread_id", "client_metadata.x-codex-turn-metadata", "prompt_cache_key"}
	if removeWhole {
		filters = append(filters, "client_metadata")
	}
	return config.PayloadConfig{
		Override: []config.PayloadRule{
			{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"client_metadata.session_id": wantSession}}}}, Params: map[string]any{"projection_observed": true}},
			{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata.session_id": "user-configured-session", "audit.-1": "once"}},
		},
		Filter: []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: filters}},
	}
}

func codexIdentityIntegrationRun(t *testing.T, executor cliproxyauth.ProviderExecutor, ctx context.Context, auth *cliproxyauth.Auth, req core.Request, opts core.Options, stream bool) []byte {
	t.Helper()
	if !stream {
		response, errExecute := executor.Execute(ctx, auth, req, opts)
		if errExecute != nil {
			t.Fatal(errExecute)
		}
		return response.Payload
	}
	result, errStream := executor.ExecuteStream(ctx, auth, req, opts)
	if errStream != nil {
		t.Fatal(errStream)
	}
	var out []byte
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		out = append(out, chunk.Payload...)
	}
	return out
}

func TestCodexIdentityIntegrationPayloadBarrier(t *testing.T) {
	testCodexIdentityIntegrationPayloadBarrier(t, config.CodexConvergenceDevice)
}

func testCodexIdentityIntegrationPayloadBarrier(t *testing.T, mode config.CodexConvergenceMode) {
	for _, tc := range []struct {
		name                string
		ws, stream, compact bool
	}{
		{name: "http"}, {name: "http_stream", stream: true}, {name: "compact", compact: true},
		{name: "ws", ws: true}, {name: "ws_stream", ws: true, stream: true},
	} {
		for _, removeWhole := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/remove_metadata=%t", tc.name, removeWhole), func(t *testing.T) {
				captured := make(chan codexIdentityIntegrationCapture, 1)
				completed := []byte(`{"type":"response.completed","response":{"id":"resp_identity","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.ws {
						upgrader := websocket.Upgrader{}
						conn, errUpgrade := upgrader.Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close fixture connection: %v", errClose)
							}
						}()
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
						if errWrite := conn.WriteMessage(websocket.TextMessage, completed); errWrite != nil {
							t.Error(errWrite)
						}
						return
					}
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
					if tc.compact {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"resp_identity","object":"response.compaction","output":[]}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", completed)
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Payload = codexIdentityIntegrationRules(mode, removeWhole)
				wantSession, wantThread, wantWindow := codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID+":0007"
				wantInstallation := codexIdentityDeviceInstallation
				auth := codexIdentityIntegrationAuth(server.URL)
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders()}
				if tc.compact {
					opts.Alt = "responses/compact"
				}
				beforeBody, beforeHeaders, beforeAuth := bytes.Clone(req.Payload), opts.Headers.Clone(), auth.Clone()
				var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if tc.ws {
					wsExecutor := NewCodexWebsocketsExecutor(cfg)
					wsExecutor.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					executor = wsExecutor
				}
				beforeRules := helps.PayloadConfigEvaluationCount()
				output := codexIdentityIntegrationRun(t, executor, context.Background(), auth, req, opts, tc.stream)
				if got := helps.PayloadConfigEvaluationCount() - beforeRules; got != 1 {
					t.Errorf("actual payload evaluations = %d, want 1", got)
				}
				wire := <-captured
				if !bytes.Contains(output, []byte("resp_identity")) {
					t.Errorf("missing final response: %s", output)
				}
				if got := ojson.GetBytes(wire.body, "audit").Raw; got != `["once"]` {
					t.Errorf("non-idempotent rule applied incorrectly: audit=%s", got)
				}
				if !ojson.GetBytes(wire.body, "projection_observed").Bool() {
					t.Error("payload rules did not observe the projected session")
				}
				for _, path := range []string{"client_metadata.thread_id", "client_metadata.x-codex-turn-metadata", "prompt_cache_key"} {
					if ojson.GetBytes(wire.body, path).Exists() {
						t.Errorf("filtered field restored: %s", path)
					}
				}
				if removeWhole {
					if ojson.GetBytes(wire.body, "client_metadata").Exists() {
						t.Error("filtered client_metadata restored")
					}
				} else {
					for path, want := range map[string]string{
						"client_metadata.session_id": "user-configured-session", "client_metadata.x-codex-installation-id": wantInstallation,
						"client_metadata.x-codex-window-id": wantWindow, "client_metadata.untouched.tag": "user-data",
					} {
						if got := ojson.GetBytes(wire.body, path).String(); got != want {
							t.Errorf("%s = %q, want %q", path, got, want)
						}
					}
				}
				if got := codexSessionHeaderValue(wire.headers); got != wantSession {
					t.Errorf("outbound session = %q, want %q", got, wantSession)
				}
				if got := wire.headers.Get("X-Client-Request-Id"); got != wantThread {
					t.Errorf("outbound request ID = %q, want %q", got, wantThread)
				}
				if !bytes.Equal(req.Payload, beforeBody) || !reflect.DeepEqual(opts.Headers, beforeHeaders) || !reflect.DeepEqual(auth, beforeAuth) {
					t.Error("projection mutated original request, client headers, or auth")
				}
			})
		}
	}
}

func TestCodexIdentityIntegrationZstdResend(t *testing.T) {
	testCodexIdentityIntegrationZstdResend(t, config.CodexConvergenceDevice)
}

func testCodexIdentityIntegrationZstdResend(t *testing.T, mode config.CodexConvergenceMode) {
	for _, rejection := range []int{http.StatusBadRequest, http.StatusUnsupportedMediaType} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("status=%d/stream=%t", rejection, stream), func(t *testing.T) {
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.UpstreamRequestCompression = true
				cfg.Payload = codexIdentityIntegrationRules(mode, false)
				wantSession := codexIdentityDeviceMappedUUID
				cfg.Payload.Filter[0].Params = []string{"client_metadata.thread_id", "prompt_cache_key"}
				cfg.Payload.Override[0].Models[0].Match[0]["client_metadata.session_id"] = wantSession
				auth := codexIdentityIntegrationAuth("")
				doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
				if errSet := doc.Set("input.0.content", strings.Repeat("compressible identity input ", 600)); errSet != nil {
					t.Fatal(errSet)
				}
				req := core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders()}
				var attempts []codexIdentityIntegrationCapture
				transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					body := readCodexCompressionBody(t, r.Body)
					if len(attempts) == 0 {
						if r.Header.Get("Content-Encoding") != "zstd" {
							t.Fatal("first attempt was not zstd encoded")
						}
						decoder, errNew := zstd.NewReader(nil)
						if errNew != nil {
							t.Fatal(errNew)
						}
						defer decoder.Close()
						var errDecode error
						body, errDecode = decoder.DecodeAll(body, nil)
						if errDecode != nil {
							t.Fatal(errDecode)
						}
						attempts = append(attempts, codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()})
						return &http.Response{StatusCode: rejection, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("compressed body rejected"))}, nil
					}
					attempts = append(attempts, codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()})
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_zstd_identity\",\"status\":\"completed\",\"output\":[]}}\n\n"))}, nil
				})
				ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", transport)
				beforeRules := helps.PayloadConfigEvaluationCount()
				output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), ctx, auth, req, opts, stream)
				if len(attempts) != 2 {
					t.Fatalf("model sends = %d, want 2", len(attempts))
				}
				if got := helps.PayloadConfigEvaluationCount() - beforeRules; got != 1 {
					t.Errorf("payload rule passes = %d, want 1", got)
				}
				if !bytes.Equal(attempts[0].body, attempts[1].body) {
					t.Error("encoding retry rebuilt the final business payload")
				}
				if got := ojson.GetBytes(attempts[1].body, "audit").Raw; got != `["once"]` {
					t.Errorf("retry reapplied append rule: %s", got)
				}
				if attempts[1].headers.Get("Content-Encoding") != "" {
					t.Error("fallback request still labeled compressed")
				}
				for _, key := range []string{"Session-Id", "Thread-Id", "X-Client-Request-Id", "X-Codex-Window-Id"} {
					if attempts[0].headers.Get(key) != attempts[1].headers.Get(key) {
						t.Errorf("encoding retry changed %s: %q => %q", key, attempts[0].headers.Get(key), attempts[1].headers.Get(key))
					}
				}
				codexIdentityAssertClientTurn(t, attempts[0].body)
				if attempts[1].headers.Get("Session-Id") != wantSession || !bytes.Contains(output, []byte("resp_zstd_identity")) {
					t.Error("encoding retry lost the projected identity or final response")
				}
			})
		}
	}
}

func TestCodexIdentityIntegrationLateHeaders(t *testing.T) {
	const model = "codex-identity-integration-model"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Session-Id": "model-session", "X-Codex-Routing-Hint": "model-routing"}}}})
	defer reg.UnregisterClient(t.Name())
	for _, ws := range []bool{false, true} {
		t.Run(fmt.Sprintf("ws=%t", ws), func(t *testing.T) {
			cfg := codexIdentityIntegrationConfig()
			auth := codexIdentityIntegrationAuth("https://example.invalid")
			auth.Attributes["header:Thread-Id"] = "operator-thread"
			auth.Attributes["header:X-Codex-Routing-Hint"] = "operator-routing"
			doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
			_ = doc.Set("model", model)
			req := core.Request{Model: model, Payload: doc.Bytes()}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders()}
			var headers http.Header
			var body []byte
			if ws {
				prepared, errPrepare := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(context.Background(), auth, req, opts)
				if errPrepare != nil {
					t.Fatal(errPrepare)
				}
				headers, body = prepared.wsHeaders, prepared.clientBody
			} else {
				transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					headers, body = r.Header.Clone(), readCodexCompressionBody(t, r.Body)
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_headers\",\"status\":\"completed\",\"output\":[]}}\n\n"))}, nil
				})
				ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", transport)
				codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), ctx, auth, req, opts, false)
			}
			// Reference device routing is gateway-owned and follows final body;
			// explicit ordinary identity headers still retain their precedence.
			for key, want := range map[string]string{"Session-Id": "model-session", "Thread-Id": "operator-thread", "X-Codex-Routing-Hint": "model=" + model, "X-Client-Request-Id": codexIdentityDeviceMappedUUID} {
				if got := headers.Get(key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			wantBodySession := codexIdentityDeviceMappedUUID
			if got := ojson.GetBytes(body, "client_metadata.session_id").String(); got != wantBodySession {
				t.Errorf("header operator override changed business projection: %q", got)
			}
		})
	}
}

func TestCodexIdentityIntegrationCompactFinalModelHeaders(t *testing.T) {
	const sourceModel = "codex-identity-compact-source"
	const finalModel = "codex-identity-compact-final"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{
		{ID: sourceModel, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Identity-Selected-Model": "source-model", "Session-Id": "source-model-session", "X-Codex-Routing-Hint": "stale-source-routing"}}},
		{ID: finalModel, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Identity-Selected-Model": "final-model", "Session-Id": "final-model-session"}}},
	})
	defer reg.UnregisterClient(t.Name())
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			captured := make(chan codexIdentityIntegrationCapture, 1)
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Error(errRead)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"compact_final_model","object":"response.compaction","output":[],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = mode
			cfg.Payload = config.PayloadConfig{
				Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{
					"model": finalModel, "service_tier": "priority", "stream": true, "instructions": "final configured instructions",
					"client_metadata.session_id": "final-user-session", "audit.-1": "once",
				}}},
				Filter: []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata.thread_id", "client_metadata.x-codex-turn-metadata"}}},
			}
			auth := codexIdentityIntegrationAuth(server.URL)
			auth.Attributes["header:Session-Id"] = "auth-operator-session"
			doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
			_ = doc.Set("model", sourceModel)
			raw := doc.Bytes()
			opts := core.Options{Alt: "responses/compact", SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders()}
			beforeRules := helps.PayloadConfigEvaluationCount()
			output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), context.Background(), auth, core.Request{Model: sourceModel, Payload: raw}, opts, false)
			wire := <-captured
			for path, want := range map[string]string{
				"model": finalModel, "service_tier": "priority", "instructions": "final configured instructions", "client_metadata.session_id": "final-user-session",
			} {
				if value := ojson.GetBytes(wire.body, path); value.Type != ojson.String || value.String() != want {
					t.Errorf("final %s=%s, want %q", path, value.Raw, want)
				}
			}
			if !ojson.GetBytes(wire.body, "stream").Bool() || ojson.GetBytes(wire.body, "audit").Raw != `["once"]` {
				t.Errorf("final stream/append rule changed: %s", wire.body)
			}
			for _, path := range []string{"client_metadata.thread_id", "client_metadata.x-codex-turn-metadata"} {
				if ojson.GetBytes(wire.body, path).Exists() {
					t.Errorf("filtered compact identity restored: %s", path)
				}
			}
			wantHeaders := map[string]string{"X-Codex-Routing-Hint": "model=" + finalModel + ";tier=priority", "X-Identity-Selected-Model": "final-model", "Session-Id": "final-model-session"}
			if mode == config.CodexConvergenceOff {
				wantHeaders = map[string]string{"X-Codex-Routing-Hint": "stale-source-routing", "X-Identity-Selected-Model": "source-model", "Session-Id": "source-model-session"}
			} else {
				// Reference compact does not derive an automatic routing hint.
				wantHeaders["X-Codex-Routing-Hint"] = ""
			}
			for name, want := range wantHeaders {
				if got := wire.headers.Get(name); got != want {
					t.Errorf("compact %s=%q, want %q", name, got, want)
				}
			}
			if wire.path != "/responses/compact" || sends.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
				t.Errorf("compact path=%s sends=%d finalizers=%d", wire.path, sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
			}
			if ojson.GetBytes(output, "id").String() != "compact_final_model" || ojson.GetBytes(output, "usage.total_tokens").Int() != 3 {
				t.Errorf("compact result lost terminal content/usage: %s", output)
			}
			t.Logf("mode=%s endpoint=%s model_sends=%d finalizers=%d final_model=%s routing_hint=%s selected_header=%s body_session=%s response_id=%s", mode, wire.path, sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules, ojson.GetBytes(wire.body, "model").String(), wire.headers.Get("X-Codex-Routing-Hint"), wire.headers.Get("X-Identity-Selected-Model"), ojson.GetBytes(wire.body, "client_metadata.session_id").String(), ojson.GetBytes(output, "id").String())
		})
	}
}

func TestCodexIdentityIntegrationActualAuthBranch(t *testing.T) {
	for _, branch := range []string{"api_key", "siwc", "siwc_credential_codex_client", "oauth"} {
		t.Run(branch, func(t *testing.T) {
			cfg := codexIdentityIntegrationConfig()
			auth := codexIdentityIntegrationAuth("http://127.0.0.1:1")
			headers := codexIdentityIntegrationHeaders()
			wantProjected := branch == "oauth" || branch == "siwc_credential_codex_client"
			if branch == "api_key" {
				auth.Attributes["api_key"] = "api-key-fixture"
			}
			if strings.HasPrefix(branch, "siwc") {
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-fixture", "client_id": "oaiapp_fixture"}
				if branch == "siwc_credential_codex_client" {
					headers.Set("User-Agent", "codex_cli_rs/0.155.0")
				}
			}
			req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
			prepared, errPrepare := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(context.Background(), auth, req, opts)
			if errPrepare != nil {
				t.Fatal(errPrepare)
			}
			if got := prepared.identity != nil; got != wantProjected {
				t.Errorf("identity snapshot present = %t, want %t", got, wantProjected)
			}
			want := codexIdentityOriginalUUID
			wantCache := "user-cache-key"
			if wantProjected {
				want = codexIdentityDeviceMappedUUID
				wantCache = codexIdentityDeviceCacheKey
			}
			if got := ojson.GetBytes(prepared.clientBody, "client_metadata.session_id").String(); got != want {
				t.Errorf("body session = %q, want %q", got, want)
			}
			turn := ojson.Parse(ojson.GetBytes(prepared.clientBody, "client_metadata.x-codex-turn-metadata").String())
			if turn.Get("session_id").String() != want || turn.Get("thread_id").String() != want || turn.Get("window_id").String() != want+":0007" {
				t.Error("embedded turn identity does not preserve the body relationships")
			}
			if turn.Get("turn_id").String() != "client-turn" || turn.Get("turn_started_at_unix_ms").Int() != 1796160000123 || turn.Get("unknown").Raw != `[1,2]` {
				t.Error("device projection changed client turn, time, or non-identity metadata")
			}
			if got := ojson.GetBytes(prepared.clientBody, "client_metadata.x-client-request-id").String(); got != codexIdentityOriginalUUID {
				t.Errorf("websocket request ID = %q, want %q", got, codexIdentityOriginalUUID)
			}
			if got := ojson.GetBytes(prepared.clientBody, "prompt_cache_key").String(); got != wantCache {
				t.Errorf("explicit prompt_cache_key = %q, want %q", got, wantCache)
			}
			if prepared.useSIWC != (branch == "siwc") {
				t.Errorf("actual SIWC branch = %t", prepared.useSIWC)
			}
			if !wantProjected {
				cfgOff := codexIdentityIntegrationConfig()
				cfgOff.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
				baseline, errBaseline := NewCodexWebsocketsExecutor(cfgOff).prepareCodexWebsocketStream(context.Background(), auth, req, opts)
				if errBaseline != nil {
					t.Fatal(errBaseline)
				}
				if !bytes.Equal(baseline.clientBody, prepared.clientBody) || !reflect.DeepEqual(baseline.wsHeaders, prepared.wsHeaders) {
					t.Error("out-of-scope branch changed from off baseline")
				}
			}
		})
	}
}

func TestCodexIdentityIntegrationHTTPActualAuthBranch(t *testing.T) {
	for _, branch := range []string{"api_key", "siwc", "siwc_credential_codex_client", "oauth"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", branch, stream), func(t *testing.T) {
				cfg := codexIdentityIntegrationConfig()
				auth := codexIdentityIntegrationAuth("https://fixture.invalid")
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders()}
				wantProjected := branch == "oauth" || branch == "siwc_credential_codex_client"
				wantToken := "oauth-fixture-A"
				if branch == "api_key" {
					auth.Attributes["api_key"] = "api-key-fixture"
					wantToken = "api-key-fixture"
				}
				if strings.HasPrefix(branch, "siwc") {
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-fixture", "client_id": "oaiapp_fixture"}
					wantToken = "siwc-fixture"
					if branch == "siwc_credential_codex_client" {
						opts.Headers.Set("User-Agent", "codex_cli_rs/0.155.0")
						wantToken = "oauth-fixture-A"
					}
				}
				var captured codexIdentityIntegrationCapture
				transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					captured = codexIdentityIntegrationCapture{headers: r.Header.Clone(), body: readCodexCompressionBody(t, r.Body)}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_scope\",\"status\":\"completed\",\"output\":[]}}\n\n"))}, nil
				})
				ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", transport)
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
				codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), ctx, auth, req, opts, stream)
				want := codexIdentityOriginalUUID
				wantCache := "user-cache-key"
				if wantProjected {
					want = codexIdentityDeviceMappedUUID
					wantCache = codexIdentityDeviceCacheKey
				}
				if got := ojson.GetBytes(captured.body, "client_metadata.session_id").String(); got != want {
					t.Errorf("actual HTTP branch session = %q, want %q", got, want)
				}
				if got := ojson.GetBytes(captured.body, "client_metadata.x-client-request-id").String(); got != codexIdentityOriginalUUID {
					t.Errorf("HTTP changed the reference-preserved body request ID: %q", got)
				}
				if got := ojson.GetBytes(captured.body, "prompt_cache_key").String(); got != wantCache {
					t.Errorf("explicit prompt_cache_key = %q, want %q", got, wantCache)
				}
				if got := captured.headers.Get("Authorization"); got != "Bearer "+wantToken {
					t.Errorf("actual selected token = %q, want %q", got, "Bearer "+wantToken)
				}
				if !wantProjected {
					active := captured
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), ctx, auth, req, opts, stream)
					if !bytes.Equal(active.body, captured.body) || !reflect.DeepEqual(active.headers, captured.headers) {
						t.Error("out-of-scope HTTP request differs from off baseline")
					}
				}
			})
		}
	}
}

func TestCodexIdentityIntegrationDeviceSourcePrecedence(t *testing.T) {
	for _, path := range []string{"http", "http_stream", "compact", "ws", "ws_stream"} {
		for _, source := range []string{"conflicting_headers_and_body", "body_only"} {
			t.Run(path+"/"+source, func(t *testing.T) {
				isWebsocket := strings.HasPrefix(path, "ws")
				captured := make(chan codexIdentityIntegrationCapture, 1)
				var sends atomic.Int32
				completed := []byte(`{"type":"response.completed","response":{"id":"resp_source_precedence","status":"completed","output":[]}}`)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sends.Add(1)
					if isWebsocket {
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close source-precedence fixture: %v", errClose)
							}
						}()
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone()}
						if errWrite := conn.WriteMessage(websocket.TextMessage, completed); errWrite != nil {
							t.Error(errWrite)
						}
						return
					}
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()}
					if path == "compact" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"id":"resp_source_precedence","object":"response.compaction","output":[]}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", completed)
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				auth := codexIdentityIntegrationAuth(server.URL)
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
				headers := make(http.Header)
				wantSession, wantThread, wantWindow, wantRequest := codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID+":0007", codexIdentityOriginalUUID
				if source == "conflicting_headers_and_body" {
					headers = codexIdentityIntegrationHeaders()
					headers.Set("Session-Id", "header-session")
					headers.Set("Session_id", "lower-priority-session")
					headers.Set("Thread-Id", "header-thread")
					headers.Set("X-Client-Request-Id", "header-request")
					headers.Set("X-Codex-Turn-Metadata", `{"session_id":"header-turn-session","thread_id":"header-turn-thread","turn_id":"header-turn"}`)
					// Independent SHA-256 vectors use the original header values once.
					wantSession, wantThread = "header-session-43e00bb0529d31dd", "header-thread-8e76f64017fd95d9"
					wantWindow = codexIdentityDeviceMappedUUID + ":0007"
					if isWebsocket {
						wantRequest = "header-request-6175885fd479ee28"
					}
				} else if isWebsocket {
					wantSession, wantThread, wantWindow, wantRequest = codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID+":0007", codexIdentityDeviceMappedUUID
				}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
				if path == "compact" {
					opts.Alt = "responses/compact"
				}
				var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
				if isWebsocket {
					wsExecutor := NewCodexWebsocketsExecutor(cfg)
					wsExecutor.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					executor = wsExecutor
				}
				beforeBody, beforeHeaders, beforeAuth := bytes.Clone(req.Payload), headers.Clone(), auth.Clone()
				beforeRules := helps.PayloadConfigEvaluationCount()
				output := codexIdentityIntegrationRun(t, executor, t.Context(), auth, req, opts, strings.HasSuffix(path, "stream"))
				wire := <-captured
				if sends.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 || ojson.GetBytes(wire.body, "audit").Raw != `["once"]` || !bytes.Contains(output, []byte("resp_source_precedence")) {
					t.Fatalf("source precedence broke business execution: sends=%d rules=%d output=%s body=%s", sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules, output, wire.body)
				}
				wantHeaderSession, wantHeaderThread := wantSession, wantThread
				wantInstallation := codexIdentityDeviceInstallation
				if isWebsocket {
					// Frames map their own identifiers without borrowing the connection headers.
					wantSession, wantThread, wantWindow, wantRequest = codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID, codexIdentityDeviceMappedUUID+":0007", codexIdentityOriginalUUID
				}
				for field, want := range map[string]string{
					"session_id": wantSession, "thread_id": wantThread, "x-codex-window-id": wantWindow, "x-client-request-id": wantRequest,
					"x-codex-installation-id": wantInstallation,
				} {
					if got := ojson.GetBytes(wire.body, "client_metadata."+field).String(); got != want {
						t.Errorf("body %s=%q, want %q", field, got, want)
					}
				}
				turn := ojson.Parse(ojson.GetBytes(wire.body, "client_metadata.x-codex-turn-metadata").String())
				if turn.Get("session_id").String() != wantSession || turn.Get("thread_id").String() != wantThread || turn.Get("window_id").String() != wantWindow || turn.Get("turn_id").String() != "client-turn" || turn.Get("turn_started_at_unix_ms").Int() != 1796160000123 || turn.Get("unknown").Raw != `[1,2]` {
					t.Errorf("embedded identity precedence or preserved turn data differs: %s", turn.Raw)
				}
				if source == "conflicting_headers_and_body" {
					for field, want := range map[string]string{"Session-Id": wantHeaderSession, "Session_id": wantHeaderSession, "Thread-Id": wantHeaderThread, "X-Client-Request-Id": "header-request-6175885fd479ee28"} {
						if got := wire.headers.Get(field); got != want {
							t.Errorf("header %s=%q, want %q", field, got, want)
						}
					}
				}
				if got := ojson.GetBytes(wire.body, "prompt_cache_key").String(); got != codexIdentityDeviceCacheKey {
					t.Errorf("explicit cache key=%q, want independent reference mapping %q", got, codexIdentityDeviceCacheKey)
				}
				if !bytes.Equal(req.Payload, beforeBody) || !reflect.DeepEqual(headers, beforeHeaders) || !reflect.DeepEqual(auth, beforeAuth) {
					t.Error("projection mutated the original request, headers, or credential")
				}
			})
		}
	}
}

func TestCodexIdentityIntegrationAmbiguousIdentityRejectedBeforeSend(t *testing.T) {
	for _, path := range []string{"http", "stream", "compact", "ws", "ws_stream", "image", "image_stream"} {
		for _, target := range []string{"metadata", "cache", "escaped_cache"} {
			for _, finalOverride := range []bool{false, true} {
				if target != "metadata" && finalOverride {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/final_override=%t", path, target, finalOverride), func(t *testing.T) {
					cfg := codexIdentityIntegrationConfig()
					raw := []byte(`{"model":"gpt-5.4","input":"hello","prompt":"fixture","client_metadata":{"session_id":"one","session_id":"two"}}`)
					if target == "cache" {
						raw = []byte(`{"model":"gpt-5.4","input":"hello","prompt":"fixture","prompt_cache_key":"one","prompt_cache_key":"two"}`)
					} else if target == "escaped_cache" {
						raw = []byte(`{"model":"gpt-5.4","input":"hello","prompt":"fixture","prompt_cache_key":"one","prompt_cache_\u006bey":"two"}`)
					}
					if finalOverride {
						raw = []byte(`{"model":"gpt-5.4","input":"hello","prompt":"fixture"}`)
						cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata": `{"session_id":"one","session_id":"two"}`}}}
					}
					var sends atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						sends.Add(1)
						w.WriteHeader(http.StatusBadGateway)
					}))
					defer server.Close()
					auth := codexIdentityIntegrationAuth(server.URL)
					req := core.Request{Model: "gpt-5.4", Payload: raw}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
					if path == "compact" {
						opts.Alt = "responses/compact"
					}
					if strings.HasPrefix(path, "image") {
						req.Model = "gpt-image-2"
						opts = codexOpenAIImageTestOptions(codexImagesGenerationsPath, strings.Contains(path, "stream"))
					}
					var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if strings.HasPrefix(path, "ws") {
						executor = NewCodexWebsocketsExecutor(cfg)
					}
					beforeRules := helps.PayloadConfigEvaluationCount()
					var errExecute error
					if strings.Contains(path, "stream") {
						_, errExecute = executor.ExecuteStream(context.Background(), auth, req, opts)
					} else {
						_, errExecute = executor.Execute(context.Background(), auth, req, opts)
					}
					if errExecute == nil {
						t.Fatal("ambiguous identity unexpectedly accepted")
					}
					status, ok := errExecute.(interface{ StatusCode() int })
					if !ok || status.StatusCode() != http.StatusBadRequest {
						t.Errorf("rejection = %v, want local HTTP 400", errExecute)
					}
					if sends.Load() != 0 {
						t.Errorf("ambiguous identity reached upstream %d times", sends.Load())
					}
					wantRules := int64(0)
					if finalOverride {
						wantRules = 1
					}
					if got := helps.PayloadConfigEvaluationCount() - beforeRules; got != wantRules {
						t.Errorf("rejection payload evaluation count = %d, want %d", got, wantRules)
					}
				})
			}
		}
	}
}

func TestCodexIdentityIntegrationImageBarriers(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, multipartEdit := range []bool{false, true} {
				t.Run(fmt.Sprintf("legacy_direct_model=%t/stream=%t/multipart=%t", direct, stream, multipartEdit), func(t *testing.T) {
					captured := make(chan codexIdentityIntegrationCapture, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
						w.Header().Set("Content-Type", "text/event-stream")
						if r.URL.Path != "/responses" && stream {
							_, _ = io.WriteString(w, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n\n")
						} else if r.URL.Path != "/responses" {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}]}`)
						} else {
							_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_image_identity\",\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\",\"output_format\":\"png\"}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Payload = codexIdentityIntegrationRules(config.CodexConvergenceDevice, true)
					auth := codexIdentityIntegrationAuth(server.URL)
					// Image requests deliberately select outer OAuth on this mixed credential.
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-unused", "client_id": "oaiapp_fixture"}
					model := "gpt-image-2.5"
					if direct {
						model = "gpt-image-2"
					}
					path := codexImagesGenerationsPath
					headers := codexIdentityIntegrationHeaders()
					doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
					if errSet := doc.Set("model", model); errSet != nil {
						t.Fatal(errSet)
					}
					if errSet := doc.Set("prompt", "draw a fixture"); errSet != nil {
						t.Fatal(errSet)
					}
					payload := doc.Bytes()
					if multipartEdit {
						path = codexImagesEditsPath
						var form bytes.Buffer
						writer := multipart.NewWriter(&form)
						for _, pair := range [][2]string{{"model", model}, {"prompt", "draw a fixture"}} {
							if errWrite := writer.WriteField(pair[0], pair[1]); errWrite != nil {
								t.Fatal(errWrite)
							}
						}
						part, errCreate := writer.CreateFormFile("image", "fixture.png")
						if errCreate != nil {
							t.Fatal(errCreate)
						}
						if _, errWrite := part.Write([]byte("png-fixture")); errWrite != nil {
							t.Fatal(errWrite)
						}
						if errClose := writer.Close(); errClose != nil {
							t.Fatal(errClose)
						}
						payload = form.Bytes()
						headers.Set("Content-Type", writer.FormDataContentType())
					}
					req := core.Request{Model: model, Payload: payload}
					opts := codexOpenAIImageTestOptions(path, stream)
					opts.Headers = headers
					beforeRules := helps.PayloadConfigEvaluationCount()
					output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), context.Background(), auth, req, opts, stream)
					if got := helps.PayloadConfigEvaluationCount() - beforeRules; got != 1 {
						t.Errorf("image actual payload evaluations = %d, want 1", got)
					}
					wire := <-captured
					if !bytes.Contains(output, []byte("AA==")) {
						t.Errorf("image result lost: %s", output)
					}
					if got := ojson.GetBytes(wire.body, "audit").Raw; got != `["once"]` {
						t.Errorf("image non-idempotent rule count: %s", got)
					}
					if ojson.GetBytes(wire.body, "client_metadata").Exists() || ojson.GetBytes(wire.body, "prompt_cache_key").Exists() {
						t.Error("image final filter was undone")
					}
					if wire.headers.Get("Authorization") != "Bearer oauth-fixture-A" || codexSessionHeaderValue(wire.headers) != codexIdentityDeviceMappedUUID {
						t.Errorf("image did not use converged regular OAuth branch: authorization=%q session=%q", wire.headers.Get("Authorization"), codexSessionHeaderValue(wire.headers))
					}
					wantPath := "/responses"
					if wire.path != wantPath {
						t.Errorf("image path = %q, want %q", wire.path, wantPath)
					}
					if multipartEdit && !bytes.Contains(wire.body, []byte("cG5nLWZpeHR1cmU=")) {
						t.Error("multipart conversion lost image bytes")
					}
				})
			}
		}
	}
}

func TestCodexIdentityIntegrationWebsocketBinding(t *testing.T) {
	testCodexIdentityIntegrationWebsocketBinding(t, config.CodexConvergenceDevice)
}

func testCodexIdentityIntegrationWebsocketBinding(t *testing.T, mode config.CodexConvergenceMode) {
	for _, change := range []string{"account", "user", "credential_off", "global_off", "original_session"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", change, stream), func(t *testing.T) {
				var handshakes, frames atomic.Int32
				captures := make(chan codexIdentityIntegrationCapture, 4)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					upgrader := websocket.Upgrader{}
					conn, errUpgrade := upgrader.Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error(errUpgrade)
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close fixture connection: %v", errClose)
						}
					}()
					handshakes.Add(1)
					for {
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							return
						}
						frames.Add(1)
						captures <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()}
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_binding","status":"completed","output":[]}}`)); errWrite != nil {
							return
						}
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(server.URL)
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				codexIdentityIntegrationRun(t, exec, context.Background(), auth, req, opts, stream)
				first := <-captures
				rotated := auth.Clone()
				rotated.Metadata["access_token"] = "oauth-rotated"
				codexIdentityIntegrationRun(t, exec, context.Background(), rotated, req, opts, stream)
				second := <-captures
				if handshakes.Load() != 1 || frames.Load() != 2 {
					t.Fatalf("token-only rotation handshakes=%d frames=%d, want 1/2", handshakes.Load(), frames.Load())
				}
				for _, frame := range []codexIdentityIntegrationCapture{first, second} {
					if got := ojson.GetBytes(frame.body, "client_metadata.session_id").String(); got != codexIdentityDeviceMappedUUID {
						t.Errorf("native WS lost the account-scoped frame session across token rotation: %s", got)
					}
					if got := ojson.GetBytes(frame.body, "client_metadata.x-codex-installation-id").String(); got != codexIdentityDeviceInstallation {
						t.Errorf("native WS leaked the original installation across token rotation: %s", got)
					}
				}
				if !bytes.Equal(first.body, second.body) {
					t.Error("token-only rotation changed the same logical input projection")
				}
				switch change {
				case "account":
					rotated.Metadata["account_id"] = "account-B"
				case "user":
					rotated.Metadata["chatgpt_user_id"] = "user-B"
				case "credential_off":
					rotated.Metadata[config.CodexConvergenceMetadataKey] = "off"
				case "global_off":
					updated := codexIdentityIntegrationConfig()
					updated.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					nextExec := NewCodexWebsocketsExecutor(updated)
					nextExec.store = exec.store
					exec = nextExec
				case "original_session":
					doc := ojson.NewDoc(req.Payload)
					if errDelete := doc.Delete("client_metadata"); errDelete != nil {
						t.Fatal(errDelete)
					}
					req.Payload = doc.Bytes()
					opts.Headers = http.Header{"Session-Id": []string{"different-client-session"}}
				}
				var errChanged error
				if stream {
					var result *core.StreamResult
					result, errChanged = exec.ExecuteStream(context.Background(), rotated, req, opts)
					if result != nil {
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								errChanged = chunk.Err
							}
						}
					}
				} else {
					_, errChanged = exec.Execute(context.Background(), rotated, req, opts)
				}
				if !core.IsUpstreamWebsocketReplayRequired(errChanged) {
					t.Errorf("identity binding change error = %v, want replay-required", errChanged)
				}
				if frames.Load() != 2 || handshakes.Load() != 1 {
					t.Errorf("identity change sent a business frame or handshook before replay: handshakes=%d frames=%d", handshakes.Load(), frames.Load())
				}
				codexIdentityIntegrationRun(t, exec, context.Background(), rotated, req, opts, stream)
				<-captures
				if handshakes.Load() != 2 || frames.Load() != 3 {
					t.Errorf("full-input recovery handshakes=%d frames=%d, want 2/3", handshakes.Load(), frames.Load())
				}
			})
		}
	}
}

func TestCodexIdentityIntegrationDuplexLiveCredentialBoundary(t *testing.T) {
	for _, frameType := range []string{"response.create", "response.steer"} {
		for _, change := range []string{"account", "credential_off", "removed", "global_off", "global_installation", "global_profile"} {
			t.Run(frameType+"/"+change, func(t *testing.T) {
				var sends, handshakes atomic.Int32
				captured := make(chan []byte, 3)
				serverDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(serverDone)
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error(errUpgrade)
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close fixture connection: %v", errClose)
						}
					}()
					handshakes.Add(1)
					for {
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							return
						}
						turn := sends.Add(1)
						captured <- bytes.Clone(body)
						if ojson.GetBytes(body, "type").String() == "response.steer" {
							if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.accepted","steer":{"id":"steer-1","previous_response_id":"r1"}}`)); errWrite != nil {
								return
							}
						}
						for _, kind := range []string{"response.created", "response.completed"} {
							if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"r%d","status":"completed","output":[]}}`, kind, turn))); errWrite != nil {
								return
							}
						}
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.ResponseSteering = true
				cfg.Payload = codexIdentityIntegrationRules(config.CodexConvergenceDevice, false)
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(server.URL)
				var live atomic.Pointer[cliproxyauth.Auth]
				live.Store(auth.Clone())
				var liveConfig atomic.Pointer[config.Config]
				liveConfig.Store(cfg)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) {
					current := live.Load()
					return current, current != nil && current.ID == id
				})
				ctx = cliproxyauth.WithWebsocketConvergencePolicy(ctx, func(current *cliproxyauth.Auth, useSIWC bool) cliproxyauth.CodexConvergencePolicySnapshot {
					return codexIdentityIntegrationLivePolicy(liveConfig.Load(), current, useSIWC)
				})
				input := make(chan core.WebsocketInput, 1)
				ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				raw := codexIdentityIntegrationPayload(t)
				beforeRules := helps.PayloadConfigEvaluationCount()
				result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts)
				if errExecute != nil {
					t.Fatal(errExecute)
				}
				readCompleted := func() {
					t.Helper()
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
						if bytes.Contains(chunk.Payload, []byte(`"type":"response.completed"`)) {
							return
						}
					}
					t.Fatal("duplex ended without response.completed")
				}
				readCompleted()
				first := <-captured
				rotated := auth.Clone()
				rotated.Metadata["access_token"] = "live-token-rotated"
				live.Store(rotated)
				next := ojson.NewDoc(raw)
				if errSet := next.Set("type", frameType); errSet != nil {
					t.Fatal(errSet)
				}
				if frameType == "response.steer" {
					for _, field := range []string{"model", "instructions", "prompt_cache_key"} {
						if errDelete := next.Delete(field); errDelete != nil {
							t.Fatal(errDelete)
						}
					}
				}
				if errSet := next.Set("previous_response_id", "r1"); errSet != nil {
					t.Fatal(errSet)
				}
				input <- core.WebsocketInput{Payload: next.Bytes()}
				readCompleted()
				second := <-captured
				for _, body := range [][]byte{first, second} {
					if ojson.GetBytes(body, "audit").Raw != `["once"]` || !ojson.GetBytes(body, "projection_observed").Bool() || ojson.GetBytes(body, "client_metadata.thread_id").Exists() {
						t.Errorf("duplex preparation did not retain the one-pass identity barrier: %s", body)
					}
				}
				if frameType == "response.steer" {
					for _, field := range []string{"model", "instructions", "stream", "store", "tools", "parallel_tool_calls", "reasoning"} {
						if ojson.GetBytes(second, field).Exists() {
							t.Errorf("steer inherited a create-only field: %s", field)
						}
					}
				}
				changed := rotated.Clone()
				switch change {
				case "account":
					changed.Metadata["account_id"] = "reloaded-account-B"
				case "credential_off":
					changed.Metadata[config.CodexConvergenceMetadataKey] = "off"
				case "removed":
					changed = nil
				case "global_off", "global_installation", "global_profile":
					updatedConfig := *cfg
					switch change {
					case "global_off":
						updatedConfig.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					case "global_installation":
						updatedConfig.Codex.IdentityConvergence.InstallationID = "11111111-2222-4333-8444-555555555555"
					case "global_profile":
						updatedConfig.CodexHeaderDefaults = config.CodexHeaderDefaults{UserAgent: "codex_cli_rs/0.999.0 (Mac OS 15; arm64)", Version: "0.999.0", Originator: "changed-originator"}
					}
					liveConfig.Store(&updatedConfig)
				}
				live.Store(changed)
				if errSet := next.Set("type", frameType); errSet != nil {
					t.Fatal(errSet)
				}
				if errSet := next.Set("previous_response_id", "r2"); errSet != nil {
					t.Fatal(errSet)
				}
				input <- core.WebsocketInput{Payload: next.Bytes()}
				var terminalErr error
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						terminalErr = chunk.Err
					}
				}
				if !core.IsUpstreamWebsocketReplayRequired(terminalErr) {
					t.Errorf("changed live credential error=%v, want replay-required", terminalErr)
				}
				<-serverDone
				if handshakes.Load() != 1 || sends.Load() != 2 || helps.PayloadConfigEvaluationCount()-beforeRules != 2 {
					t.Errorf("live boundary handshakes=%d sends=%d rules=%d, want 1/2/2", handshakes.Load(), sends.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
				}
			})
		}
	}
}

func TestCodexIdentityIntegrationInterruptRemainsControlFrame(t *testing.T) {
	captured := make(chan []byte, 2)
	serverDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(serverDone)
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer func() {
			if errClose := conn.Close(); errClose != nil {
				t.Logf("close fixture connection: %v", errClose)
			}
		}()
		for _, response := range []string{
			`{"type":"response.created","response":{"id":"r_interrupt","status":"in_progress","output":[]}}`,
			`{"type":"response.completed","response":{"id":"r_interrupt","status":"completed","output":[]}}`,
		} {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				t.Error(errRead)
				return
			}
			captured <- bytes.Clone(body)
			if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(response)); errWrite != nil {
				t.Error(errWrite)
				return
			}
		}
	}))
	defer server.Close()
	cfg := codexIdentityIntegrationConfig()
	cfg.Payload = codexIdentityIntegrationRules(config.CodexConvergenceDevice, false)
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexIdentityIntegrationAuth(server.URL)
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
	ctx := core.WithDownstreamWebsocket(t.Context())
	beforeRules := helps.PayloadConfigEvaluationCount()
	result, errStream := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}, opts)
	if errStream != nil {
		t.Fatal(errStream)
	}
	created := false
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		if bytes.Contains(chunk.Payload, []byte(`"type":"response.created"`)) {
			created = true
			break
		}
	}
	if !created {
		t.Fatal("stream ended before active response")
	}
	first := <-captured
	interrupt := []byte(`{"type":"response.interrupt","response_id":"r_interrupt","mode":"discard_partial_items"}`)
	if errInterrupt := exec.InterruptExecutionSession(ctx, t.Name(), interrupt); errInterrupt != nil {
		t.Fatal(errInterrupt)
	}
	terminal := false
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		terminal = terminal || bytes.Contains(chunk.Payload, []byte(`"type":"response.completed"`))
	}
	control := <-captured
	<-serverDone
	if !terminal || !bytes.Equal(control, interrupt) {
		t.Errorf("interrupt changed control semantics or lost terminal: terminal=%t frame=%s", terminal, control)
	}
	if ojson.GetBytes(first, "audit").Raw != `["once"]` || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
		t.Error("interrupt evaluated create payload rules")
	}
}

func codexIdentityIntegrationConfig() *config.Config {
	return &config.Config{
		Codex:     config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}},
		SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll},
	}
}

func codexIdentityIntegrationAuth(baseURL string) *cliproxyauth.Auth {
	auth := &cliproxyauth.Auth{
		ID: "identity-fixture.json", Provider: "codex",
		Attributes: map[string]string{"base_url": baseURL},
		Metadata:   map[string]any{"access_token": "oauth-fixture-A", "account_id": "account-A", "chatgpt_user_id": "user-A"},
	}
	// Usage reporting initializes this index before sending even when mode is off.
	auth.EnsureIndex()
	return auth
}

func TestCodexIdentityIntegrationReasoningAccountIsolation(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			internalcache.ClearCodexReasoningReplayCache()
			t.Cleanup(internalcache.ClearCodexReasoningReplayCache)
			encrypted := validCodexReasoningEncryptedContentForTestSeed(93)
			captured := make(chan []byte, 3)
			turn := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Error(errRead)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				captured <- body
				turn++
				w.Header().Set("Content-Type", "text/event-stream")
				if turn == 1 {
					_, _ = io.WriteString(w, `data: {"type":"response.output_item.done","item":{"id":"rs_owner_A","type":"reasoning","summary":[],"encrypted_content":"`+encrypted+`"},"output_index":0}`+"\n\n")
				}
				_, _ = io.WriteString(w, `data: {"type":"response.completed","response":{"id":"resp_identity_reasoning","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`+"\n\n")
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = mode
			exec := NewCodexExecutor(cfg)
			authA := codexIdentityIntegrationAuth(server.URL)
			authB := authA.Clone()
			authB.ID = "identity-fixture-B.json"
			authB.Metadata["account_id"] = "account-B"
			authB.Metadata["access_token"] = "oauth-fixture-B"
			rotatedA := authA.Clone()
			rotatedA.Metadata["access_token"] = "oauth-fixture-A-rotated"
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","metadata":{"user_id":"{\"device_id\":\"fixture-device\",\"account_uuid\":\"\",\"session_id\":\"identity-owner-session\"}"},"messages":[{"role":"user","content":[{"type":"text","text":"continue"}]}]}`)}
			opts := core.Options{SourceFormat: sdktranslator.FormatClaude}
			for _, auth := range []*cliproxyauth.Auth{authA, authB, rotatedA} {
				if _, errExecute := exec.Execute(context.Background(), auth, req, opts); errExecute != nil {
					t.Fatal(errExecute)
				}
			}
			first, second, third := <-captured, <-captured, <-captured
			if ojson.GetBytes(first, `input.#(type=="reasoning")`).Exists() {
				t.Fatal("first request unexpectedly replayed reasoning")
			}
			gotCrossAccount := ojson.GetBytes(second, `input.#(type=="reasoning").encrypted_content`).String()
			if mode == config.CodexConvergenceOff {
				// Preserve the observed baseline while the opt-in feature tightens ownership.
				if gotCrossAccount != encrypted {
					t.Errorf("off baseline changed: shared Claude session no longer replays the cached entry")
				}
			} else if gotCrossAccount != "" {
				t.Errorf("account B received account A's encrypted reasoning through the shared Claude session")
			}
			if got := ojson.GetBytes(third, `input.#(type=="reasoning").encrypted_content`).String(); got != encrypted {
				t.Errorf("token rotation lost account A's own reasoning: got %q", got)
			}
		})
	}
}

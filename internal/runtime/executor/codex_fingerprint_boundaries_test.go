package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func fingerprintArbitraryServer(t *testing.T) (*httptest.Server, <-chan fingerprintRequestCapture) {
	t.Helper()
	captures := make(chan fingerprintRequestCapture, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Error(errRead)
			return
		}
		captures <- fingerprintRequestCapture{r.Header.Clone(), body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	return server, captures
}

func closeFingerprintHTTPResponse(t *testing.T, response *http.Response) {
	t.Helper()
	if response == nil || response.Body == nil {
		t.Fatal("missing arbitrary HTTP response")
	}
	if _, errRead := io.Copy(io.Discard, response.Body); errRead != nil {
		t.Error(errRead)
	}
	if errClose := response.Body.Close(); errClose != nil {
		t.Error(errClose)
	}
}

func TestCodexFingerprintSDKPrepareThenSendCapturesOriginalOnce(t *testing.T) {
	server, captures := fingerprintArbitraryServer(t)
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	exec := NewCodexExecutor(cfg)
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(exec)
	auth, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), fingerprintExecutorAuth(server.URL))
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	body := []byte(`{"capabilities":["tool_calls"],"client_metadata":{"thread_id":"arbitrary-contract-untouched"}}`)
	headers := http.Header{"Session-Id": {"original-session"}, "Thread-Id": {"original-thread"}, "X-Codex-Turn-Metadata": {`{"thread_id":"embedded-original","turn_id":"original-turn","unknown":"保留"}`}}
	request, errRequest := manager.NewHttpRequest(t.Context(), auth, http.MethodPost, server.URL+"/live/capabilities", body, headers)
	if errRequest != nil {
		t.Fatal(errRequest)
	}
	first := helps.CodexFingerprintFromContext(request.Context())
	if first == nil || first.Turn == "" {
		t.Fatal("first preparation did not capture a turn")
	}
	request.Header.Set("X-Transport-Added", "preserve-after-preparation")
	response, errSend := manager.HttpRequest(t.Context(), auth, request)
	if errSend != nil {
		t.Fatal(errSend)
	}
	closeFingerprintHTTPResponse(t, response)
	got := <-captures
	if got.headers.Get("Thread-Id") != first.Thread || ojson.Get(got.headers.Get("X-Codex-Turn-Metadata"), "turn_id").String() != first.Turn {
		t.Fatal("SDK prepare-then-send rederived identity from rewritten headers or redrew the turn")
	}
	if got.headers.Get("X-Transport-Added") != "preserve-after-preparation" || !bytes.Equal(got.body, body) {
		t.Fatal("arbitrary request preparation changed transport additions or business body")
	}
	if headers.Get("Session-Id") != "original-session" || headers.Get("Thread-Id") != "original-thread" {
		t.Fatal("SDK preparation mutated original client headers")
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	off := NewCodexExecutor(fingerprintWebsocketConfig(config.CodexFingerprintOff))
	response, errSend = off.HttpRequest(t.Context(), auth, request)
	if errSend != nil {
		t.Fatal(errSend)
	}
	closeFingerprintHTTPResponse(t, response)
	freshOff := <-captures
	if freshOff.headers.Get("X-Codex-Installation-Id") != "" || freshOff.headers.Get("Session-Id") != "original-session" || freshOff.headers.Get("Thread-Id") != "original-thread" || freshOff.headers.Get("X-Codex-Turn-Metadata") != headers.Get("X-Codex-Turn-Metadata") {
		t.Fatal("a fresh-context off execution reused a prior sent turn's fingerprint")
	}
}

func TestCodexFingerprintArbitraryCredentialChangesRestoreManagedOriginals(t *testing.T) {
	server, captures := fingerprintArbitraryServer(t)
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	exec := NewCodexExecutor(cfg)
	originalBody := []byte("opaque live contract\x00bytes")
	request, errRequest := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/live", bytes.NewReader(originalBody))
	if errRequest != nil {
		t.Fatal(errRequest)
	}
	request.Header = http.Header{"Session-Id": {"original-session"}, "Thread-Id": {"original-thread"}, "User-Agent": {"original-client"}, "Originator": {"original-origin"}, "Version": {"original-version"}, "X-Codex-Turn-Metadata": {`{"turn_id":"original-turn","unknown":"kept"}`}}
	originalHeaders := request.Header.Clone()
	first := fingerprintExecutorAuth(server.URL)
	if errPrepare := exec.PrepareRequest(request, first); errPrepare != nil {
		t.Fatal(errPrepare)
	}
	firstSnapshot := helps.CodexFingerprintFromContext(request.Context())
	if errPrepare := exec.PrepareRequest(request, first); errPrepare != nil {
		t.Fatal(errPrepare)
	}
	if repeated := helps.CodexFingerprintFromContext(request.Context()); repeated == nil || repeated.Turn != firstSnapshot.Turn || repeated.Thread != firstSnapshot.Thread {
		t.Fatal("direct preparation retry changed the turn snapshot")
	}
	other := first.Clone()
	other.ID = "other-oauth"
	other.Metadata["codex_fingerprint"] = map[string]any{"seed": "11223344-5566-7788-99aa-bbccddeeff00", "algorithm_version": 1}
	if errPrepare := exec.PrepareRequest(request, other); errPrepare != nil {
		t.Fatal(errPrepare)
	}
	otherSnapshot := helps.CodexFingerprintFromContext(request.Context())
	if otherSnapshot == nil || otherSnapshot.Installation == firstSnapshot.Installation || otherSnapshot.Turn == firstSnapshot.Turn || otherSnapshot.Source.Session != "original-session" || otherSnapshot.Source.Thread != "original-thread" {
		t.Fatal("credential switch inherited a prior credential's rewritten source")
	}
	for _, negative := range []*cliproxyauth.Auth{
		{ID: "off-oauth", Provider: "codex", ProxyURL: "direct", Attributes: map[string]string{"base_url": server.URL}, Metadata: map[string]any{"access_token": "synthetic-off", "codex_fingerprint": map[string]any{"mode": "off"}}},
		{ID: "api-key", Provider: "codex", ProxyURL: "direct", Attributes: map[string]string{"base_url": server.URL, "api_key": "synthetic-key"}},
	} {
		if errPrepare := exec.PrepareRequest(request, negative); errPrepare != nil {
			t.Fatal(errPrepare)
		}
		if helps.CodexFingerprintFromContext(request.Context()) != nil {
			t.Fatal("negative credential retained old TLS/snapshot context")
		}
		for _, key := range []string{"Session-Id", "Thread-Id", "User-Agent", "Originator", "Version", "X-Codex-Turn-Metadata", "X-Codex-Installation-Id", "X-Codex-Window-Id", "X-Client-Request-Id"} {
			if request.Header.Get(key) != originalHeaders.Get(key) {
				t.Fatalf("negative credential retained changed carrier %s", key)
			}
		}
	}
	request.Body = io.NopCloser(bytes.NewReader(originalBody))
	response, errSend := exec.HttpRequest(t.Context(), other, request)
	if errSend != nil {
		t.Fatal(errSend)
	}
	closeFingerprintHTTPResponse(t, response)
	got := <-captures
	if !bytes.Equal(got.body, originalBody) || got.headers.Get("Thread-Id") != otherSnapshot.Thread || ojson.Get(got.headers.Get("X-Codex-Turn-Metadata"), "turn_id").String() != otherSnapshot.Turn {
		t.Fatal("send rebuilt business data or lost credential-scoped retry snapshot")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, errCanceled := exec.HttpRequest(canceled, other, request); !errors.Is(errCanceled, context.Canceled) {
		t.Fatalf("explicit send cancellation was not retained: %v", errCanceled)
	}
}

func TestCodexFingerprintContentDerivedCachePreservedWithoutInventingThread(t *testing.T) {
	captures := make(chan fingerprintRequestCapture, 1)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	auth := fingerprintExecutorAuth(server.URL)
	req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[{"role":"user","content":"same text is not proof of same real thread"}]}`), Metadata: map[string]any{core.DerivedSessionIDMetadataKey: "ctx:v1:synthetic-content-derived"}}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
	if _, errExecute := NewCodexExecutor(cfg).Execute(t.Context(), auth, req, opts); errExecute != nil {
		t.Fatal(errExecute)
	}
	got := <-captures
	if ojson.GetBytes(got.body, "prompt_cache_key").String() != helps.ProviderSessionUUID("codex", req.Metadata) {
		t.Fatal("content-derived cache fallback was treated as a proven client-session default")
	}
	if ojson.GetBytes(got.body, "client_metadata.thread_id").String() != ojson.GetBytes(got.body, "client_metadata.session_id").String() {
		t.Fatal("content-derived cache identity invented a logical fingerprint thread")
	}
	prepared, errPrepare := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(t.Context(), auth, req, opts)
	if errPrepare != nil {
		t.Fatal(errPrepare)
	}
	if ojson.GetBytes(prepared.clientBody, "prompt_cache_key").String() != helps.ProviderSessionUUID("codex", req.Metadata) || prepared.fingerprint.Source.CacheSource != "gateway-derived-default" {
		t.Fatal("WS cache or source classification disagreed with the HTTP contract")
	}
}

func TestCodexFingerprintCountTokensRemainsLocalWithMissingSeed(t *testing.T) {
	dir := t.TempDir()
	auth := fingerprintExecutorAuth("http://127.0.0.1:1")
	delete(auth.Metadata, "codex_fingerprint")
	auth.Attributes[cliproxyauth.AttributePath] = filepath.Join(dir, "must-not-be-created.json")
	req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[{"role":"user","content":"count locally"}]}`)}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
	before, errBefore := NewCodexExecutor(fingerprintWebsocketConfig(config.CodexFingerprintOff)).CountTokens(t.Context(), auth, req, opts)
	if errBefore != nil {
		t.Fatal(errBefore)
	}
	after, errAfter := NewCodexExecutor(fingerprintWebsocketConfig(config.CodexFingerprintFull)).CountTokens(t.Context(), auth, req, opts)
	if errAfter != nil || !bytes.Equal(before.Payload, after.Payload) {
		t.Fatalf("local count changed or required identity readiness: %v", errAfter)
	}
	entries, errRead := os.ReadDir(dir)
	if errRead != nil || len(entries) != 0 {
		t.Fatal("local token count created permanent identity or a lockfile")
	}
}

func TestCodexFingerprintRestrictedBodyContractsOnlyRewriteExistingCarriers(t *testing.T) {
	for _, siwc := range []bool{false, true} {
		for _, endpoint := range []string{"responses", "compact", "images"} {
			if !siwc && endpoint == "responses" {
				continue
			}
			for _, metadata := range []string{"", `,"client_metadata":{"unknown":{"keep":true}}`, `,"client_metadata":[]`, `,"client_metadata":{"thread-id":"old-thread","unknown":{"keep":true}}`} {
				t.Run(fmt.Sprintf("siwc=%t/%s/%s", siwc, endpoint, metadata), func(t *testing.T) {
					captures := make(chan fingerprintRequestCapture, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captures <- fingerprintRequestCapture{r.Header.Clone(), body}
						if endpoint == "responses" {
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"synthetic\",\"status\":\"completed\",\"output\":[]}}\n\n")
						} else {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"id":"synthetic","output":[],"data":[{"b64_json":"c3ludGhldGlj"}]}`)
						}
					}))
					defer server.Close()
					cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintFull}}}
					auth := fingerprintExecutorAuth(server.URL)
					if siwc {
						auth.Metadata["use_siwc"] = true
						auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
					}
					payload := []byte(`{"input":[]` + metadata + `}`)
					req := core.Request{Model: "gpt-6-astra", Payload: payload}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"source-session"}, "Thread-Id": {"source-thread"}}}
					if endpoint == "compact" {
						opts.Alt = "responses/compact"
					} else if endpoint == "images" {
						req.Model = "gpt-image-2.5-flare"
						req.Payload = []byte(`{"model":"gpt-image-2.5-flare","prompt":"synthetic picture"` + metadata + `}`)
						opts.SourceFormat = sdktranslator.FromString("openai-image")
						opts.Metadata = map[string]any{core.RequestPathMetadataKey: "/v1/images/generations"}
					}
					if _, errExecute := NewCodexExecutor(cfg).Execute(t.Context(), auth, req, opts); errExecute != nil {
						t.Fatal(errExecute)
					}
					got := <-captures
					if got.headers.Get("X-Codex-Installation-Id") == "" || got.headers.Get("User-Agent") != helps.CodexFingerprintUserAgent {
						t.Fatal("restricted body endpoint omitted shared application identity")
					}
					original := ojson.GetBytes(req.Payload, "client_metadata")
					observed := ojson.GetBytes(got.body, "client_metadata")
					if original.Get("thread-id").Exists() {
						if observed.Get("thread-id").String() != got.headers.Get("Thread-Id") || observed.Get("thread_id").Exists() || observed.Get("session_id").Exists() || observed.Get("turn_id").Exists() || observed.Get("unknown.keep").Bool() != true {
							t.Fatal("restricted endpoint added canonical fields or lost existing data")
						}
					} else if original.Raw != observed.Raw {
						t.Fatalf("restricted endpoint invented or repaired outer metadata: original=%s observed=%s", original.Raw, observed.Raw)
					}
				})
			}
		}
	}
}

func TestCodexFingerprintArbitrarySIWCPartitionUsesOriginalClientHeaders(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
			server, captures := fingerprintArbitraryServer(t)
			defer server.Close()
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
			manager := cliproxyauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			manager.RegisterExecutor(NewCodexExecutor(cfg))
			auth := fingerprintExecutorAuth(server.URL)
			auth.Metadata["access_token"] = "synthetic-original-oauth"
			auth.Metadata["use_siwc"] = true
			auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc-oauth"}
			registered, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), auth)
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			userAgent := "compat-client/1.0"
			wantToken := "Bearer synthetic-siwc-oauth"
			if native {
				userAgent = "codex-tui/0.154.0"
				wantToken = "Bearer synthetic-original-oauth"
			}
			headers := http.Header{"User-Agent": {userAgent}, "Session-Id": {"source-session"}}
			body := []byte(`{"capabilities":["synthetic"]}`)
			request, errRequest := manager.NewHttpRequest(t.Context(), registered, http.MethodPost, server.URL+"/live/capabilities", body, headers)
			if errRequest != nil {
				t.Fatal(errRequest)
			}
			if request.Header.Get("Authorization") != wantToken {
				t.Fatal("initial fingerprint profile changed selected SIWC token partition")
			}
			response, errSend := manager.HttpRequest(t.Context(), registered, request)
			if errSend != nil {
				t.Fatal(errSend)
			}
			closeFingerprintHTTPResponse(t, response)
			got := <-captures
			if got.headers.Get("Authorization") != wantToken || got.headers.Get("User-Agent") != helps.CodexFingerprintUserAgent || !bytes.Equal(got.body, body) {
				t.Fatal("prepare-then-send used rewritten profile for SIWC selection or changed endpoint body")
			}
			alpha, errRequest := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://chatgpt.com/backend-api/codex/alpha/search", bytes.NewReader(body))
			if errRequest != nil {
				t.Fatal(errRequest)
			}
			alpha.Header = headers.Clone()
			for range 2 {
				if errPrepare := NewCodexExecutor(cfg).PrepareRequest(alpha, registered); errPrepare != nil {
					t.Fatal(errPrepare)
				}
				if alpha.Header.Get("Authorization") != "Bearer synthetic-original-oauth" {
					t.Fatal("Alpha Search did not preserve its original OAuth partition")
				}
			}
		})
	}
}

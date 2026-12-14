package executor

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func turnStateAuth(base, profile, account string) *cliproxyauth.Auth {
	auth := fingerprintExecutorAuth(base)
	auth.ID = "turn-state-" + account
	auth.Metadata["account_id"] = account
	auth.Metadata["access_token"] = account
	auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = profile
	return auth
}

func turnStateHTTPCall(t *testing.T, ctx context.Context, exec *CodexExecutor, auth *cliproxyauth.Auth, state string, stream bool) http.Header {
	t.Helper()
	body := []byte(`{"input":[]}`)
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body,
		Headers: http.Header{"Session-Id": {"shared-original-session"}, "X-Codex-Turn-State": {state}}}
	req := core.Request{Model: "gpt-6-astra", Payload: body}
	if !stream {
		result, err := exec.Execute(ctx, auth.Clone(), req, opts)
		if err != nil {
			t.Fatal(err)
		}
		return result.Headers
	}
	result, err := exec.ExecuteStream(ctx, auth.Clone(), req, opts)
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
	}
	return result.Headers
}

func TestCodexFingerprintTurnStateKnownAccountHTTP(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, profile := range []string{"legacy-v1", "isolated-v2"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%v", mode, profile, stream), func(t *testing.T) {
					state := "minted-" + t.Name()
					captures := make(chan http.Header, 8)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						captures <- r.Header.Clone()
						if r.Header.Get("Authorization") == "Bearer account-a" {
							w.Header().Set("X-Codex-Turn-State", state)
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"state-response\",\"status\":\"completed\",\"output\":[]}}\n\n")
					}))
					defer server.Close()
					exec := NewCodexExecutor(fingerprintWebsocketConfig(mode))
					a, b := turnStateAuth(server.URL, profile, "account-a"), turnStateAuth(server.URL, profile, "account-b")
					caller := usage.WithAPIKey(t.Context(), t.Name()+"-caller")
					if header := turnStateHTTPCall(t, caller, exec, a, "", stream); header.Get("X-Codex-Turn-State") != state {
						t.Fatal("the successful response did not expose the issuer's state")
					}
					<-captures
					turnStateHTTPCall(t, caller, exec, a, state, stream)
					if (<-captures).Get("X-Codex-Turn-State") != state {
						t.Fatal("same-account echo changed")
					}
					turnStateHTTPCall(t, caller, exec, b, state, stream)
					if got := (<-captures).Get("X-Codex-Turn-State"); got != "" {
						t.Fatalf("known account-a state was sent under account-b: %q", got)
					}
					turnStateHTTPCall(t, caller, exec, b, "unknown-"+state, stream)
					if (<-captures).Get("X-Codex-Turn-State") != "unknown-"+state {
						t.Fatal("an unobserved state was treated as foreign")
					}
					turnStateHTTPCall(t, usage.WithAPIKey(t.Context(), t.Name()+"-other-caller"), exec, b, state, stream)
					if (<-captures).Get("X-Codex-Turn-State") != state {
						t.Fatal("one caller's provenance affected an unrelated caller")
					}
					b.Attributes["header:X-Codex-Turn-State"] = state
					turnStateHTTPCall(t, caller, exec, b, state, stream)
					if (<-captures).Get("X-Codex-Turn-State") != state {
						t.Fatal("explicit operator header did not retain final priority")
					}
				})
			}
		}
	}
}

func TestCodexFingerprintTurnStateKnownAccountWebsocket(t *testing.T) {
	for _, profile := range []string{"legacy-v1", "isolated-v2"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", profile, stream), func(t *testing.T) {
				state := "minted-" + t.Name()
				captures := make(chan http.Header, 4)
				var count atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					captures <- r.Header.Clone()
					responseHeaders := http.Header{}
					if r.Header.Get("Authorization") == "Bearer account-a" {
						responseHeaders.Set("X-Codex-Turn-State", state)
					}
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, responseHeaders)
					if err != nil {
						t.Error(err)
						return
					}
					defer func() { _ = conn.Close() }()
					for {
						if _, _, err = conn.ReadMessage(); err != nil {
							return
						}
						id := fmt.Sprintf("turn-state-response-%d", count.Add(1))
						doc := ojson.NewDocString(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)
						if err = doc.Set("response.id", id); err != nil {
							t.Error(err)
							return
						}
						if err = conn.WriteMessage(websocket.TextMessage, doc.Bytes()); err != nil {
							return
						}
					}
				}))
				defer server.Close()
				exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(config.CodexFingerprintFull))
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession("ws-state-owner-a")
				defer exec.CloseExecutionSession("ws-state-owner-b")
				send := func(auth *cliproxyauth.Auth, value, owner string) {
					t.Helper()
					body := []byte(`{"input":[]}`)
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body,
						Headers:  http.Header{"Session-Id": {"same-session"}, "X-Codex-Turn-State": {value}},
						Metadata: map[string]any{core.ExecutionSessionMetadataKey: owner}}
					req := core.Request{Model: "gpt-6-astra", Payload: body}
					ctx := usage.WithAPIKey(t.Context(), t.Name())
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
				}
				a, b := turnStateAuth(server.URL, profile, "account-a"), turnStateAuth(server.URL, profile, "account-b")
				send(a, "", "ws-state-owner-a")
				<-captures
				send(b, state, "ws-state-owner-b")
				if got := (<-captures).Get("X-Codex-Turn-State"); got != "" {
					t.Fatalf("known account-a handshake state was sent under account-b: %q", got)
				}
			})
		}
	}
}

func TestCodexFingerprintTurnStateHeadersThenCancellation(t *testing.T) {
	state := "cancelled-" + t.Name()
	observed := make(chan http.Header, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observed <- r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasSuffix(r.Header.Get("Authorization"), "account-a") {
			w.Header().Set("X-Codex-Turn-State", state)
			_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"cancelled-response\"}}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"after-cancellation\",\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	defer server.Close()
	defer close(release)
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintFull)
	cfg.Codex.StreamBootstrapBuffering = false
	exec := NewCodexExecutor(cfg)
	a, b := turnStateAuth(server.URL, "isolated-v2", "account-a"), turnStateAuth(server.URL, "isolated-v2", "account-b")
	caller := usage.WithAPIKey(t.Context(), t.Name())
	ctx, cancel := context.WithCancel(caller)
	body := []byte(`{"input":[]}`)
	result, err := exec.ExecuteStream(ctx, a, core.Request{Model: "gpt-6-astra", Payload: body}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if result.Headers.Get("X-Codex-Turn-State") != state {
		cancel()
		t.Fatal("state was not exposed before cancellation")
	}
	cancel()
	for range result.Chunks {
	}
	<-observed
	turnStateHTTPCall(t, caller, exec, b, state, false)
	if got := (<-observed).Get("X-Codex-Turn-State"); got != "" {
		t.Fatalf("state exposed before cancellation lost its known issuer: %q", got)
	}
}

func TestCodexFingerprintTurnStateDiscardedAttemptKeepsExactOrigins(t *testing.T) {
	stateA, stateB := "accepted-a-"+t.Name(), "discarded-b-"+t.Name()
	var phase atomic.Int32
	captures := make(chan http.Header, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		captures <- r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		switch phase.Load() {
		case 0, 4:
			w.Header().Set("X-Codex-Turn-State", stateA)
		case 1:
			w.Header().Set("X-Codex-Turn-State", stateB)
			_, _ = io.WriteString(w, "data: "+codexCreatedEvent+"\n\ndata: "+codexOverloadEvent+"\n\n")
			return
		case 2:
			w.Header().Set("X-Codex-Turn-State", stateA)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"rejected"}`)
			return
		}
		_, _ = io.WriteString(w, "data: "+codexCompletedEventBody+"\n\n")
	}))
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintFull)
	cfg.Codex.StreamBootstrapBuffering = true
	exec := NewCodexExecutor(cfg)
	a, b := turnStateAuth(server.URL, "isolated-v2", "account-a"), turnStateAuth(server.URL, "isolated-v2", "account-b")
	// The last exchange deliberately leaves a shared issuer in the process store.
	caller := usage.WithAPIKey(t.Context(), t.Name()+"-"+rand.Text())
	turnStateHTTPCall(t, caller, exec, a, "", false)
	<-captures
	phase.Store(1)
	body := []byte(`{"input":[]}`)
	req, opts := core.Request{Model: "gpt-6-astra", Payload: body}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
	result, err := exec.ExecuteStream(caller, b, req, opts)
	if err == nil || result != nil {
		t.Fatalf("fixture must discard bootstrap before a stream result: result=%v err=%v", result, err)
	}
	<-captures
	phase.Store(2)
	if _, err = exec.Execute(caller, b, req, opts); err == nil {
		t.Fatal("fixture's 401 response was accepted")
	}
	<-captures
	phase.Store(3)
	for _, check := range []struct {
		auth  *cliproxyauth.Auth
		state string
		want  string
	}{
		{a, stateA, stateA}, {b, stateA, ""},
		{a, stateB, ""}, {b, stateB, stateB},
		{b, "unknown-" + stateA, "unknown-" + stateA},
	} {
		turnStateHTTPCall(t, caller, exec, check.auth, check.state, false)
		if got := (<-captures).Get("X-Codex-Turn-State"); got != check.want {
			t.Fatalf("after discarded/rejected attempt echo %q = %q, want %q", check.state, got, check.want)
		}
	}
	// Successfully observing the exact same blob from B makes its issuer
	// ambiguous. This differs from an unrelated B blob or a rejected header.
	phase.Store(4)
	turnStateHTTPCall(t, caller, exec, b, "", false)
	<-captures
	phase.Store(3)
	turnStateHTTPCall(t, caller, exec, b, stateA, false)
	if got := (<-captures).Get("X-Codex-Turn-State"); got != stateA {
		t.Fatal("a genuinely ambiguous issuer was treated as known foreign")
	}
}

func TestCodexFingerprintTurnStateSDKReprepareAllValues(t *testing.T) {
	state := "issued-" + t.Name()
	captures := make(chan http.Header, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		captures <- r.Header.Clone()
		if r.Header.Get("Authorization") == "Bearer account-a" {
			w.Header().Set("X-Codex-Turn-State", state)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+codexCompletedEventBody+"\n\n")
	}))
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintDevice)
	exec := NewCodexExecutor(cfg)
	a, b := turnStateAuth(server.URL, "isolated-v2", "account-a"), turnStateAuth(server.URL, "isolated-v2", "account-b")
	caller := usage.WithAPIKey(t.Context(), t.Name())
	turnStateHTTPCall(t, caller, exec, a, "", false)
	<-captures
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(exec)
	for _, selected := range []*cliproxyauth.Auth{a, b} {
		if _, err := manager.Register(cliproxyauth.WithSkipPersist(caller), selected); err != nil {
			t.Fatal(err)
		}
	}
	original := http.Header{"X-Codex-Turn-State": {"unknown", state, state}, "x-codex-turn-state": {state, "other-unknown"}}
	request, err := manager.NewHttpRequest(caller, b, http.MethodGet, server.URL+"/opaque", nil, original)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(request.Header["X-Codex-Turn-State"], []string{"unknown"}) || !reflect.DeepEqual(request.Header["x-codex-turn-state"], []string{"other-unknown"}) {
		t.Fatalf("B preparation retained a known foreign duplicate: %v", request.Header)
	}
	if err = manager.PrepareHttpRequest(caller, a, request); err != nil {
		t.Fatal(err)
	}
	for name, values := range original {
		if !reflect.DeepEqual(request.Header[name], values) {
			t.Fatalf("A reprepare lost original multi-value header: %s=%v", name, request.Header[name])
		}
	}
	response, err := manager.HttpRequest(caller, b, request)
	if err != nil {
		t.Fatal(err)
	}
	closeFingerprintHTTPResponse(t, response)
	got := (<-captures).Values("X-Codex-Turn-State")
	if len(got) != 2 || (got[0] != "unknown" && got[1] != "unknown") || (got[0] != "other-unknown" && got[1] != "other-unknown") {
		t.Fatalf("actual SDK send retained foreign duplicates or lost unknowns: %v", got)
	}
}

func TestCodexFingerprintTurnStateModelHeaderFinalPriority(t *testing.T) {
	state := "model-explicit-" + t.Name()
	captures := make(chan http.Header, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		captures <- r.Header.Clone()
		w.Header().Set("X-Codex-Turn-State", state)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+codexCompletedEventBody+"\n\n")
	}))
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintFull)
	exec := NewCodexExecutor(cfg)
	a, b := turnStateAuth(server.URL, "isolated-v2", "account-a"), turnStateAuth(server.URL, "isolated-v2", "account-b")
	caller := usage.WithAPIKey(t.Context(), t.Name())
	turnStateHTTPCall(t, caller, exec, a, "", false)
	<-captures
	const model = "fingerprint-turn-state-model-override"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Codex-Turn-State": state}}}})
	t.Cleanup(func() { reg.UnregisterClient(t.Name()) })
	req := core.Request{Model: model, Payload: []byte(`{"input":[]}`)}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Codex-Turn-State": {state}}}
	preparedWS, err := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(caller, b, req, opts)
	if err != nil || preparedWS.wsHeaders.Get("X-Codex-Turn-State") != state {
		t.Fatalf("explicit WS model override lost its final priority: %v", err)
	}
	if _, err := exec.Execute(caller, b, req, opts); err != nil {
		t.Fatal(err)
	}
	if got := (<-captures).Get("X-Codex-Turn-State"); got != state {
		t.Fatal("explicit model override lost its final priority")
	}
}

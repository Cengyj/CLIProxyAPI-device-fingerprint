package executor

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexFingerprintIneligibleWire(t *testing.T) {
	for _, source := range []string{"runtime", "runtime-filename", "configured-key", "json-key", "foreign", "empty-provider", "refresh-only-file", "unselected-siwc-file"} {
		t.Run(source, func(t *testing.T) {
			httpPeer, captures := fingerprintHTTPServer(t, false)
			wsPeer, frames, _ := newCodexDeviceWSServer(t)
			makeAuth := func(base string) *coreauth.Auth {
				auth := codexOAuthTestAuth(base)
				auth.ID = "selected.json"
				auth.Metadata["codex_device_fingerprint"] = "full"
				switch source {
				case "runtime-filename":
					auth.FileName = "selected.json"
					auth.Attributes[coreauth.AttributePath] = "selected.json"
				case "configured-key":
					auth = codexAPIKeyTestAuth(base)
				case "json-key":
					auth.Metadata["api_key"] = "synthetic-test-key"
					auth.BindFileSnapshot(auth.ID, []byte(`{"type":"codex","api_key":"synthetic-test-key","access_token":"oauth-token"}`))
				case "refresh-only-file", "unselected-siwc-file":
					delete(auth.Metadata, "access_token")
					delete(auth.Metadata, "codex_device_fingerprint")
					if source == "refresh-only-file" {
						auth.Metadata["refresh_token"] = "fixture-refresh"
						auth.BindFileSnapshot(auth.ID, []byte(`{"type":"codex","refresh_token":"fixture-refresh"}`))
					} else {
						auth.Metadata["siwc"] = map[string]any{"access_token": "unused-inner"}
						auth.BindFileSnapshot(auth.ID, []byte(`{"type":"codex","siwc":{"access_token":"unused-inner"}}`))
					}
					if !auth.IsActiveCodexFileCredential() {
						t.Fatal("file origin lost before branch selection")
					}
				case "foreign", "empty-provider":
					auth.Provider = "claude"
					if source == "empty-provider" {
						auth.Provider = ""
					}
					auth.BindFileSnapshot(auth.ID, []byte(`{"type":"codex","access_token":"oauth-token"}`))
				}
				return auth
			}
			check := func(headers http.Header, body []byte) {
				t.Helper()
				if id := ojson.GetBytes(body, "client_metadata.x-codex-installation-id").String(); id != "client-device" {
					t.Fatalf("changed client installation ID to %q", id)
				}
				if got := headers.Get("X-Codex-Installation-Id"); got != "" {
					t.Fatalf("injected installation header %q", got)
				}
				if got := ojson.GetBytes(body, "client_metadata.x-codex-turn-metadata").String(); ojson.Get(got, "session_id").String() != "session-original" {
					t.Fatalf("rewrote turn metadata %s", got)
				}
			}
			for _, mode := range []string{"off", "device", "session", "full"} {
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}}
				httpExec, wsExec := NewCodexExecutor(cfg), NewCodexWebsocketsExecutor(cfg)
				wsExec.store = &codexWebsocketSessionStore{}
				opts := core.Options{SourceFormat: translator.FormatOpenAIResponse}
				req := core.Request{Model: "gpt-5.4", Payload: []byte(fingerprintHTTPBody)}
				for _, stream := range []bool{false, true} {
					fingerprintRunHTTP(t, t.Context(), httpExec, makeAuth(httpPeer.URL), req, opts, stream)
					httpAttempt := <-captures
					check(httpAttempt.headers, httpAttempt.body)
					if err := runCodexDeviceWSTurn(t, wsExec, t.Context(), makeAuth(wsPeer.URL), opts, fingerprintHTTPBody, stream); err != nil {
						t.Fatal(err)
					}
					wsAttempt := <-frames
					check(wsAttempt.headers, wsAttempt.body)
				}
				opts.Alt = "responses/compact"
				fingerprintRunHTTP(t, t.Context(), httpExec, makeAuth(httpPeer.URL), req, opts, false)
				compact := <-captures
				check(compact.headers, compact.body)
			}
		})
	}
}

func TestCodexRetiredFileHTTPDispatch(t *testing.T) {
	peer, captures := fingerprintHTTPServer(t, false)
	manager := coreauth.NewManager(nil, nil, nil)
	auth, err := manager.Register(t.Context(), fingerprintHTTPAuth(peer.URL))
	if err != nil {
		t.Fatal(err)
	}
	exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
	req := core.Request{Model: "gpt-5.4", Payload: []byte(fingerprintHTTPBody)}
	opts := core.Options{SourceFormat: translator.FormatOpenAIResponse}
	prepared, body, err := exec.cacheHelper(t.Context(), opts.SourceFormat, peer.URL+"/responses", req, req.Payload, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Body.Close()

	manager.Remove(t.Context(), auth.ID)
	if _, err = doCodexRequest(peer.Client(), prepared, auth, body, func(*http.Request) {}, nil); !errors.Is(err, errCodexFileRetired) {
		t.Fatalf("request prepared before removal returned %v", err)
	}
	if _, err = exec.Execute(t.Context(), auth, req, opts); !errors.Is(err, errCodexFileRetired) {
		t.Fatalf("execute returned %v", err)
	}
	if _, err = exec.ExecuteStream(t.Context(), auth, req, opts); !errors.Is(err, errCodexFileRetired) {
		t.Fatalf("stream returned %v", err)
	}
	opts.Alt = "responses/compact"
	if _, err = exec.Execute(t.Context(), auth, req, opts); !errors.Is(err, errCodexFileRetired) {
		t.Fatalf("compact returned %v", err)
	}
	if len(captures) != 0 {
		t.Fatalf("retired file sent %d upstream requests", len(captures))
	}
}

func TestCodexRetiredFileRejectsPlainRetry(t *testing.T) {
	manager := coreauth.NewManager(nil, nil, nil)
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
	exec := NewCodexExecutor(cfg)
	var attempts atomic.Int32
	const id = "device-http.json"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		manager.Remove(r.Context(), id)
		w.WriteHeader(http.StatusUnsupportedMediaType)
	}))
	t.Cleanup(peer.Close)
	auth, err := manager.Register(t.Context(), fingerprintHTTPAuth(peer.URL))
	if err != nil {
		t.Fatal(err)
	}
	req := core.Request{Model: "gpt-5.4", Payload: []byte(fingerprintHTTPBody)}
	prepared, body, err := exec.cacheHelper(t.Context(), translator.FormatOpenAIResponse, peer.URL+"/responses", req, req.Payload, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Body.Close()
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	compressed, err := http.NewRequestWithContext(prepared.Context(), prepared.Method, prepared.URL.String(), bytes.NewReader(encoder.EncodeAll(body, nil)))
	if err != nil {
		t.Fatal(err)
	}
	compressed.Header.Set("Content-Encoding", "zstd")
	if _, err = doCodexRequest(peer.Client(), compressed, auth, body, func(*http.Request) {}, nil); !errors.Is(err, errCodexFileRetired) || attempts.Load() != 1 {
		t.Fatalf("retired file compression retry, attempts=%d err=%v", attempts.Load(), err)
	}
}

func TestCodexReplayOwnerUsesOriginalThreadHierarchy(t *testing.T) {
	auth := fingerprintHTTPAuth("http://localhost")
	const route = "http://localhost/responses"
	exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
	policy, _ := exec.resolveDeviceAttempt(auth, false, route)
	if !policy.Enabled {
		t.Fatal("expected an eligible file selection")
	}
	owner := codexReplayOwner{policy: policy, auth: auth, route: route}
	key := func(child, parent, canonical string) string {
		identity := ojson.NewDocString(`{"session_id":"same-session"}`)
		_ = identity.Set("agent_id", child)
		_ = identity.Set("parent_session_id", parent)
		doc := ojson.NewDocString(`{"model":"gpt-5.4","messages":[]}`)
		_ = doc.Set("metadata.user_id", identity.String())
		req := core.Request{Payload: doc.Bytes()}
		opts := core.Options{Metadata: map[string]any{core.CallerScopeMetadataKey: "same-caller"}}
		if canonical != "" {
			opts.Metadata[core.CanonicalSessionIDMetadataKey] = canonical
			opts.Metadata[core.ParentSessionIDMetadataKey] = parent
		}
		return owner.sessionKey(t.Context(), translator.FormatClaude, req, opts, doc)
	}
	first := key("child-a", "parent-a", "")
	if first == "" || first != key("child-a", "parent-a", "") ||
		first == key("child-b", "parent-a", "") || first == key("child-a", "parent-b", "") {
		t.Fatal("payload-only child or parent ownership was lost")
	}
	if key("child-a", "parent-a", "session") == key("child-a", "parent-b", "session") ||
		key("child-a", "parent-a", "thread-a") == key("child-a", "parent-a", "thread-b") {
		t.Fatal("dispatched thread hierarchy was lost")
	}
}

func assertRetiredCodexHTTP(t *testing.T, exec *CodexExecutor, auth *coreauth.Auth, req core.Request, opts core.Options, stream bool) {
	t.Helper()
	var err error
	if stream {
		_, err = exec.ExecuteStream(t.Context(), auth, req, opts)
	} else {
		_, err = exec.Execute(t.Context(), auth, req, opts)
	}
	if !errors.Is(err, errCodexFileRetired) {
		t.Fatalf("superseded Codex file selection returned %v", err)
	}
}

func TestCodexWebsocketModeSwitchRequiresFreshHandshake(t *testing.T) {
	for _, stream := range []bool{false, true} {
		peer, frames, connections := newCodexDeviceWSServer(t)
		exec := NewCodexWebsocketsExecutor(&config.Config{})
		exec.store = &codexWebsocketSessionStore{}
		t.Cleanup(func() { exec.CloseExecutionSession(t.Name()) })
		opts := managedInstructionsOptions(t)
		auth := codexDeviceWSAuth(peer.URL)
		const create = `{"model":"gpt-5.4","input":[]}`
		for i, mode := range []string{"device", "session", "full", "session", "device"} {
			before := connections.Load()
			auth.Metadata["codex_device_fingerprint"] = mode
			if i != 0 {
				err := runCodexDeviceWSTurn(t, exec, core.WithRequiredUpstreamWebsocket(t.Context()), auth, opts, `{"input":[],"previous_response_id":"r0"}`, stream)
				if !core.IsUpstreamWebsocketReplayRequired(err) || len(frames) != 0 || connections.Load() != before {
					t.Fatalf("mode change to %s forwarded a bound continuation, err=%v", mode, err)
				}
			}
			for turn := 0; turn < 2; turn++ {
				if err := runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, create, stream); err != nil {
					t.Fatal(err)
				}
				if frame := <-frames; frame.connection != before+1 || connections.Load() != before+1 {
					t.Fatalf("%s turn %d used connection %d, want %d", mode, turn, frame.connection, before+1)
				}
			}
		}
	}
}

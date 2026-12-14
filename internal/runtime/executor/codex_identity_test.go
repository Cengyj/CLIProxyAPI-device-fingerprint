package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	internalcache "github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type codexIdentityWire struct {
	conn    int32
	path    string
	headers http.Header
	body    []byte
}

const identityPayload = `{"model":"gpt-5.5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"prompt_cache_key":"explicit-cache","client_metadata":{"session_id":"frame-session","x-codex-installation-id":"original","x-codex-turn-metadata":"{\"thread_id\":\"inner-thread\",\"turn_id\":9007199254740993}"}}`
const identityDone = `{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.5","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`

func codexIdentityServer(t *testing.T) (string, <-chan codexIdentityWire) {
	t.Helper()
	return codexIdentityServerWithRetry(t, false)
}

func codexIdentityServerWithRetry(t *testing.T, unauthorized bool) (string, <-chan codexIdentityWire) {
	return codexIdentityTestUpstream(t, unauthorized, false)
}

func codexIdentityTestUpstream(t *testing.T, unauthorized, created bool) (string, <-chan codexIdentityWire) {
	t.Helper()
	var connections atomic.Int32
	captured := make(chan codexIdentityWire, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := connections.Add(1)
		if unauthorized && n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"invalid or expired token"}}`)
			return
		}
		capture := func(body []byte) {
			h := r.Header.Clone()
			h.Del("Sec-Websocket-Key")
			captured <- codexIdentityWire{n, r.URL.Path, h, body}
		}
		if websocket.IsWebSocketUpgrade(r) {
			up := websocket.Upgrader{}
			conn, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				if errClose := conn.Close(); errClose != nil {
					t.Log(errClose)
				}
			}()
			for {
				_, body, errRead := conn.ReadMessage()
				if errRead != nil {
					return
				}
				capture(body)
				if created {
					if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_1"}}`)); errWrite != nil {
						return
					}
				}
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(identityDone)); errWrite != nil {
					return
				}
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		capture(body)
		if r.URL.Path == "/responses/compact" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"cmp_1","object":"response.compaction","output":[]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+identityDone+"\n\n")
	}))
	t.Cleanup(server.Close)
	return server.URL, captured
}

func codexIdentityFixture(url string) (*coreauth.Auth, coreexecutor.Request, coreexecutor.Options) {
	a := codexOAuthTestAuth(url)
	a.ID = "synthetic"
	a.Metadata["account_id"] = "account-A"
	a.Metadata["chatgpt_user_id"] = "user-A"
	h := http.Header{"Session-Id": {"client-session"}, "Session_id": {"other"}, "Conversation_id": {"different"}, "X-Codex-Installation-Id": {"original"}, "Thread-Id": {"client-thread"}, "X-Codex-Turn-Metadata": {`{"session_id":"turn","turn_id":"keep"}`}, "User-Agent": {"sample"}}
	return a, coreexecutor.Request{Model: "gpt-5.5", Payload: []byte(identityPayload)}, coreexecutor.Options{Headers: h, SourceFormat: translator.FormatOpenAIResponse}
}

var identityPaths = []string{"http", "sse", "compact", "ws", "ws-stream"}

func sendIdentityRequest(t *testing.T, path string, cfg *config.Config, a *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) {
	t.Helper()
	httpExec := NewCodexExecutor(cfg)
	execute, stream := httpExec.Execute, httpExec.ExecuteStream
	if path == "ws" || path == "ws-stream" {
		ws := NewCodexWebsocketsExecutor(cfg)
		execute, stream = ws.Execute, ws.ExecuteStream
	}
	if path == "compact" {
		opts.Alt = "responses/compact"
	}
	if path == "sse" || path == "ws-stream" {
		opts.Stream = true
		result, err := stream(t.Context(), a, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
		}
	} else if _, err := execute(t.Context(), a, req, opts); err != nil {
		t.Fatal(err)
	}
}

func TestCodexIdentityIsolation(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, kind := range []string{"default", "off", "invalid", "apikey", "conflict", "unknown", "other", "siwc"} {
		for _, path := range identityPaths {
			t.Run(kind+"/"+path, func(t *testing.T) {
				a, req, opts := codexIdentityFixture(url)
				cfg := &config.Config{}
				if kind != "default" {
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
				}
				if kind != "default" {
					a.Metadata["codex_convergence_mode"] = "device"
				}
				switch kind {
				case "off":
					a.Metadata["codex_convergence_mode"] = " OFF "
				case "invalid":
					a.Metadata["codex_convergence_mode"] = true
				case "apikey":
					a.Attributes["api_key"] = "test-key"
				case "conflict":
					a.Attributes["auth_kind"] = "oauth"
					a.Attributes["api_key"] = "test-key"
				case "unknown":
					delete(a.Metadata, "access_token")
				case "other":
					a.Provider = "other"
				case "siwc":
					a.Metadata["use_siwc"] = true
					a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
				}
				a.EnsureIndex()
				headers, auth := opts.Headers.Clone(), a.Clone()
				sendIdentityRequest(t, path, cfg, a, req, opts)
				got := <-wire
				if !reflect.DeepEqual(headers, opts.Headers) || !reflect.DeepEqual(auth, a) || string(req.Payload) != identityPayload {
					t.Fatal("mutated original request or credential")
				}
				if ojson.GetBytes(got.body, "client_metadata.session_id").String() != "frame-session" {
					t.Fatal("unexpected frame mapping")
				}
				t.Logf("baseline %s %s %x", kind, path, sha256.Sum256([]byte(fmt.Sprint(got.path, got.headers, string(got.body)))))
			})
		}
	}
}

func identityConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	return cfg
}

func identityRules(cfg *config.Config) {
	models := []config.PayloadModelRule{{Name: "gpt-5.5"}}
	cfg.Payload = config.PayloadConfig{
		Override: []config.PayloadRule{{Models: models, Params: map[string]any{"client_metadata.session_id": "operator", "service_tier": "priority"}}},
		Filter:   []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata.x-codex-installation-id", "prompt_cache_key"}}},
		Replace:  []config.PayloadReplaceRule{{Models: models, Target: config.PayloadReplaceTarget{Paths: []string{"input.0.content.0.text"}}, Replacements: []config.PayloadReplacement{{"hi": "hihi"}}}},
	}
}

func TestCodexIdentityWire(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, path := range identityPaths {
		for _, operators := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rules=%t", path, operators), func(t *testing.T) {
				a, req, opts := codexIdentityFixture(url)
				cfg := identityConfig()
				cfg.Codex.DisableCodexCloaking = operators
				cfg.CodexHeaderDefaults.UserAgent = "configured"
				cfg.CodexHeaderDefaults.BetaFeatures = "test-beta"
				wantUA := codexUserAgent
				if operators {
					wantUA = "configured"
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					a.Metadata["codex_convergence_mode"] = " Device "
					a.Metadata["use_siwc"] = true
					a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
					opts.Headers.Set("User-Agent", "codex_cli_rs/0.1")
					a.Attributes["header:Thread-Id"] = "operator"
					identityRules(cfg)
				}
				a.EnsureIndex()
				headers, auth := opts.Headers.Clone(), a.Clone()
				sendIdentityRequest(t, path, cfg, a, req, opts)
				got := <-wire
				if !reflect.DeepEqual(headers, opts.Headers) || !reflect.DeepEqual(auth, a) || string(req.Payload) != identityPayload {
					t.Fatal("mutated input")
				}
				const session = "client-session-74ed1d76e301f75d"
				const installation = "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"
				want := map[string]string{"X-Codex-Installation-Id": installation, "Session-Id": session, "Session_id": session, "Conversation_id": session, "Thread-Id": "client-thread-e68240dde7422351", "User-Agent": wantUA, "Authorization": "Bearer oauth-token", "X-Codex-Routing-Hint": "model=gpt-5.5"}
				ws := path == "ws" || path == "ws-stream"
				if ws {
					want["X-Codex-Beta-Features"] = "test-beta"
				}
				if operators {
					want["Thread-Id"] = "operator"
					want["X-Codex-Routing-Hint"] += ";tier=priority"
				}
				for key, value := range want {
					if values := got.headers.Values(key); len(values) != 1 || values[0] != value {
						t.Errorf("wrong or duplicate %s", key)
					}
				}
				headerTurn := got.headers.Values("X-Codex-Turn-Metadata")
				if ws && len(headerTurn) != 0 || !ws && (len(headerTurn) != 1 || ojson.Get(headerTurn[0], "session_id").String() != session) {
					t.Error("unexpected turn metadata in HTTP request or WS handshake")
				}
				body := ojson.ParseBytes(got.body)
				meta := body.Get("client_metadata")
				turn := ojson.Parse(meta.Get("x-codex-turn-metadata").String())
				if turn.Get("turn_id").Raw != "9007199254740993" {
					t.Error("turn precision lost")
				}
				if operators {
					if meta.Get("session_id").String() != "operator" || meta.Get("x-codex-installation-id").Exists() || body.Get("prompt_cache_key").Exists() || body.Get("input.0.content.0.text").String() != "hihi" {
						t.Error("final payload rules missing, repeated or undone")
					}
					return
				}
				wantSession, wantThread := session, "client-thread-e68240dde7422351"
				if ws {
					wantSession, wantThread = "frame-session-7761945389786ab8", "inner-thread-f96e7f86fa9fc600"
				}
				if meta.Get("x-codex-installation-id").String() != installation || meta.Get("session_id").String() != wantSession || turn.Get("thread_id").String() != wantThread || body.Get("prompt_cache_key").String() != "explicit-cache-d5b292b021598170" {
					t.Error("incorrect body identity or cache")
				}
			})
		}
	}
}

func TestCodexIdentityWebsocketTurnHeader(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, path := range []string{"ws", "ws-stream"} {
		for _, custom := range []bool{false, true} {
			a, req, opts := codexIdentityFixture(url)
			opts.Headers = http.Header{"X-Codex-Turn-Metadata": {`{"session_id":"client-session","thread_id":"input","turn_id":"first"}`}}
			var want []string
			if custom {
				const operator = `{"turn_id":"operator"}`
				a.Attributes["header:X-Codex-Turn-Metadata"] = operator
				want = []string{operator}
			}
			sendIdentityRequest(t, path, identityConfig(), a, req, opts)
			got := <-wire
			if !reflect.DeepEqual(got.headers.Values("X-Codex-Turn-Metadata"), want) || got.headers.Get("Session_id") != "client-session-74ed1d76e301f75d" {
				t.Errorf("%s custom=%t: turn fallback or operator precedence lost", path, custom)
			}
			turn := ojson.GetBytes(got.body, "client_metadata.x-codex-turn-metadata").String()
			if ojson.Get(turn, "thread_id").String() != "inner-thread-f96e7f86fa9fc600" || ojson.Get(turn, "turn_id").Raw != "9007199254740993" {
				t.Error("handshake changed the frame's turn")
			}
		}
	}
}

func TestCodexIdentityGinHeaders(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, ws := range []bool{false, true} {
		a, req, opts := codexIdentityFixture(url)
		inbound := httptest.NewRequest(http.MethodPost, "/responses", nil)
		inbound.Header = opts.Headers.Clone()
		original := opts.Headers
		opts.Headers = nil
		ctx := context.WithValue(t.Context(), "gin", &gin.Context{Request: inbound})
		execute := NewCodexExecutor(identityConfig()).Execute
		wantBody := "client-session-74ed1d76e301f75d"
		if ws {
			execute = NewCodexWebsocketsExecutor(identityConfig()).Execute
			wantBody = "frame-session-7761945389786ab8"
		}
		if _, err := execute(ctx, a, req, opts); err != nil {
			t.Fatal(err)
		}
		got := <-wire
		if !reflect.DeepEqual(inbound.Header, original) || got.headers.Get("Session-Id") != "client-session-74ed1d76e301f75d" ||
			got.headers.Get("Thread-Id") != "client-thread-e68240dde7422351" || ojson.GetBytes(got.body, "client_metadata.session_id").String() != wantBody {
			t.Errorf("websocket=%t: Gin header fallback and identity snapshot disagree", ws)
		}
	}
}

func TestCodexIdentityCompressionRetry(t *testing.T) {
	testCodexIdentityCompressionRetry(t, http.StatusUnsupportedMediaType)
}

func TestCodexIdentityCompressionBadRequest(t *testing.T) {
	testCodexIdentityCompressionRetry(t, http.StatusBadRequest)
}

func testCodexIdentityCompressionRetry(t *testing.T, rejected int) {
	t.Helper()
	for _, path := range []string{"http", "sse", "compact"} {
		t.Run(path, func(t *testing.T) {
			captured := make(chan codexIdentityWire, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if r.Header.Get("Content-Encoding") == "zstd" {
					d, errNew := zstd.NewReader(nil)
					if errNew != nil {
						t.Error(errNew)
						return
					}
					defer d.Close()
					raw, err = d.DecodeAll(raw, nil)
					if err != nil {
						t.Error(err)
						return
					}
					captured <- codexIdentityWire{headers: r.Header.Clone(), body: raw}
					w.WriteHeader(rejected)
					return
				}
				captured <- codexIdentityWire{headers: r.Header.Clone(), body: raw}
				if path == "compact" {
					_, _ = io.WriteString(w, `{"id":"cmp_1","object":"response.compaction","output":[]}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+identityDone+"\n\n")
			}))
			defer server.Close()
			local, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				mapped := req.Clone(req.Context())
				mapped.URL.Scheme, mapped.URL.Host, mapped.Host = local.Scheme, local.Host, local.Host
				return http.DefaultTransport.RoundTrip(mapped)
			}))
			cfg := identityConfig()
			cfg.Codex.UpstreamRequestCompression = true
			identityRules(cfg)
			a, req, opts := codexIdentityFixture("https://chatgpt.com/backend-api/codex")
			if path == "compact" {
				opts.Alt = "responses/compact"
			}
			opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}
			opts.Headers = http.Header{"X-Codex-Installation-Id": {"original"}}
			session := uuid.NewString()
			rootURL, rootWire := codexIdentityServer(t)
			rootAuth, rootReq, _ := codexIdentityFixture(rootURL)
			rootReq.Payload = codexThreadFixture(t, session, "thread-A", "", "")
			sendIdentityRequest(t, path, identityConfig(), rootAuth, rootReq, opts)
			<-rootWire
			doc := ojson.NewDoc(codexThreadFixture(t, session, "child", "thread-A", "thread-A"))
			_ = doc.Set("instructions", strings.Repeat("abc", 2000))
			_ = doc.Set("prompt_cache_key", "")
			req.Payload = doc.Bytes()
			if path == "sse" {
				opts.Stream = true
				result, errStream := NewCodexExecutor(cfg).ExecuteStream(ctx, a, req, opts)
				if errStream != nil {
					t.Fatal(errStream)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
				}
			} else if _, err = NewCodexExecutor(cfg).Execute(ctx, a, req, opts); err != nil {
				t.Fatal(err)
			}
			if len(captured) != 2 {
				t.Fatal("expected zstd retry")
			}
			first, second := <-captured, <-captured
			if first.headers.Get("Content-Encoding") != "zstd" || second.headers.Get("Content-Encoding") != "" || sha256.Sum256(first.body) != sha256.Sum256(second.body) || ojson.GetBytes(first.body, "input.0.content.0.text").String() != "hihi" {
				t.Error("payload was not finalized exactly once before compression")
			}
			turn := ojson.Parse(ojson.GetBytes(first.body, "client_metadata.x-codex-turn-metadata").String())
			if turn.Get("parent_thread_id").String() != "thread-A-074f998d7cb10365" || turn.Get("forked_from_thread_id").String() != turn.Get("parent_thread_id").String() {
				t.Error("changed parent on retry")
			}
			for _, key := range []string{"Session_id", "X-Codex-Installation-Id", "X-Codex-Routing-Hint"} {
				if first.headers.Get(key) == "" || first.headers.Get(key) != second.headers.Get(key) {
					t.Errorf("retry changed %s", key)
				}
			}
		})
	}
}

func TestCodexIdentityWSFallback(t *testing.T) {
	for _, path := range []string{"ws", "ws-stream"} {
		t.Run(path, func(t *testing.T) {
			attempts := make(chan codexIdentityWire, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				attempts <- codexIdentityWire{headers: r.Header.Clone(), body: raw}
				if websocket.IsWebSocketUpgrade(r) {
					w.WriteHeader(http.StatusUpgradeRequired)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+identityDone+"\n\n")
			}))
			defer server.Close()
			cfg := identityConfig()
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
			a, req, opts := codexIdentityFixture(server.URL)
			sendIdentityRequest(t, path, cfg, a, req, opts)
			if len(attempts) != 2 {
				t.Fatal("no HTTP fallback")
			}
			ws, post := <-attempts, <-attempts
			body := ojson.ParseBytes(post.body)
			const session = "client-session-74ed1d76e301f75d"
			if ws.headers.Get("Session-Id") != session || post.headers.Get("Session-Id") != session || body.Get("client_metadata.session_id").String() != session || body.Get("audit").Raw != `["once"]` || body.Get("prompt_cache_key").String() != "explicit-cache-d5b292b021598170" {
				t.Error("fallback did not rebuild from the original input")
			}
		})
	}
}

func TestCodexIdentityWSReuse(t *testing.T) {
	for _, change := range []string{"account", "member", "credential", "off", "caller", "request-caller", "session", "headers", "account-header", "cache-alias", "cache-match", "dynamic-alias", "model-alias", "siwc", "loss"} {
		t.Run(change, func(t *testing.T) {
			url, wire := codexIdentityServer(t)
			cfg := identityConfig()
			cfg.Codex.IdentityConvergence.InstallationID = "pinned"
			a, req, opts := codexIdentityFixture(url)
			opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name(), coreexecutor.CallerScopeMetadataKey: "caller"}
			if change == "request-caller" {
				delete(opts.Metadata, coreexecutor.CallerScopeMetadataKey)
				req.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: "caller"}
			}
			opts.Headers = http.Header{"X-Codex-Installation-Id": {"original"}}
			if change == "cache-alias" || change == "cache-match" {
				a.Attributes["header:Session_id"] = "explicit-cache-d5b292b021598170"
			}
			if change == "dynamic-alias" {
				a.Attributes["header:Conversation_id"] = "$X-Session-Alias"
				opts.Headers.Set("X-Session-Alias", "explicit-cache-d5b292b021598170")
			}
			setModelAlias := func(alias string) {
				req.Model = "codex-identity-model-alias"
				reg := registry.GetGlobalRegistry()
				reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: req.Model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"conversation_id": alias}}}})
			}
			if change == "model-alias" {
				setModelAlias("explicit-cache-d5b292b021598170")
				defer registry.GetGlobalRegistry().UnregisterClient(t.Name())
			}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			send := func(parent bool, cache string) error {
				doc := ojson.NewDocString(identityPayload)
				_ = doc.Set("prompt_cache_key", cache)
				_ = doc.Set("client_metadata.session_id", cache)
				if parent {
					_ = doc.Set("previous_response_id", "resp_1")
				}
				req.Payload = doc.Bytes()
				_, err := exec.Execute(t.Context(), a, req, opts)
				return err
			}
			if err := send(false, "explicit-cache"); err != nil {
				t.Fatal(err)
			}
			first := <-wire
			a = a.Clone()
			a.Metadata["access_token"] = "rotated"
			if err := send(true, "client-session"); err != nil {
				t.Fatal(err)
			}
			second := <-wire
			if first.conn != second.conn || second.headers.Get("Session_id") != "explicit-cache-d5b292b021598170" || ojson.GetBytes(second.body, "prompt_cache_key").String() != "client-session-74ed1d76e301f75d" || ojson.GetBytes(second.body, "previous_response_id").String() != "resp_1" || ojson.GetBytes(second.body, "client_metadata.x-codex-installation-id").String() != "pinned" {
				t.Fatal("new frame should retain the same handshake and parent")
			}
			a = a.Clone()
			nextCache := "explicit-cache"
			switch change {
			case "account":
				a.Metadata["account_id"] = "account-B"
			case "member":
				a.Metadata["chatgpt_user_id"] = "user-B"
			case "credential":
				a.ID = "other"
			case "off":
				a.Metadata["codex_convergence_mode"] = "off"
			case "caller":
				opts.Metadata[coreexecutor.CallerScopeMetadataKey] = "other"
			case "request-caller":
				req.Metadata[coreexecutor.CallerScopeMetadataKey] = "other"
			case "session":
				opts.Headers.Set("Session-Id", "other")
			case "headers":
				a.Attributes["header:Thread-Id"] = "other"
			case "account-header":
				a.Attributes["header:ChatGPT-Account-ID"] = "operator"
			case "cache-alias":
				a.Attributes["header:Session_id"] = "other"
			case "cache-match":
				nextCache = "client-session"
				a.Attributes["header:Session_id"] = "client-session-74ed1d76e301f75d"
			case "dynamic-alias":
				nextCache = "client-session"
				opts.Headers.Set("X-Session-Alias", "client-session-74ed1d76e301f75d")
			case "model-alias":
				nextCache = "client-session"
				setModelAlias("client-session-74ed1d76e301f75d")
			case "siwc":
				a.Metadata["use_siwc"] = true
				a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
			case "loss":
				sess := exec.getOrCreateSession(t.Name())
				sess.connMu.Lock()
				conn := sess.conn
				sess.connMu.Unlock()
				exec.invalidateUpstreamConnWithoutDisconnectNotify(sess, conn, "test", nil)
			}
			if err := send(true, nextCache); !coreexecutor.IsUpstreamWebsocketTurnError(err) || len(wire) != 0 {
				t.Fatalf("unsafe continuation: %v", err)
			}
			if err := send(false, nextCache); err != nil {
				t.Fatal(err)
			}
			third := <-wire
			if change == "account-header" && !reflect.DeepEqual(third.headers.Values("ChatGPT-Account-ID"), []string{"operator"}) {
				t.Error("account header override must replace the original spelling")
			}
			if (change == "dynamic-alias" || change == "model-alias") && !reflect.DeepEqual(third.headers.Values("Conversation_id"), []string{"client-session-74ed1d76e301f75d"}) {
				t.Error("resolved conversation alias must win on redial")
			}
			if third.conn == first.conn || ojson.GetBytes(third.body, "previous_response_id").Exists() {
				t.Fatal("stale socket reused")
			}
			if change == "account" || change == "member" {
				if third.headers.Get("X-Codex-Installation-Id") != "pinned" || third.headers.Get("Session_id") == first.headers.Get("Session_id") {
					t.Fatal("installation pin merged accounts")
				}
			}
		})
	}
}

func TestCodexIdentityWSRedialUsesCurrentCache(t *testing.T) {
	url, wire := codexIdentityServer(t)
	a, req, opts := codexIdentityFixture(url)
	opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
	opts.Headers = make(http.Header)
	exec := NewCodexWebsocketsExecutor(identityConfig())
	exec.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
	defer exec.CloseExecutionSession(t.Name())
	if _, err := exec.Execute(t.Context(), a, req, opts); err != nil {
		t.Fatal(err)
	}
	first := <-wire
	a = a.Clone()
	a.Attributes["header:Thread-Id"] = "operator"
	doc := ojson.NewDocString(identityPayload)
	_ = doc.Set("prompt_cache_key", "client-session")
	req.Payload = doc.Bytes()
	if _, err := exec.Execute(t.Context(), a, req, opts); err != nil {
		t.Fatal(err)
	}
	next := <-wire
	const want = "client-session-74ed1d76e301f75d"
	if next.conn == first.conn || next.headers.Get("Thread-Id") != "operator" ||
		next.headers.Get("Session_id") != want || next.headers.Get("Conversation_id") != want ||
		ojson.GetBytes(next.body, "prompt_cache_key").String() != want {
		t.Fatal("redial reused cache aliases from the old handshake")
	}
}

func TestCodexIdentityWSOwnerChangeHistory(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, kind := range []string{"parent", "encrypted", "append", "off-parent", "off-encrypted", "off-escaped", "siwc-parent"} {
			t.Run(fmt.Sprintf("stream_%t/%s", stream, kind), func(t *testing.T) {
				url, wire := codexIdentityServer(t)
				a, req, opts := codexIdentityFixture(url)
				opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
				exec := NewCodexWebsocketsExecutor(identityConfig())
				exec.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
				defer exec.CloseExecutionSession(t.Name())
				send := func(payload []byte) error {
					req.Payload = payload
					if !stream {
						_, err := exec.Execute(t.Context(), a, req, opts)
						return err
					}
					result, err := exec.ExecuteStream(t.Context(), a, req, opts)
					if err != nil {
						return err
					}
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							return chunk.Err
						}
					}
					return nil
				}
				if err := send([]byte(identityPayload)); err != nil {
					t.Fatal(err)
				}
				first := <-wire
				a = a.Clone()
				a.Metadata["account_id"] = "account-B"
				if strings.HasPrefix(kind, "off-") {
					a.Metadata["codex_convergence_mode"] = "off"
				}
				if kind == "siwc-parent" {
					a.Metadata["use_siwc"] = true
					a.Metadata["siwc"] = map[string]any{"access_token": "nested"}
				}
				doc := ojson.NewDocString(identityPayload)
				switch kind {
				case "parent", "off-parent", "siwc-parent":
					_ = doc.Set("PREVIOUS_RESPONSE_ID", "resp_1")
				case "off-escaped":
					doc = ojson.NewDocString(`{"model":"gpt-5.5","input":[],"previous_response_id":"","previous_\u0052esponse_id":"resp_1"}`)
				case "encrypted", "off-encrypted":
					_ = doc.SetRaw("input", `[{"type":"reasoning","summary":[]}]`)
					_ = doc.Set("input.0.encrypted_content", validCodexReasoningEncryptedContentForTestSeed(69))
				case "append":
					_ = doc.Set("type", "response.append")
				}
				if err := send(doc.Bytes()); !coreexecutor.IsUpstreamWebsocketTurnError(err) || len(wire) != 0 {
					t.Fatalf("old history reached another owner: %v", err)
				}
				if err := send([]byte(identityPayload)); err != nil {
					t.Fatal(err)
				}
				if next := <-wire; next.conn == first.conn || kind != "siwc-parent" && next.headers.Get("Chatgpt-Account-Id") != "account-B" {
					t.Fatal("new owner failed to bind a fresh socket")
				}
			})
		}
	}
}

func TestCodexIdentityDuplexLive(t *testing.T) {
	for _, change := range []string{"account", "off", "removed", "disabled", "reload", "siwc", "header", "reselected"} {
		t.Run(change, func(t *testing.T) {
			wire := make(chan []byte, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() {
					if errClose := c.Close(); errClose != nil {
						t.Log(errClose)
					}
				}()
				for i := 1; ; i++ {
					_, body, errRead := c.ReadMessage()
					if errRead != nil {
						return
					}
					wire <- body
					if ojson.GetBytes(body, "type").String() == "response.steer" {
						if errAck := c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.accepted","steer":{"id":"steer-1","previous_response_id":"r2"}}`)); errAck != nil {
							return
						}
					}
					for _, event := range []string{"response.created", "response.completed"} {
						frame := fmt.Sprintf(`{"type":%q,"response":{"id":"r%d","status":"completed","output":[]}}`, event, i)
						if errWrite := c.WriteMessage(websocket.TextMessage, []byte(frame)); errWrite != nil {
							return
						}
					}
				}
			}))
			defer server.Close()
			cfg := identityConfig()
			cfg.Codex.ResponseSteering = true
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
			defer exec.CloseExecutionSession(t.Name())
			a, req, opts := codexIdentityFixture(server.URL)
			opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
			if change == "reselected" {
				opts.Metadata[coreexecutor.CrossAccountFailoverMetadataKey] = true
				req.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true, coreexecutor.CallerScopeMetadataKey: "caller"}
			}
			var live atomic.Pointer[coreauth.Auth]
			live.Store(a.Clone())
			manager := coreauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = manager.WithCodexWebsocketLookup(ctx, func(id string) (*coreauth.Auth, bool) {
				current := live.Load()
				return current, current != nil && current.ID == id
			})
			input := make(chan coreexecutor.WebsocketInput, 1)
			ctx = coreexecutor.WithWebsocketInput(coreexecutor.WithDownstreamWebsocket(ctx), input)
			before := helps.PayloadConfigEvaluationCount()
			result, err := exec.ExecuteStream(ctx, a, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			read := func(event string) {
				t.Helper()
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if event != "error" && ojson.GetBytes(chunk.Payload, "type").String() == "error" {
						t.Fatalf("unexpected error waiting for %s", event)
					}
					if bytes.Contains(chunk.Payload, []byte(`"type":"`+event+`"`)) {
						return
					}
				}
				t.Fatalf("missing %s", event)
			}
			read("response.completed")
			<-wire
			input <- coreexecutor.WebsocketInput{Payload: []byte(`{"type":"response.create","input":[],"in\u0070ut":[]}`)}
			read("error")
			rotated := a.Clone()
			rotated.Metadata["access_token"] = "rotated"
			live.Store(rotated)
			next := ojson.NewDocString(identityPayload)
			_ = next.Set("type", "response.create")
			_ = next.Set("previous_response_id", "r1")
			_ = next.Set("prompt_cache_key", "client-session")
			input <- coreexecutor.WebsocketInput{Payload: next.Bytes()}
			read("response.completed")
			second := ojson.ParseBytes(<-wire)
			if second.Get("audit").Raw != `["once"]` || second.Get("prompt_cache_key").String() != "client-session-74ed1d76e301f75d" || second.Get("previous_response_id").String() != "r1" {
				t.Fatal("follow-up create changed")
			}
			input <- coreexecutor.WebsocketInput{Payload: []byte(`{"type":"response.steer","previous_response_id":"r2","input":"continue","client_metadata":{"session_id":"frame-session"}}`)}
			read("response.completed")
			steer := ojson.ParseBytes(<-wire)
			if steer.Get("type").String() != "response.steer" || steer.Get("previous_response_id").String() != "r2" || steer.Get("client_metadata.session_id").String() != "frame-session-7761945389786ab8" || steer.Get("model").Exists() || steer.Get("prompt_cache_key").Exists() || steer.Get("tools").Exists() || steer.Get("audit").Raw != `["once"]` {
				t.Fatal("steer did not preserve control semantics")
			}
			changed := rotated.Clone()
			switch change {
			case "account", "reselected":
				changed.Metadata["account_id"] = "account-B"
			case "off":
				changed.Metadata["codex_convergence_mode"] = "off"
			case "removed":
				changed = nil
			case "disabled":
				changed.Disabled = true
			case "reload":
				manager.SetConfig(&config.Config{})
			case "header":
				changed.Attributes["header:Thread-Id"] = "new-thread"
			case "siwc":
				changed.Metadata["use_siwc"] = true
			}
			live.Store(changed)
			_ = next.Set("previous_response_id", "r3")
			input <- coreexecutor.WebsocketInput{Payload: next.Bytes()}
			var terminal error
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					terminal = chunk.Err
				}
				if len(wire) != 0 {
					t.Fatal("stale identity still forwarded a frame")
				}
			}
			if change == "removed" || change == "disabled" {
				if terminal == nil || terminal.Error() != "websocket credential is no longer enabled" {
					t.Fatalf("expected credential revocation: %v", terminal)
				}
			} else {
				requireCodexContextReset(t, terminal)
			}
			if len(wire) != 0 || helps.PayloadConfigEvaluationCount()-before != 3 {
				t.Fatal("unsafe live turn or repeated payload rules")
			}
		})
	}
}

func TestCodexIdentityReselection(t *testing.T) {
	for _, invalid := range []bool{true, false} {
		t.Run(fmt.Sprint(invalid), func(t *testing.T) {
			wire := make(chan codexIdentityWire, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				wire <- codexIdentityWire{headers: r.Header.Clone(), body: body}
				if r.Header.Get("Chatgpt-Account-Id") == "account-A" {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+identityDone+"\n\n")
			}))
			defer server.Close()
			cfg := identityConfig()
			manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
			manager.SetConfig(cfg)
			manager.RegisterExecutor(NewCodexExecutor(cfg))
			_, req, opts := codexIdentityFixture(server.URL)
			var ids []string
			for i, account := range []string{"account-A", "account-B"} {
				a, _, _ := codexIdentityFixture(server.URL)
				a.ID = fmt.Sprintf("%s-%d", t.Name(), i)
				a.Status = coreauth.StatusActive
				a.Attributes["priority"] = fmt.Sprint(4 - i)
				a.Metadata["account_id"] = account
				if invalid && i == 1 {
					a.Metadata["codex_convergence_mode"] = "off"
				}
				ids = append(ids, a.ID)
				registry.GetGlobalRegistry().RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: req.Model}})
				t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(a.ID) })
				if _, err := manager.Register(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			}
			if invalid {
				req.Payload = []byte(`{"input":[],"prompt_cache_key":"a","prompt_cache_\u006bey":"b"}`)
			}
			_, err := manager.Execute(t.Context(), []string{"codex"}, req, opts)
			if invalid {
				if err == nil || !strings.Contains(err.Error(), "duplicate JSON key") || len(wire) != 0 {
					t.Fatalf("invalid input was retried: %v", err)
				}
				for _, id := range ids {
					a, ok := manager.GetByID(id)
					if !ok || a.Unavailable || a.Disabled || a.Status != coreauth.StatusActive || a.LastError != nil || !a.NextRetryAfter.IsZero() {
						t.Error("validation changed credential state")
					}
				}
				return
			}
			if err != nil || len(wire) != 2 {
				t.Fatalf("credential retry sent %d requests: %v", len(wire), err)
			}
			first, second := <-wire, <-wire
			if first.headers.Get("Session-Id") != "client-session-74ed1d76e301f75d" || second.headers.Get("Chatgpt-Account-Id") != "account-B" || second.headers.Get("Session-Id") == first.headers.Get("Session-Id") || strings.Count(second.headers.Get("Session-Id"), "-") != 2 || ojson.GetBytes(second.body, "client_metadata.session_id").String() != second.headers.Get("Session-Id") || ojson.GetBytes(first.body, "prompt_cache_key").String() == ojson.GetBytes(second.body, "prompt_cache_key").String() || string(req.Payload) != identityPayload {
				t.Fatal("retry reused the first attempt's wire identity")
			}
		})
	}
}

type codexIdentityRefreshExecutor struct {
	coreauth.ProviderExecutor
	changeOwner bool
	bootstrap   bool
	retryCtx    context.Context
}

func (e *codexIdentityRefreshExecutor) Refresh(_ context.Context, a *coreauth.Auth) (*coreauth.Auth, error) {
	updated := a.Clone()
	updated.RejectedAccessToken = ""
	updated.Metadata["access_token"] = "rotated"
	if e.changeOwner {
		updated.Metadata["account_id"] = "account-B"
	}
	return updated, nil
}

func (e *codexIdentityRefreshExecutor) Execute(ctx context.Context, a *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) (coreexecutor.Response, error) {
	if coreauth.CodexRefreshSource(ctx) != nil {
		e.retryCtx = ctx
	}
	return e.ProviderExecutor.Execute(ctx, a, req, opts)
}

func (e *codexIdentityRefreshExecutor) ExecuteStream(ctx context.Context, a *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	if coreauth.CodexRefreshSource(ctx) != nil {
		e.retryCtx = ctx
	}
	if e.bootstrap && a.Metadata["access_token"] != "rotated" {
		ch := make(chan coreexecutor.StreamChunk, 1)
		ch <- coreexecutor.StreamChunk{Err: statusErr{code: http.StatusUnauthorized, msg: `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"invalid or expired token"}}`}}
		close(ch)
		return &coreexecutor.StreamResult{Chunks: ch}, nil
	}
	return e.ProviderExecutor.ExecuteStream(ctx, a, req, opts)
}

func TestCodexIdentityRefreshBoundary(t *testing.T) {
	testCodexIdentityRefresh(t, config.CodexConvergenceDevice)
}

func TestCodexOAuthOffRefreshBoundary(t *testing.T) {
	testCodexIdentityRefresh(t, config.CodexConvergenceOff)
}

func testCodexIdentityRefresh(t *testing.T, mode config.CodexConvergenceMode) {
	for _, path := range []string{"http", "sse", "compact", "ws", "ws-stream", "bootstrap"} {
		for _, change := range []string{"token", "account", "empty", "independent"} {
			t.Run(path+"/"+change, func(t *testing.T) {
				upstream, wire := codexIdentityServerWithRetry(t, path != "bootstrap")
				cfg := identityConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				a, req, opts := codexIdentityFixture(upstream)
				a.ID, a.Status = t.Name(), coreauth.StatusActive
				a.Metadata["refresh_token"] = "fixture"
				if change == "empty" {
					req.Payload = []byte(`{"model":"gpt-5.5","input":[]}`)
				} else if change != "independent" {
					doc := ojson.NewDoc(req.Payload)
					_ = doc.Set("previous_response_id", "original-parent")
					req.Payload = doc.Bytes()
				}
				var exec coreauth.ProviderExecutor = NewCodexExecutor(cfg)
				if strings.HasPrefix(path, "ws") {
					exec = NewCodexWebsocketsExecutor(cfg)
				}
				m := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
				m.SetConfig(cfg)
				m.SetRetryConfig(0, 0, 1)
				probe := &codexIdentityRefreshExecutor{ProviderExecutor: exec, changeOwner: change != "token", bootstrap: path == "bootstrap"}
				m.RegisterExecutor(probe)
				registry.GetGlobalRegistry().RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: req.Model}})
				defer registry.GetGlobalRegistry().UnregisterClient(a.ID)
				if _, err := m.Register(coreauth.WithSkipPersist(t.Context()), a); err != nil {
					t.Fatal(err)
				}
				var err error
				if path == "sse" || path == "ws-stream" || path == "bootstrap" {
					opts.Stream = true
					var res *coreexecutor.StreamResult
					res, err = m.ExecuteStream(t.Context(), []string{"codex"}, req, opts)
					if res != nil {
						for chunk := range res.Chunks {
							if chunk.Err != nil {
								err = chunk.Err
							}
						}
					}
				} else {
					if path == "compact" {
						opts.Alt = "responses/compact"
					}
					_, err = m.Execute(t.Context(), []string{"codex"}, req, opts)
				}
				if probe.retryCtx == nil || coreauth.CodexRefreshSource(probe.retryCtx) != nil {
					t.Fatal("refresh source must only be available during the retry")
				}
				if change == "account" || change == "empty" {
					requireCodexContextReset(t, err)
					if len(wire) != 0 {
						t.Fatalf("foreign parent reached refreshed attempt: %v", err)
					}
					return
				}
				if err != nil || len(wire) != 1 {
					t.Fatalf("legitimate retry failed: %v", err)
				}
				got := <-wire
				want := "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"
				if change == "independent" {
					want = "57348c0e-1b2e-4a63-9b0a-c8d7367fe80e"
				}
				if mode == config.CodexConvergenceOff {
					want = ""
				}
				if got.headers.Get("Authorization") != "Bearer rotated" || got.headers.Get("X-Codex-Installation-Id") != want {
					t.Error("retry did not use refreshed identity")
				}
			})
		}
	}
}

func TestCodexIdentityRejectsAmbiguousFinalValues(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, ws := range []bool{true, false} {
		for _, source := range []string{"raw", "final", "header", "failover", "encrypted", "parent_case", "input_case", "final_parent"} {
			t.Run(fmt.Sprintf("%t/%s", ws, source), func(t *testing.T) {
				a, req, opts := codexIdentityFixture(url)
				cfg := identityConfig()
				switch source {
				case "raw":
					opts.OriginalRequest = []byte(`{"input":[],"in\u0070ut":[]}`)
				case "final":
					cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata": `{"thread_id":1,"thread_\u0069d":2}`}}}
				case "header":
					a.Attributes["header:X-Codex-Turn-Metadata"] = `{"turn_id":1,"turn_id":2}`
				case "failover":
					opts.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
					req.Payload = []byte(`{"input":[],"previous_response_id":"other"}`)
				case "encrypted":
					req.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
					req.Payload = []byte(`{"input":[{"type":"reasoning","encrypted_content":"old"}]}`)
				case "parent_case":
					opts.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
					req.Payload = []byte(`{"PREVIOUS_RESPONSE_ID":"other"}`)
				case "input_case":
					opts.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
					opts.OriginalRequest = []byte(`{"INP\u0055T":[{"type":"reasoning","encrypted_content":"old"}]}`)
				case "final_parent":
					opts.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"previous_response_id": "old"}}}
				}
				execute := NewCodexExecutor(cfg).Execute
				if ws {
					execute = NewCodexWebsocketsExecutor(cfg).Execute
				}
				_, err := execute(t.Context(), a, req, opts)
				if !helps.IsCodexIdentityError(err) || len(wire) != 0 {
					t.Fatalf("expected local rejection: %v", err)
				}
			})
		}
	}
}

func TestCodexOAuthFinalRebuildContext(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, path := range []string{"http", "sse", "compact", "ws", "ws-stream"} {
			for _, rule := range []string{"filter", "override"} {
				t.Run(string(mode)+"/"+path+"/"+rule, func(t *testing.T) {
					cfg := identityConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					models := []config.PayloadModelRule{{Name: "*"}}
					if rule == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"input"}}}
					} else {
						cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"previous_response_id": "resp_old"}}}
					}
					a, req, opts := codexIdentityFixture(url)
					opts.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
					if path == "compact" {
						opts.Alt = "responses/compact"
					}
					before := helps.PayloadConfigEvaluationCount()
					var err error
					switch path {
					case "ws":
						_, err = NewCodexWebsocketsExecutor(cfg).Execute(t.Context(), a, req, opts)
					case "ws-stream":
						_, err = NewCodexWebsocketsExecutor(cfg).ExecuteStream(t.Context(), a, req, opts)
					case "sse":
						_, err = NewCodexExecutor(cfg).ExecuteStream(t.Context(), a, req, opts)
					default:
						_, err = NewCodexExecutor(cfg).Execute(t.Context(), a, req, opts)
					}
					requireCodexContextReset(t, err)
					if len(wire) > 0 || helps.PayloadConfigEvaluationCount() != before+1 {
						t.Fatal("sent an incomplete rebuild or repeated payload rules")
					}
				})
			}
		}
	}
}

func TestCodexIdentityHeaderPrecedence(t *testing.T) {
	const model = "codex-identity-header-fixture"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"session_id": "model", "X-Codex-Installation-Id": "model-device"}}}})
	defer reg.UnregisterClient(t.Name())
	url, wire := codexIdentityServer(t)
	for _, path := range []string{"http", "compact", "ws", "ws-stream"} {
		a, req, opts := codexIdentityFixture(url)
		req.Model = model
		opts.Headers = http.Header{"X-Codex-Installation-Id": {"original"}}
		a.Attributes["header:session_id"] = "credential"
		a.Attributes["header:X-Codex-Installation-Id"] = "credential-device"
		sendIdentityRequest(t, path, identityConfig(), a, req, opts)
		got := <-wire
		if !reflect.DeepEqual(got.headers.Values("session_id"), []string{"model"}) || !reflect.DeepEqual(got.headers.Values("X-Codex-Installation-Id"), []string{"model-device"}) {
			t.Errorf("%s: header duplicated or model override lost", path)
		}
	}
}

func TestCodexIdentityReasoningHistory(t *testing.T) {
	internalcache.ClearCodexReasoningReplayCache()
	t.Cleanup(internalcache.ClearCodexReasoningReplayCache)
	markers := []string{"", validCodexReasoningEncryptedContentForTestSeed(37), validCodexReasoningEncryptedContentForTestSeed(53)}
	next := make(chan string, 1)
	wire := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		wire <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n",
			`{"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"`+(<-next)+`"},"output_index":0}`,
			`{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.5","output":[]}}`)
	}))
	defer server.Close()
	cfg := identityConfig()
	cfg.Codex.IdentityConvergence.InstallationID = "pinned"
	a, req, opts := codexIdentityFixture(server.URL)
	opts.SourceFormat = translator.FormatClaude
	req.Payload = []byte(`{"model":"gpt-5.5","metadata":{"user_id":"{\"session_id\":\"shared\"}"},"messages":[{"role":"user","content":"hello"}]}`)
	for i, tc := range []struct {
		caller, credential, account, execution string
		write, want                            int
	}{
		{"caller", "one", "account-A", "", 1, 0},
		{"caller", "one", "account-B", "", 2, 0},
		{"caller", "one", "account-A", "", 1, 1},
		{"other", "one", "account-A", "", 2, 0},
		{"", "one", "account-A", "", 1, 0},
		{"", "one", "account-A", "", 1, 0},
		{"caller", "two", "account-A", "", 2, 0},
		{"caller", "one", "account-A", "", 1, 1},
		{"other", "one", "account-A", "", 2, 2},
		{"caller", "one", "account-B", "", 2, 2},
		{"", "one", "account-A", "private-A", 1, 0},
		{"", "one", "account-A", "private-B", 2, 0},
		{"", "one", "account-A", "private-A", 1, 1},
	} {
		a = a.Clone()
		a.ID = tc.credential
		a.Metadata["account_id"] = tc.account
		req.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: tc.caller}
		opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: tc.execution}
		if i == 2 {
			a.Metadata["access_token"] = "refreshed"
			cfg.Codex.IdentityConvergence.InstallationID = "other-pin"
		}
		next <- markers[tc.write]
		sendIdentityRequest(t, "http", cfg, a, req, opts)
		if got := ojson.GetBytes(<-wire, "input.0.encrypted_content").String(); got != markers[tc.want] {
			t.Errorf("turn %d: unexpected reasoning ownership", i)
		}
	}
}

func codexThreadFixture(t *testing.T, session, thread, parent, fork string) []byte {
	t.Helper()
	doc := ojson.NewDocString(identityPayload)
	turn := ojson.NewDocString(`{"turn_id":"keep","turn_started_at_unix_ms":9007199254740993,"ext":1,"ext":2,"agent_name":"review","forked_from_id":"thread-A"}`)
	for key, value := range map[string]string{"session_id": session, "thread_id": thread, "parent_thread_id": parent, "forked_from_thread_id": fork} {
		if value != "" {
			if err := turn.Set(key, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	for key, value := range map[string]string{"session_id": session, "thread_id": thread, "x-codex-turn-metadata": turn.String()} {
		if err := doc.Set("client_metadata."+key, value); err != nil {
			t.Fatal(err)
		}
	}
	return doc.Bytes()
}

func TestCodexIdentityThreadRelations(t *testing.T) {
	const root = "thread-A-074f998d7cb10365"
	const child = "thread-child-f1a2159f781a6bbd"
	for _, path := range identityPaths {
		t.Run(path, func(t *testing.T) {
			url, wire := codexIdentityServer(t)
			cfg := identityConfig()
			cfg.Codex.IdentityConvergence.InstallationID = "same"
			a, req, opts := codexIdentityFixture(url)
			session := uuid.NewString()
			opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}
			ws := strings.HasPrefix(path, "ws")
			if ws {
				opts.Metadata[coreexecutor.ExecutionSessionMetadataKey] = session
				defer NewCodexWebsocketsExecutor(cfg).CloseExecutionSession(session)
			}
			send := func(header, thread, parent, fork string) codexIdentityWire {
				t.Helper()
				opts.Headers = make(http.Header)
				if header != "" {
					opts.Headers.Set("Session-Id", session)
					opts.Headers.Set("Thread-Id", header)
				}
				req.Payload = codexThreadFixture(t, session, thread, parent, fork)
				original := bytes.Clone(req.Payload)
				sendIdentityRequest(t, path, cfg, a, req, opts)
				if !bytes.Equal(original, req.Payload) || opts.Headers.Get("Thread-Id") != header {
					t.Fatal("modified caller inputs")
				}
				return <-wire
			}
			check := func(got codexIdentityWire, want, parent string) {
				t.Helper()
				meta := ojson.GetBytes(got.body, "client_metadata")
				raw := meta.Get("x-codex-turn-metadata").String()
				turn := ojson.Parse(raw)
				if meta.Get("thread_id").String() != want || turn.Get("thread_id").String() != want {
					t.Error("wrong outer or embedded thread")
				}
				if turn.Get("parent_thread_id").String() != parent {
					t.Error("wrong parent reference")
				}
				if turn.Get("forked_from_id").String() != "thread-A" || turn.Get("turn_id").String() != "keep" || turn.Get("turn_started_at_unix_ms").Raw != "9007199254740993" || !strings.Contains(raw, `"ext":1,"ext":2`) {
					t.Error("changed unrelated turn fields")
				}
			}
			ordinary := root
			if ws {
				ordinary = child
			}
			check(send("thread-A", "thread-child", "thread-A", "thread-A"), ordinary, "thread-A")
			base := send("thread-A", "thread-A", "", "")
			check(base, root, "")
			sub := send("thread-A", "thread-child", "thread-A", "thread-A")
			check(sub, child, root)
			if sub.headers.Get("Thread-Id") != root || ws && sub.conn != base.conn || ojson.Get(ojson.GetBytes(sub.body, "client_metadata.x-codex-turn-metadata").String(), "forked_from_thread_id").String() != root {
				t.Error("parent handshake or fork reference was lost")
			}
			sibling := send("thread-A", "thread-sibling", "thread-A", "")
			if id := ojson.GetBytes(sibling.body, "client_metadata.thread_id").String(); id == child || id == root || !strings.HasPrefix(id, "thread-sibling-") {
				t.Error("sibling collapsed")
			} else {
				check(sibling, id, root)
			}
			check(send("thread-A", "thread-child", "", ""), ordinary, "")
			check(send("thread-A", "thread-child", "other", "other"), ordinary, "other")
			check(send("thread-A", "thread-child", "thread-A", "other"), ordinary, "thread-A")
			if !ws {
				check(send("thread-child", "thread-child", "thread-A", "thread-A"), child, root)
				check(send("", "thread-child", "thread-A", "thread-A"), child, root)
				opts.Metadata[coreexecutor.CallerScopeMetadataKey] = "other"
				check(send("thread-A", "thread-child", "thread-A", "thread-A"), root, "thread-A")
			}
		})
	}
}

func TestCodexIdentityThreadBoundaries(t *testing.T) {
	for _, kind := range []string{
		"account", "member", "credential", "session", "anonymous", "execution", "conflict", "multivalue",
		"empty", "suffix", "mismatch", "filtered", "session-override", "thread-override", "turn-override",
		"rejected", "off", "refresh", "forked_from_thread_id", "metadata.parent_thread_id", "extra_body.forked_from_thread_id",
	} {
		t.Run(kind, func(t *testing.T) {
			url, wire := codexIdentityServerWithRetry(t, kind == "rejected")
			a, req, opts := codexIdentityFixture(url)
			cfg := identityConfig()
			cfg.Codex.IdentityConvergence.InstallationID = "fixed"
			session := uuid.NewString()
			opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}
			opts.Headers = http.Header{"Session-Id": {session}, "Thread-Id": {"thread-A"}}
			req.Payload = codexThreadFixture(t, session, "thread-A", "", "")
			switch kind {
			case "anonymous":
				opts.Metadata = nil
			case "filtered":
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata.thread_id"}}}
			case "thread-override":
				a.Attributes["header:Thread-Id"] = "custom"
			case "session-override":
				a.Attributes["header:Session-Id"] = "custom"
			case "turn-override":
				a.Attributes["header:X-Codex-Turn-Metadata"] = `{"thread_id":"custom"}`
			case "off":
				a.Metadata["codex_convergence_mode"] = "off"
			}
			_, err := NewCodexExecutor(cfg).Execute(t.Context(), a, req, opts)
			if (err != nil) != (kind == "rejected") {
				t.Fatalf("root: %v", err)
			}
			if kind != "rejected" {
				<-wire
			}
			fresh, _, _ := codexIdentityFixture(url)
			parent := "thread-A"
			switch kind {
			case "account":
				fresh.Metadata["account_id"] = "account-B"
			case "member":
				fresh.Metadata["chatgpt_user_id"] = "user-B"
			case "credential":
				fresh.ID = "another"
			case "session":
				session = uuid.NewString()
				opts.Headers.Set("Session-Id", session)
			case "execution":
				opts.Metadata[coreexecutor.ExecutionSessionMetadataKey] = "another"
			case "conflict":
				opts.Headers.Set("X-Codex-Turn-Metadata", fmt.Sprintf(`{"session_id":%q,"thread_id":"thread-child","parent_thread_id":"thread-A"}`, session))
			case "multivalue":
				opts.Headers.Add("Thread-Id", "thread-child")
			case "suffix":
				parent += ":02"
			case "refresh":
				fresh.Metadata["access_token"] = "rotated"
			}
			req.Payload = codexThreadFixture(t, session, "thread-child", parent, "")
			switch kind {
			case "forked_from_thread_id", "metadata.parent_thread_id", "extra_body.forked_from_thread_id":
				doc := ojson.NewDoc(req.Payload)
				if errSet := doc.Set(kind, "unrelated"); errSet != nil {
					t.Fatal(errSet)
				}
				req.Payload = doc.Bytes()
			case "empty", "mismatch":
				doc := ojson.NewDoc(req.Payload)
				turn := ojson.NewDocString(doc.Get("client_metadata.x-codex-turn-metadata").String())
				if kind == "empty" {
					_ = turn.Set("forked_from_thread_id", " ")
				} else {
					_ = turn.Set("thread_id", "other")
				}
				_ = doc.Set("client_metadata.x-codex-turn-metadata", turn.String())
				req.Payload = doc.Bytes()
			}
			sendIdentityRequest(t, "http", identityConfig(), fresh, req, opts)
			r := <-wire
			m := ojson.GetBytes(r.body, "client_metadata")
			p := ojson.Get(m.Get("x-codex-turn-metadata").String(), "parent_thread_id").String()
			if kind == "refresh" {
				if p != "thread-A-074f998d7cb10365" || m.Get("thread_id").String() != "thread-child-f1a2159f781a6bbd" {
					t.Error("token rotation lost the verified relation")
				}
			} else if m.Get("thread_id").String() != r.headers.Get("Thread-Id") || p != parent {
				t.Error("unverified parent changed the legacy projection")
			}
		})
	}
}

func TestCodexIdentityTurnCompatibility(t *testing.T) {
	url, wire := codexIdentityServer(t)
	const field = "client_metadata.x-codex-turn-metadata"
	const object = `{"session_id":"client-session","turn_id":9007199254740993}`
	const repeated = `{"thread_\u0069d":"inner-thread","thread_id":"other","ext":1,"ext":2}`
	for _, path := range identityPaths {
		t.Run(path, func(t *testing.T) {
			a, req, opts := codexIdentityFixture(url)
			opts.Headers = http.Header{"Session-Id": {"first", "second"}}
			opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: t.Name()}
			send := func(raw string) ojson.Result {
				t.Helper()
				doc := ojson.NewDocString(identityPayload)
				if err := doc.SetRaw(field, raw); err != nil {
					t.Fatal(err)
				}
				req.Payload = doc.Bytes()
				sendIdentityRequest(t, path, identityConfig(), a, req, opts)
				got := <-wire
				if !reflect.DeepEqual(got.headers.Values("Session-Id"), []string{"first-0cea8aeb64616025"}) {
					t.Error("session header no longer has a single first value")
				}
				return ojson.GetBytes(got.body, field)
			}
			got := send(object)
			if strings.HasPrefix(path, "ws") {
				if !got.IsObject() || got.Raw != object {
					t.Error("WS changed an object-valued turn")
				}
			} else if got.Type != ojson.String || ojson.Get(got.String(), "session_id").String() != "first-0cea8aeb64616025" || ojson.Get(got.String(), "turn_id").Raw != "9007199254740993" {
				t.Error("HTTP turn conversion or precision changed")
			}
			turn := send(fmt.Sprintf("%q", repeated)).String()
			if strings.Count(turn, `"thread_id"`) != 1 || ojson.Get(turn, "thread_id").String() != "inner-thread-f96e7f86fa9fc600" || !strings.Contains(turn, `"ext":1,"ext":2`) {
				t.Error("semantic duplicates and opaque extensions were conflated")
			}
			if send(`"not-json"`).String() != "not-json" {
				t.Error("malformed turn was coerced")
			}
		})
	}
}

func TestCodexIdentityPayloadProtocol(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, protocol := range []string{"codex", "openai-response", ""} {
		for _, path := range identityPaths {
			t.Run(protocol+"/"+path, func(t *testing.T) {
				cfg := identityConfig()
				models := []config.PayloadModelRule{{Name: "*", Protocol: protocol}}
				cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "client_metadata.session_id": "operator", "prompt_cache_key": "chosen"}}}
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata.thread_id"}}}
				a, req, opts := codexIdentityFixture(url)
				req.Payload = codexThreadFixture(t, "client-session", "client-thread", "", "")
				sendIdentityRequest(t, path, cfg, a, req, opts)
				body := ojson.ParseBytes((<-wire).body)
				match := protocol == "" || (protocol == "openai-response") == (path == "compact")
				if (body.Get("prompt_cache_key").String() == "chosen") != match || (body.Get("client_metadata.session_id").String() == "operator") != match || body.Get("client_metadata.thread_id").Exists() == match {
					t.Error("protocol selection or final rule precedence changed")
				}
				if got := body.Get("audit"); match && got.Raw != `["once"]` || !match && got.Exists() {
					t.Error("unexpected rule execution count")
				}
			})
		}
	}
}

func TestCodexWebsocketPayloadRulesControlFinalEventType(t *testing.T) {
	url, wire := codexIdentityServer(t)
	for _, path := range []string{"ws", "ws-stream"} {
		for _, action := range []string{"add", "override", "delete"} {
			t.Run(path+"/"+action, func(t *testing.T) {
				cfg := identityConfig()
				models := []config.PayloadModelRule{{Name: "*"}}
				wantType := "response.create"
				switch action {
				case "add":
					cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once"}}}
				case "override":
					cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"type": "response.append"}}}
					wantType = "response.append"
				case "delete":
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"type"}}}
					wantType = ""
				}
				a, req, opts := codexIdentityFixture(url)
				before := helps.PayloadConfigEvaluationCount()
				sendIdentityRequest(t, path, cfg, a, req, opts)
				got := <-wire
				if helps.PayloadConfigEvaluationCount()-before != 1 {
					t.Fatal("payload rule did not execute exactly once")
				}
				if eventType := ojson.GetBytes(got.body, "type").String(); eventType != wantType {
					t.Fatalf("upstream event type = %q, want %q", eventType, wantType)
				}
				if action == "add" && ojson.GetBytes(got.body, "audit").Raw != `["once"]` {
					t.Fatal("payload addition did not reach the upstream")
				}
			})
		}
	}
}

func TestCodexIdentityProtocolMatrix(t *testing.T) {
	url, wire := codexIdentityServer(t)
	const messages = `{"model":"gpt-5.5","messages":[{"role":"user","content":"hello"}],"max_tokens":32}`
	const responses = `{"model":"gpt-5.5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`
	for _, tc := range []struct {
		name               string
		format             translator.Format
		body               string
		httpCache, wsCache uuid.Version
	}{
		{"responses", translator.FormatOpenAIResponse, responses, 7, 7},
		{"native", translator.FormatCodex, responses, 0, 0},
		{"chat", translator.FormatOpenAI, messages, 4, 0},
		{"claude", translator.FormatClaude, messages, 0, 0},
		{"claude-user", translator.FormatClaude, `{"model":"gpt-5.5","messages":[{"role":"user","content":"hello"}],"metadata":{"user_id":"fixture"}}`, 4, 4},
		{"gemini", translator.FormatGemini, `{"systemInstruction":{"parts":[{"text":"be brief"}]},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`, 0, 0},
		{"interactions", translator.FormatInteractions, `{"system_instruction":"be brief","input":[{"type":"user_input","content":[{"type":"text","text":"hello"}]}]}`, 0, 0},
	} {
		for _, path := range identityPaths {
			if path == "compact" && tc.format != translator.FormatOpenAIResponse {
				continue
			}
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				a, req, opts := codexIdentityFixture(url)
				opts.SourceFormat = tc.format
				opts.Headers = http.Header{"Session-Id": {"client-session"}}
				req.Payload = []byte(tc.body)
				sendIdentityRequest(t, path, &config.Config{}, a, req, opts)
				original := <-wire
				sendIdentityRequest(t, path, identityConfig(), a, req, opts)
				got := <-wire
				wantVersion := tc.httpCache
				if strings.HasPrefix(path, "ws") {
					wantVersion = tc.wsCache
				}
				before, after := ojson.NewDoc(original.body), ojson.NewDoc(got.body)
				key := after.Get("prompt_cache_key")
				if wantVersion == 0 {
					if key.Exists() {
						t.Error("unexpected cache key")
					}
				} else if id, err := uuid.Parse(key.String()); err != nil || id.Version() != wantVersion {
					t.Errorf("expected UUIDv%d cache key", wantVersion)
				}
				_ = before.Delete("prompt_cache_key")
				_ = after.Delete("prompt_cache_key")
				if original.path != got.path || !bytes.Equal(before.Bytes(), after.Bytes()) {
					t.Error("identity changed translated business fields")
				}
				const session = "client-session-74ed1d76e301f75d"
				if got.headers.Get("Session-Id") != session || got.headers.Get("Session_id") != session ||
					got.headers.Get("X-Codex-Installation-Id") != "" || (got.headers.Get("Conversation_id") != "") != (wantVersion != 0 && tc.format != translator.FormatOpenAI) {
					t.Error("incorrect session aliases or invented installation header")
				}
			})
		}
	}
}

func TestCodexIdentityTranslatedAndImageTools(t *testing.T) {
	url, wire := codexIdentityServer(t)
	a, req, opts := codexIdentityFixture(url)
	doc := ojson.NewDoc(req.Payload)
	_ = doc.SetRaw("tools", `[{"type":"image_generation","size":"1024x1024"}]`)
	req.Payload = doc.Bytes()
	for _, path := range []string{"http", "sse", "ws"} {
		sendIdentityRequest(t, path, &config.Config{}, a, req, opts)
		plain := ojson.ParseBytes((<-wire).body)
		sendIdentityRequest(t, path, identityConfig(), a, req, opts)
		mapped := ojson.ParseBytes((<-wire).body)
		if plain.Get("tools.0.type").String() != "image_generation" || plain.Get("tools").Raw != mapped.Get("tools").Raw || plain.Get("model").Raw != mapped.Get("model").Raw || plain.Get("input").Raw != mapped.Get("input").Raw || plain.Get("instructions").Raw != mapped.Get("instructions").Raw || mapped.Get("client_metadata.x-codex-installation-id").String() != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
			t.Errorf("%s altered image handling", path)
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
	cfg := identityConfig()
	identityRules(cfg)
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	auth, req, opts := codexIdentityFixture(server.URL)
	opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
	ctx := coreexecutor.WithDownstreamWebsocket(t.Context())
	beforeRules := helps.PayloadConfigEvaluationCount()
	result, errStream := exec.ExecuteStream(ctx, auth, req, opts)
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
	if !terminal || !bytes.Equal(control, interrupt) || helps.PayloadConfigEvaluationCount()-beforeRules != 1 || ojson.GetBytes(first, "client_metadata.session_id").String() != "operator" {
		t.Fatal("interrupt did not remain a control frame")
	}
}

func TestCodexIdentityFinalParent(t *testing.T) {
	url, wire := codexIdentityServer(t)
	a, req, opts := codexIdentityFixture(url)
	opts.Metadata = map[string]any{coreexecutor.ExecutionSessionMetadataKey: t.Name()}
	cfg := identityConfig()
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: map[string]*codexWebsocketSession{}}
	defer exec.CloseExecutionSession(t.Name())
	if _, err := exec.Execute(t.Context(), a, req, opts); err != nil {
		t.Fatal(err)
	}
	<-wire
	override := *cfg
	override.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"previous_response_id": "foreign"}}}
	changed := NewCodexWebsocketsExecutor(&override)
	changed.store = exec.store
	if _, err := changed.Execute(t.Context(), a, req, opts); !coreexecutor.IsUpstreamWebsocketTurnError(err) || len(wire) != 0 {
		t.Fatalf("unexpected parent forwarded: %v", err)
	}
}

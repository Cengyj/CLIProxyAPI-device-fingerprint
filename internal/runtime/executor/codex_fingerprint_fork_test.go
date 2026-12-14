package executor

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The test receiver issues a distinct call and response on each live socket.
// The client must consume the actual translated reply to construct its next turn.
func TestCodexFingerprintWebsocketToolOwnership(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			var connections atomic.Int32
			received := make(chan fingerprintWebsocketCapture, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() {
					if errClose := conn.Close(); errClose != nil {
						t.Error(errClose)
					}
				}()
				id := connections.Add(1)
				call := fmt.Sprintf("call_receiver_%d", id)
				first := fmt.Sprintf("resp_receiver_%d", id)
				for turn := 0; turn < 2; turn++ {
					_, frame, errRead := conn.ReadMessage()
					if errRead != nil {
						return
					}
					responseID := first
					doc := ojson.NewDocString(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"lookup","status":"completed","arguments":"{}"}]}}`)
					if turn == 0 {
						if errSet := doc.Set("response.output.0.call_id", call); errSet != nil {
							t.Error(errSet)
							return
						}
					} else {
						responseID += "_final"
						doc = ojson.NewDocString(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text"}]}]}}`)
						input := ojson.ParseBytes(frame)
						if input.Get("previous_response_id").Str != first || input.Get("input.0.type").Str != "function_call_output" || input.Get("input.0.call_id").Str != call {
							t.Errorf("tool arrived on the wrong chain %d: %s", id, frame)
						}
						if errSet := doc.Set("response.output.0.content.0.text", input.Get("input.0.output").Str); errSet != nil {
							t.Error(errSet)
							return
						}
					}
					received <- fingerprintWebsocketCapture{id, r.Header.Clone(), frame, responseID}
					created := ojson.NewDocString(`{"type":"response.created","response":{"status":"in_progress","output":[]}}`)
					for _, event := range []*ojson.Doc{created, doc} {
						if errSet := event.Set("response.id", responseID); errSet != nil {
							t.Error(errSet)
							return
						}
						if errWrite := conn.WriteMessage(websocket.TextMessage, event.Bytes()); errWrite != nil {
							t.Error(errWrite)
							return
						}
					}
				}
			}))
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(mode))
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			type receipt struct {
				wire fingerprintWebsocketCapture
				call string
			}
			request := func(caller string, prev receipt) receipt {
				t.Helper()
				doc := ojson.NewDocString(`{"model":"gpt-6-astra","input":[],"parallel_tool_calls":false,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}],"prompt_cache_key":"parent"}`)
				if prev.call != "" {
					for name, value := range map[string]string{"previous_response_id": prev.wire.responseID, "input.0.type": "function_call_output", "input.0.call_id": prev.call, "input.0.output": "result-" + caller} {
						if err := doc.Set(name, value); err != nil {
							t.Fatal(err)
						}
					}
				}
				owner := "internal-" + caller
				meta := map[string]any{core.ExecutionSessionMetadataKey: owner}
				payload := doc.Bytes()
				ctx := core.WithDownstreamWebsocket(usage.WithAPIKey(t.Context(), caller))
				req := core.Request{Model: "gpt-6-astra", Payload: payload, Metadata: meta}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: isolationPathHeaders(), OriginalRequest: payload, Metadata: meta}
				reply, err := exec.Execute(ctx, isolationAuth(server.URL), req, opts)
				if err != nil {
					t.Fatal(err)
				}
				wire := <-received
				msg := ojson.ParseBytes(reply.Payload)
				t.Logf("caller=%s conn=%d session=%s correlation=%s request=%s translated_reply=%s", caller, wire.connection, wire.headers.Get("Session_id"), wire.headers.Get("Conversation_id"), wire.body, reply.Payload)
				if msg.Get("id").Str != wire.responseID || ojson.GetBytes(wire.body, "parallel_tool_calls").Raw != "false" || ojson.GetBytes(wire.body, "tools.0.name").Str != "lookup" {
					t.Fatalf("tool contract or terminal response lost: %s", reply.Payload)
				}
				if prev.call != "" {
					if wire.connection != prev.wire.connection || msg.Get("output.0.content.0.text").Str != "result-"+caller || ojson.GetBytes(wire.body, "prompt_cache_key").Str != ojson.GetBytes(prev.wire.body, "prompt_cache_key").Str {
						t.Fatal("tool continuation changed connection, cache, or result ownership")
					}
				} else if msg.Get("output.0.type").Str != "function_call" || msg.Get("output.0.call_id").Str == "" {
					t.Fatal("first translated response did not expose a tool call")
				}
				return receipt{wire, msg.Get("output.0.call_id").Str}
			}
			defer exec.CloseExecutionSession("internal-a")
			defer exec.CloseExecutionSession("internal-b")
			a, b := request("a", receipt{}), request("b", receipt{})
			if a.call == b.call || a.wire.connection == b.wire.connection || a.wire.responseID == b.wire.responseID || ojson.GetBytes(a.wire.body, "prompt_cache_key").Str == ojson.GetBytes(b.wire.body, "prompt_cache_key").Str {
				t.Fatal("independent callers merged a call, response, connection or cache")
			}
			request("b", b)
			request("a", a)
			if connections.Load() != 2 {
				t.Fatal("continuation reopened a socket")
			}
		})
	}
}

func TestCodexFingerprintDuplicateRootSession(t *testing.T) {
	for _, payload := range []string{`{"input":[],"session_id":"one","session_id":"two"}`, `{"session-id":"one","session\u002did":"two","input":[]}`} {
		for _, ws := range []bool{false, true} {
			req := core.Request{Model: "gpt-6-astra", Payload: []byte(payload)}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: req.Payload}
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintDevice)
			auth := isolationAuth("http://127.0.0.1:0")
			var err error
			if ws {
				_, err = NewCodexWebsocketsExecutor(cfg).Execute(core.WithDownstreamWebsocket(t.Context()), auth, req, opts)
			} else {
				_, err = NewCodexExecutor(cfg).Execute(t.Context(), auth, req, opts)
			}
			var inputError *helps.CodexFingerprintInputError
			if !errors.As(err, &inputError) || inputError.StatusCode() != http.StatusBadRequest || !inputError.IsRequestScoped() {
				t.Fatalf("ws=%t expected request-scoped duplicate rejection, got %v", ws, err)
			}
		}
	}
}

func TestCodexFingerprintForkProjection(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, thread := range []string{"T", ""} {
			for _, ws := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/thread=%s/ws=%t", mode, thread, ws), func(t *testing.T) {
					httpCaptures := make(chan fingerprintRequestCapture, 1)
					server := fingerprintCaptureServer(t, httpCaptures)
					defer server.Close()
					wsServer, wsCaptures := fingerprintWebsocketServer(t)
					defer wsServer.Close()
					cfg := fingerprintWebsocketConfig(mode)
					httpExec := NewCodexExecutor(cfg)
					wsExec := NewCodexWebsocketsExecutor(cfg)
					wsExec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					address := server.URL
					if ws {
						address = wsServer.URL
					}
					send := func(child, key, caller, account, previous string) fingerprintWebsocketCapture {
						t.Helper()
						headers := http.Header{"Session-Id": {"P"}}
						if thread != "" {
							headers.Set("Thread-Id", thread)
						}
						doc := ojson.NewDocString(`{"input":[],"client_metadata":{}}`)
						for path, value := range map[string]string{"prompt_cache_key": key, "client_metadata.session_id": child, "previous_response_id": previous} {
							if value != "" {
								if err := doc.Set(path, value); err != nil {
									t.Fatal(err)
								}
							}
						}
						body := doc.Bytes()
						ctx := usage.WithAPIKey(t.Context(), caller)
						auth := isolationAuth(address)
						auth.Metadata["account_id"] = account
						auth.ID = account
						owner := account + "/" + caller + "/" + child
						meta := map[string]any{core.ExecutionSessionMetadataKey: owner}
						req := core.Request{Model: "gpt-6-astra", Payload: body, Metadata: meta}
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Headers: headers, Metadata: meta}
						var got fingerprintWebsocketCapture
						if ws {
							t.Cleanup(func() { wsExec.CloseExecutionSession(owner) })
							if _, err := wsExec.Execute(core.WithDownstreamWebsocket(ctx), auth, req, opts); err != nil {
								t.Fatal(err)
							}
							got = <-wsCaptures
						} else {
							isolationPathExecute(t, ctx, httpExec, auth, req, opts, false)
							wire := <-httpCaptures
							got.headers, got.body = wire.headers, wire.body
						}
						t.Logf("child=%s key=%q caller=%s account=%s session_id=%s conversation_id=%s conn=%d response=%s body=%s", child, key, caller, account, got.headers.Get("Session_id"), got.headers.Get("Conversation_id"), got.connection, got.responseID, got.body)
						return got
					}
					const account = "synthetic-account"
					const caller = "caller-a"
					field := func(wire fingerprintWebsocketCapture, path string) string {
						return ojson.GetBytes(wire.body, path).String()
					}
					identity := func(wire fingerprintWebsocketCapture) string {
						if mode == config.CodexFingerprintDevice {
							return field(wire, "client_metadata.session_id")
						}
						return field(wire, "client_metadata.thread_id")
					}
					cache := func(wire fingerprintWebsocketCapture) string { return field(wire, "prompt_cache_key") }
					wires := make(map[string]fingerprintWebsocketCapture)
					ids := make(map[string]bool)
					connections := make(map[int32]bool)
					for _, child := range []string{"P", "C1", "C2"} {
						wire := send(child, "P", caller, account, "")
						wires[child] = wire
						ids[identity(wire)] = true
						connections[wire.connection] = true
						// Fixed expected values are generated by the independent Python LP/HMAC oracle.
						if cache(wire) != "e241bf5c-c2c6-4c32-a0ec-9e0c3f4e8411" || wire.headers.Get("Conversation_id") != "522654cbc8fedcc7" || wire.headers.Get("Session_id") != wires["P"].headers.Get("Session_id") {
							t.Errorf("%s lost the parent's explicit cache or correlation", child)
						}
						if mode == config.CodexFingerprintFull && field(wire, "client_metadata.session_id") != identity(wire) {
							t.Error("full projection split the external thread and session")
						}
					}
					wantCount := 3
					if mode == config.CodexFingerprintFull {
						wantCount = 1
					}
					if len(ids) != wantCount || ids[""] {
						t.Errorf("parent and child identity cardinality differs: %v", ids)
					}
					want := "1f52f332-1710-4c7d-a2e9-9c74b9794ab0"
					switch mode {
					case config.CodexFingerprintSession:
						want = "0dc9eaca-11af-442d-88b3-1e216034127a"
						if thread == "" {
							want = "13afaaa0-af2e-4e07-a8fc-2ed75635497c"
						}
					case config.CodexFingerprintFull:
						want = "b383fc91-7289-4598-adcb-59d7f7554635"
					}
					if got := identity(wires["C1"]); got != want {
						t.Errorf("independent fork vector got %q, want %q", got, want)
					}
					if ws && len(connections) != 3 {
						t.Errorf("independent owners merged on %d connections", len(connections))
					}
					for _, child := range []string{"C2", "P", "C1"} {
						first := wires[child]
						next := send(child, "P", caller, account, first.responseID)
						if identity(next) != identity(first) || cache(next) != cache(first) || next.connection != first.connection || field(next, "previous_response_id") != first.responseID {
							t.Errorf("continuation lost owner %s", child)
						}
						if mode != config.CodexFingerprintDevice && field(next, "client_metadata.turn_id") == field(first, "client_metadata.turn_id") {
							t.Errorf("new operation reused the turn of %s", child)
						}
					}
					custom := send("C1", "K", caller, account, "")
					if identity(custom) != identity(wires["C1"]) || cache(custom) != "74e0200b-893e-4205-a0fa-6f4faf95bad7" || custom.headers.Get("Conversation_id") != "65cc2cfdfde06000" {
						t.Error("changing only the cache must keep the child identity and separate the correlation")
					}
					for _, other := range []fingerprintWebsocketCapture{send("C1", "P", "caller-b", account, ""), send("C1", "P", caller, "other-account", "")} {
						if cache(other) == cache(wires["C1"]) || mode != config.CodexFingerprintFull && identity(other) == identity(wires["C1"]) {
							t.Error("account or caller scopes merged")
						}
					}
				})
			}
		}
	}
}

func TestCodexFingerprintAutomaticCacheCallerScope(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := fingerprintWebsocketConfig(mode)
			captures := make(chan fingerprintRequestCapture, 1)
			server := fingerprintCaptureServer(t, captures)
			defer server.Close()
			wsServer, wsCaptures := fingerprintWebsocketServer(t)
			defer wsServer.Close()
			httpExec := NewCodexExecutor(cfg)
			wsExec := NewCodexWebsocketsExecutor(cfg)
			wsExec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			send := func(caller, logical string) string {
				t.Helper()
				ctx := usage.WithAPIKey(t.Context(), caller)
				meta := map[string]any{core.ExecutionSessionMetadataKey: logical}
				req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[]}`), Metadata: meta}
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: req.Payload, Metadata: meta}
				isolationPathExecute(t, ctx, httpExec, isolationAuth(server.URL), req, opts, false)
				wire := <-captures
				if _, err := wsExec.Execute(core.WithDownstreamWebsocket(ctx), isolationAuth(wsServer.URL), req, opts); err != nil {
					t.Fatal(err)
				}
				frame := <-wsCaptures
				wsExec.CloseExecutionSession(logical)
				id := ojson.GetBytes(wire.body, "prompt_cache_key").Str
				t.Logf("caller=%s logical=%s http=%s ws=%s", caller, logical, wire.body, frame.body)
				if id == "" || id == ojson.GetBytes(wire.body, "client_metadata.session_id").Str || id != ojson.GetBytes(frame.body, "prompt_cache_key").Str {
					t.Error("automatic cache lost its independent scope or changed across transports")
				}
				return id
			}
			a := send("caller-a", "logical-a")
			if b, other, again := send("caller-b", "logical-a"), send("caller-a", "logical-b"), send("caller-a", "logical-a"); a != again || a == b || a == other {
				t.Error("automatic cache did not preserve caller and logical-session boundaries")
			}
		})
	}
}

func TestCodexFingerprintIdentityCarriers(t *testing.T) {
	const embedded = `{"session_id":"P","thread_id":"T","window_id":"T:0","client_request_id":"R","custom":"keep"}`
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, path := range []string{"http", "websocket", "siwc"} {
			t.Run(string(mode)+"/"+path, func(t *testing.T) {
				cfg := fingerprintWebsocketConfig(mode)
				captures := make(chan fingerprintRequestCapture, 1)
				server := fingerprintCaptureServer(t, captures)
				defer server.Close()
				wsServer, wsCaptures := fingerprintWebsocketServer(t)
				defer wsServer.Close()
				exec := NewCodexExecutor(cfg)
				wsExec := NewCodexWebsocketsExecutor(cfg)
				for _, source := range []string{"session_id", "session-id", "header", "embedded-header", "embedded-body", "aliases", "conflict"} {
					t.Run(source, func(t *testing.T) {
						headers := make(http.Header)
						doc := ojson.NewDocString(`{"input":[],"business":{"session_id":"keep","session-id":"other"},"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{"session_id":{"type":"string","default":"keep"}}}}]}`)
						set := func(name, value string) {
							t.Helper()
							if err := doc.Set(name, value); err != nil {
								t.Fatal(err)
							}
						}
						switch source {
						case "session_id", "session-id":
							set(source, "P")
						case "header":
							headers.Set("Session-Id", "P")
							headers.Set("Thread-Id", "T")
							headers.Set("X-Codex-Window-Id", "T:0")
							headers.Set("X-Client-Request-Id", "R")
						case "embedded-header":
							headers.Set("X-Codex-Turn-Metadata", embedded)
						case "embedded-body":
							set("client_metadata.x-codex-turn-metadata", embedded)
						case "aliases":
							set("client_metadata.session-id", "P")
							set("client_metadata.window_id", "T:0")
							set("client_metadata.client_request_id", "R")
						case "conflict":
							headers.Set("Session-Id", "P")
							set("client_metadata.session-id", "C1")
							set("client_metadata.session_id", "C2")
							set("session-id", "C3")
						}
						payload := doc.Bytes()
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: headers, OriginalRequest: payload}
						req := core.Request{Model: "gpt-6-astra", Payload: payload}
						ctx := usage.WithAPIKey(t.Context(), "caller-a")
						var got fingerprintRequestCapture
						if path == "websocket" {
							if _, err := wsExec.Execute(core.WithDownstreamWebsocket(ctx), isolationAuth(wsServer.URL), req, opts); err != nil {
								t.Fatal(err)
							}
							frame := <-wsCaptures
							got = fingerprintRequestCapture{frame.headers, frame.body}
						} else {
							auth := isolationAuth(server.URL)
							if path == "siwc" {
								auth.Metadata["use_siwc"] = true
								auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
							}
							isolationPathExecute(t, ctx, exec, auth, req, opts, false)
							got = <-captures
						}
						root := ojson.ParseBytes(got.body)
						cm := root.Get("client_metadata")
						h := got.headers.Get("X-Codex-Turn-Metadata")
						t.Logf("request=%s embedded_header=%s session_id=%s body=%s", payload, h, got.headers.Get("Session_id"), got.body)
						if root.Get("session_id").Exists() || root.Get("session-id").Exists() || strings.Contains(cm.Raw, `"P"`) || strings.Contains(h, `"P"`) {
							t.Error("raw source or root alias escaped")
						}
						if root.Get("business.session_id").Str != "keep" || root.Get("tools.0.parameters.properties.session_id.default").Str != "keep" {
							t.Error("identity projection changed business data")
						}
						if path == "siwc" {
							if !doc.Get("client_metadata").Exists() && cm.Exists() {
								t.Error("restricted request gained a metadata object")
							}
							return
						}
						if source == "embedded-header" || source == "embedded-body" {
							if source == "embedded-body" {
								h = cm.Get("x-codex-turn-metadata").Str
							}
							if ojson.Get(h, "custom").Str != "keep" || ojson.Get(h, "session_id").Str == "" || ojson.Get(h, "session_id").Str == "P" {
								t.Error("embedded identity was lost or not projected")
							}
						}
						if mode == config.CodexFingerprintDevice {
							switch source {
							case "embedded-header", "embedded-body", "aliases":
								for _, key := range []string{"session_id", "thread_id", "x-codex-window-id", "x-client-request-id"} {
									if cm.Get(key).Exists() {
										t.Errorf("unexpected duplicate flat carrier %q", key)
									}
								}
							default:
								if cm.Get("session_id").Str != "08c08175-bcc2-4997-b890-f8f0caf6295f" {
									t.Error("root migration, flat header or alias conflict did not resolve to P")
								}
							}
						} else if cm.Get("session_id").Str != "b383fc91-7289-4598-adcb-59d7f7554635" {
							t.Error("converged session differs from independent seed vector")
						}
					})
				}
			})
		}
	}
}

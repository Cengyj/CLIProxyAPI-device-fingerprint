package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func identityThreadServer(t *testing.T) (string, <-chan codexIdentityWire) {
	t.Helper()
	captured := make(chan codexIdentityWire, 1)
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := connections.Add(1)
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if errClose := conn.Close(); errClose != nil {
				t.Log(errClose)
			}
		}()
		for i := 1; ; i++ {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			captured <- codexIdentityWire{conn: n, headers: r.Header.Clone(), body: body}
			for _, event := range []string{"response.created", "response.completed"} {
				frame := ojson.NewDocString(identityDone)
				_ = frame.Set("type", event)
				_ = frame.Set("response.id", fmt.Sprintf("resp_%d", i))
				if errWrite := conn.WriteMessage(websocket.TextMessage, frame.Bytes()); errWrite != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	return server.URL, captured
}

func TestCodexIdentityWSPreparedBeforeReplacement(t *testing.T) {
	url, wire := codexIdentityServer(t)
	a, req, opts := codexIdentityFixture(url)
	session := uuid.NewString()
	opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: "caller", coreexecutor.ExecutionSessionMetadataKey: session}
	opts.Headers = http.Header{"Thread-Id": {"R"}}
	cfg := identityConfig()
	exec := NewCodexWebsocketsExecutor(cfg)
	defer exec.CloseExecutionSession(session)
	root := func() *codexWebsocketSession {
		req.Payload = codexThreadFixture(t, session, "R", "", "")
		sendIdentityRequest(t, "ws", cfg, a, req, opts)
		<-wire
		return exec.getOrCreateSession(session)
	}
	sess := root()
	req.Payload = codexThreadFixture(t, session, "C", "R", "R")
	p, err := exec.prepareCodexWebsocketStream(t.Context(), a, req, opts, sess)
	if err != nil || !p.identity.ThreadBound() {
		t.Fatalf("missing live binding: %v", err)
	}
	exec.CloseExecutionSession(session)
	for _, replacement := range []*codexWebsocketSession{newEphemeralCodexWebsocketSession(), root()} {
		_, err = exec.checkIdentity(p.identity.Context(t.Context()), replacement, p.wsHeaders, p.clientBody, a, p.wsURL, false, p.scope, p.originalPayload, nil)
		if !coreexecutor.IsUpstreamWebsocketTurnError(err) {
			t.Errorf("prepared child accepted on a different socket: %v", err)
		}
	}
}

func TestCodexIdentityWSRootChain(t *testing.T) {
	for _, path := range []string{"ws", "ws-stream", "duplex"} {
		for _, kind := range []string{"thread", "turn", "full", "foreign", "conflict", "anonymous", "multi", "intercept", "removed", "rewrite", "unrelated", "override", "append", "append-intercept"} {
			intercept := kind == "intercept" || kind == "removed" || kind == "rewrite" || kind == "unrelated"
			appendTurn := kind == "append" || kind == "append-intercept"
			if (intercept || appendTurn) && path != "duplex" {
				continue
			}
			t.Run(path+"/"+kind, func(t *testing.T) {
				url, wire := identityThreadServer(t)
				a, req, opts := codexIdentityFixture(url)
				session := uuid.NewString()
				opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: "caller", coreexecutor.ExecutionSessionMetadataKey: session}
				opts.Headers = http.Header{"Thread-Id": {"R"}}
				initial := codexThreadFixture(t, session, "R", "", "")
				turn := ojson.GetBytes(initial, "client_metadata.x-codex-turn-metadata").String()
				switch kind {
				case "turn":
					opts.Headers = http.Header{"X-Codex-Turn-Metadata": {turn}}
				case "full":
					opts.Headers.Set("X-Codex-Turn-Metadata", turn)
					opts.Headers.Set("Session-Id", session)
				case "foreign":
					opts.Headers.Set("Thread-Id", "other")
				case "anonymous":
					delete(opts.Metadata, coreexecutor.CallerScopeMetadataKey)
				case "multi":
					opts.Headers.Add("Thread-Id", "R")
				case "override":
					a.Attributes["header:Thread-Id"] = "other"
				case "intercept", "removed", "rewrite", "unrelated":
					opts.Headers.Set("Session-Id", session)
					opts.Headers.Set("X-Codex-Turn-Metadata", turn)
					opts.RequestAfterAuthInterceptor = func(_ context.Context, r coreexecutor.RequestAfterAuthInterceptRequest) coreexecutor.RequestAfterAuthInterceptResponse {
						if ojson.GetBytes(r.Body, "client_metadata.thread_id").String() != "D" {
							return coreexecutor.RequestAfterAuthInterceptResponse{}
						}
						if kind == "rewrite" {
							return coreexecutor.RequestAfterAuthInterceptResponse{Headers: http.Header{"Thread-Id": {"R"}}}
						}
						if kind == "unrelated" {
							return coreexecutor.RequestAfterAuthInterceptResponse{Headers: http.Header{"X-Test": {"ok"}}}
						}
						if kind == "removed" {
							return coreexecutor.RequestAfterAuthInterceptResponse{ClearHeaders: []string{"X-Codex-Turn-Metadata"}}
						}
						changed := ojson.NewDocString(turn)
						_ = changed.Set("turn_id", "replacement")
						return coreexecutor.RequestAfterAuthInterceptResponse{Headers: http.Header{"X-Codex-Turn-Metadata": {changed.String()}}}
					}
				}
				cfg := identityConfig()
				cfg.Codex.ResponseSteering = true
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				exec := NewCodexWebsocketsExecutor(cfg)
				defer exec.CloseExecutionSession(session)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if appendTurn {
					ctx = coreexecutor.WithWebsocketTurnAuthorizer(ctx, func(payload []byte) ([]byte, error) {
						if ojson.GetBytes(payload, "model").String() != req.Model || ojson.GetBytes(payload, "previous_response_id").Exists() {
							t.Error("authorization must see the bound model before append resolution")
						}
						// The authorization buffer must not alias the submitted append.
						clear(payload)
						return nil, nil
					})
				}
				if kind == "append-intercept" {
					opts.RequestAfterAuthInterceptor = func(_ context.Context, r coreexecutor.RequestAfterAuthInterceptRequest) coreexecutor.RequestAfterAuthInterceptResponse {
						doc := ojson.NewDoc(bytes.Clone(r.Body))
						if doc.Get("type").String() != "response.append" || doc.Get("previous_response_id").String() == "" || doc.Get("model").Exists() {
							t.Error("interceptor did not receive the resolved append")
						}
						if err := doc.Set("from_interceptor", true); err != nil {
							t.Error(err)
						}
						return coreexecutor.RequestAfterAuthInterceptResponse{Body: doc.Bytes()}
					}
				}
				input := make(chan coreexecutor.WebsocketInput, 1)
				var result *coreexecutor.StreamResult
				sentCount := 0
				send := func(thread, parent string) codexIdentityWire {
					t.Helper()
					doc := ojson.NewDoc(codexThreadFixture(t, session, thread, parent, parent))
					if parent != "" {
						extra := parent
						if kind == "conflict" && thread == "C" {
							extra = "other"
						}
						if err := doc.Set("metadata.parentThreadId", extra); err != nil {
							t.Fatal(err)
						}
					}
					if path == "duplex" {
						_ = doc.Set("type", "response.create")
						if parent != "" && appendTurn {
							_ = doc.Set("type", "response.append")
							_ = doc.Delete("model")
						} else if parent != "" {
							_ = doc.Set("previous_response_id", fmt.Sprintf("resp_%d", sentCount))
						}
					}
					req.Payload = doc.Bytes()
					original := bytes.Clone(req.Payload)
					if path != "duplex" {
						sendIdentityRequest(t, path, cfg, a, req, opts)
					} else {
						if result == nil {
							var err error
							result, err = exec.ExecuteStream(coreexecutor.WithWebsocketInput(coreexecutor.WithDownstreamWebsocket(ctx), input), a, req, opts)
							if err != nil {
								t.Fatal(err)
							}
						} else {
							input <- coreexecutor.WebsocketInput{Payload: req.Payload}
						}
						for {
							chunk, ok := <-result.Chunks
							if !ok || chunk.Err != nil {
								t.Fatalf("stream closed: %v", chunk.Err)
							}
							data := bytes.TrimSpace(bytes.TrimPrefix(chunk.Payload, []byte("data:")))
							event := ojson.GetBytes(data, "type").String()
							if event == "error" {
								t.Fatal("unexpected create rejection")
							}
							if event == "response.completed" {
								if ojson.GetBytes(data, "response.id").String() != fmt.Sprintf("resp_%d", sentCount+1) {
									t.Fatal("wrong acknowledgement")
								}
								break
							}
						}
					}
					got := <-wire
					sentCount++
					wantParent := doc.Get("previous_response_id").String()
					if appendTurn && parent != "" {
						wantParent = fmt.Sprintf("resp_%d", sentCount-1)
						if !bytes.Equal(req.Payload, original) || ojson.GetBytes(got.body, "from_interceptor").Bool() != (kind == "append-intercept") {
							t.Fatal("append mutated the input or lost the intercepted payload")
						}
					}
					if ojson.GetBytes(got.body, "previous_response_id").String() != wantParent {
						t.Fatal("previous response changed")
					}
					if ojson.GetBytes(got.body, "audit").Raw != `["once"]` || ojson.GetBytes(got.body, "metadata.parentThreadId").String() != doc.Get("metadata.parentThreadId").String() {
						t.Fatal("final rules or extra reference changed")
					}
					inner := ojson.Parse(ojson.GetBytes(got.body, "client_metadata.x-codex-turn-metadata").String())
					if inner.Get("forked_from_id").String() != "thread-A" || inner.Get("turn_started_at_unix_ms").Raw != "9007199254740993" {
						t.Fatal("opaque ID or timestamp changed")
					}
					return got
				}
				root := send("R", "")
				sent := map[string]codexIdentityWire{"R": root}
				for _, pair := range [][2]string{{"C", "R"}, {"D", "C"}, {"E", "D"}, {"S", "R"}, {"F", "C"}} {
					thread, parent := pair[0], pair[1]
					got := send(thread, parent)
					want := appendTurn || kind == "thread" || kind == "turn" || kind == "full" || kind == "conflict" && thread == "S" || kind == "unrelated" || intercept && thread != "D" && thread != "E"
					if got.conn != root.conn || codexIdentityLinked(got, sent[parent]) != want {
						t.Errorf("edge %s to %s, want link %t on original socket", parent, thread, want)
					}
					sent[thread] = got
				}
			})
		}
	}
}

func TestCodexIdentityWSRootRedial(t *testing.T) {
	for _, path := range []string{"ws", "ws-stream"} {
		t.Run(path, func(t *testing.T) {
			url, wire := codexIdentityServer(t)
			a, req, opts := codexIdentityFixture(url)
			session := uuid.NewString()
			opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: "caller", coreexecutor.ExecutionSessionMetadataKey: session}
			cfg := identityConfig()
			exec := NewCodexWebsocketsExecutor(cfg)
			defer exec.CloseExecutionSession(session)
			send := func(root, thread, parent string) codexIdentityWire {
				opts.Headers = http.Header{"Thread-Id": {root}}
				req.Payload = codexThreadFixture(t, session, thread, parent, parent)
				sendIdentityRequest(t, path, cfg, a, req, opts)
				return <-wire
			}
			root := send("R", "R", "")
			child := send("R", "C", "R")
			if !codexIdentityLinked(child, root) {
				t.Fatal("missing first link")
			}
			exec.CloseExecutionSession(session)
			stale := send("R", "X", "R")
			if stale.conn == root.conn || codexIdentityLinked(stale, root) {
				t.Error("new socket inherited old root")
			}
			second := send("R", "R", "")
			if codexIdentityLinked(send("R", "D", "C"), child) {
				t.Error("root renewal resurrected a child from another connection")
			}
			if !codexIdentityLinked(send("R", "C", "R"), second) {
				t.Error("valid new branch rejected")
			}
			third := send("T", "T", "")
			if codexIdentityLinked(send("T", "D", "C"), child) {
				t.Error("foreign root inherited branch")
			}
			own := send("T", "C", "T")
			if !codexIdentityLinked(own, third) || !codexIdentityLinked(send("T", "D", "C"), own) {
				t.Error("same thread name under new root was not independently observed")
			}
		})
	}
}

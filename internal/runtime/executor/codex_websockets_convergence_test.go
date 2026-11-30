package executor

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Exercise both executor entry points. Continuation IDs must come from actual
// completion events and are valid only on the socket which emitted them.
func TestCodexWebsocketConvergenceReceiver(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		var sharedSession, sharedThread string
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream_%v", mode, stream), func(t *testing.T) {
				type receipt struct {
					Body        string
					Headers     http.Header
					Conn, Frame int
					Response    string
				}
				var mu sync.Mutex
				var capture []receipt
				connections := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					mu.Lock()
					connections++
					n := connections
					mu.Unlock()
					last := ""
					for i := 1; ; i++ {
						_, frame, err := conn.ReadMessage()
						if err != nil {
							return
						}
						id := fmt.Sprintf("resp_local_%d_%d", n, i)
						prev := ojson.GetBytesNoCopy(frame, "previous_response_id").String()
						if prev != "" && prev != last {
							t.Errorf("receiver %d got parent %q, want %q", n, prev, last)
							return
						}
						last = id
						hdr := r.Header.Clone()
						hdr.Del("Authorization")
						hdr.Del("Sec-Websocket-Key")
						mu.Lock()
						capture = append(capture, receipt{string(frame), hdr, n, i, id})
						mu.Unlock()
						for _, event := range []string{"response.created", "response.completed"} {
							msg := fmt.Sprintf(`{"type":%q,"response":{"id":%q,"status":"completed","output":[]}}`, event, id)
							if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
								return
							}
						}
					}
				}))
				defer server.Close()
				e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
				e.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer e.CloseExecutionSession(t.Name())
				auth := codexOAuthTestAuth(server.URL)
				auth.ID = "synthetic-member.json"
				auth.Metadata["chatgpt_user_id"] = "fixture-member"
				auth.Metadata["plan_type"] = "team"
				raw, err := json.Marshal(auth.Metadata)
				if err != nil {
					t.Fatal(err)
				}
				auth.BindFileSnapshot(auth.ID, raw)
				opts := core.Options{SourceFormat: translator.FromString("codex"), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: "verified-fixture-caller"},
					Headers: http.Header{"Session-Id": {"wire-header-root"}, "Thread-Id": {"wire-header-thread"}, "X-Codex-Turn-Metadata": {`{"session_id":"header-turn","thread_id":"header-thread"}`}}}
				lastID := ""
				for i := 1; i <= 2; i++ {
					doc := ojson.NewDocString(`{"model":"gpt-5.4","input":[{"role":"user","content":"fresh input"}],"client_metadata":{}}`)
					if i == 1 {
						_ = doc.Set("client_metadata.session_id", "wire-body-root")
						_ = doc.Set("client_metadata.thread_id", "wire-body-child")
					} else {
						_ = doc.Set("previous_response_id", lastID)
					}
					_ = doc.Set("client_metadata.x-codex-turn-metadata", fmt.Sprintf(`{"session_id":"body-turn-%d","thread_id":"child-%d","turn_id":"local-turn-%d","turn_started_at_unix_ms":190000000000%d}`, i, i, i, i))
					req := core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}
					if stream {
						result, err := e.ExecuteStream(t.Context(), auth, req, opts)
						if err != nil {
							t.Fatal(err)
						}
						lastID = ""
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								t.Fatal(chunk.Err)
							}
							body := bytes.TrimSpace(bytes.TrimPrefix(chunk.Payload, []byte("data:")))
							if ojson.GetBytesNoCopy(body, "type").String() == "response.completed" {
								lastID = ojson.GetBytesNoCopy(body, "response.id").String()
							}
						}
					} else {
						resp, err := e.Execute(t.Context(), auth, req, opts)
						if err != nil {
							t.Fatal(err)
						}
						lastID = ojson.GetBytesNoCopy(resp.Payload, "id").String()
						if lastID == "" {
							lastID = ojson.GetBytesNoCopy(resp.Payload, "response.id").String()
						}
					}
					if lastID == "" {
						t.Fatal("executor returned no actual response ID")
					}
				}
				mu.Lock()
				defer mu.Unlock()
				for _, rec := range capture {
					b, _ := json.Marshal(rec)
					t.Logf("WS_RECEIVER %s", b)
				}
				if connections != 1 || len(capture) != 2 || capture[1].Conn != capture[0].Conn {
					t.Fatalf("connections %d frames %d", connections, len(capture))
				}
				first := capture[0]
				headerSession := first.Headers.Get("Session_id")
				if headerSession == "" {
					headerSession = first.Headers.Get("Session-Id")
				}
				thread := first.Headers.Get("Thread-Id")
				if headerSession == "" || thread == "" || first.Headers.Get("X-Codex-Window-Id") != thread+":0" || (mode == "full") != (thread == headerSession) {
					t.Errorf("handshake %q %q %q", headerSession, thread, first.Headers.Get("X-Codex-Window-Id"))
				}
				if !stream {
					sharedSession, sharedThread = headerSession, thread
				} else if sharedSession != headerSession || sharedThread != thread {
					t.Errorf("sync and streaming identities differ: %q %q, %q %q", sharedSession, sharedThread, headerSession, thread)
				}
				for _, rec := range capture {
					turn := ojson.Parse(ojson.Get(rec.Body, "client_metadata.x-codex-turn-metadata").Str)
					if turn.Get("session_id").Str != headerSession || turn.Get("thread_id").Str != thread || turn.Get("turn_id").Str != fmt.Sprintf("local-turn-%d", rec.Frame) {
						t.Errorf("frame %d mismatches handshake/turn: %s", rec.Frame, turn.Raw)
					}
					if rec.Frame == 1 {
						hs := ojson.Parse(first.Headers.Get("X-Codex-Turn-Metadata"))
						if hs.Get("session_id").Str != headerSession || hs.Get("thread_id").Str != thread || hs.Get("turn_id").Str != turn.Get("turn_id").Str || hs.Get("turn_started_at_unix_ms").Raw != turn.Get("turn_started_at_unix_ms").Raw {
							t.Errorf("first frame turn differs from first handshake turn %s", hs.Raw)
						}
					}
				}
			})
		}
	}
}

// Different downstream executions can publish identical full-mode IDs. The
// authenticated caller and the response observed on this physical socket
// remain independent requirements for a control.
func TestCodexConvergedWebsocketControlOwner(t *testing.T) {
	e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}})
	auth := codexDeviceWSAuth("http://127.0.0.1")
	auth.Metadata["chatgpt_user_id"] = "member"
	policy, _ := e.resolveDeviceAttempt(auth, false, "http://127.0.0.1/responses")
	if !policy.SessionMode() {
		t.Fatal("fixture lacks reliable member")
	}
	conn := new(websocket.Conn)
	s := &codexWebsocketSession{conn: conn, activeConn: conn, activeCh: make(chan codexWebsocketRead), responseStateConn: conn,
		device: codexWebsocketDeviceSnapshot{policy: policy, codexWebsocketConversation: codexWebsocketConversation{callerScope: "caller-A"}}}
	s.rememberResponseRoot(conn, "active-here", [32]byte{1})
	for _, tc := range []struct {
		active, caller, target string
		ok                     bool
	}{
		{"", "caller-A", "another-execution", false},
		{"active-here", "caller-B", "active-here", false},
		{"active-here", "", "active-here", false},
		{"active-here", "caller-A", "another-execution", false},
		{"active-here", "caller-A", "active-here", true},
	} {
		s.activeResponseID = tc.active
		_, err := s.interruptTarget(conn, tc.target, tc.caller)
		if (err == nil) != tc.ok {
			t.Fatalf("active %q caller %q target %q got %v", tc.active, tc.caller, tc.target, err)
		}
	}
}

func TestCodexConvergedWebsocketPreviousOwnership(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		t.Run(mode, func(t *testing.T) {
			server, frames, connections := newCodexDeviceWSServer(t)
			e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
			e.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer e.CloseExecutionSession(t.Name())
			auth := codexDeviceWSAuth(server.URL)
			auth.Metadata["chatgpt_user_id"] = "member"
			opts := managedInstructionsOptions(t)
			opts.Metadata[core.CallerScopeMetadataKey] = "caller-A"
			const fresh = `{"input":[{"role":"user","content":"first"}],"client_metadata":{"session_id":"shared"}}`
			if err := runCodexDeviceWSTurn(t, e, t.Context(), auth, opts, fresh, false); err != nil {
				t.Fatal(err)
			}
			first := <-frames
			const valid = `{"input":[{"role":"user","content":"receipt"}],"previous_response_id":"r0"}`
			const foreign = `{"input":[{"role":"user","content":"receipt"}],"previous_response_id":"issued-elsewhere"}`
			for _, tc := range []struct{ caller, body string }{{"caller-B", valid}, {"caller-A", foreign}} {
				opts.Metadata[core.CallerScopeMetadataKey] = tc.caller
				err := runCodexDeviceWSTurn(t, e, t.Context(), auth, opts, tc.body, true)
				if !core.IsUpstreamWebsocketReplayRequired(err) {
					t.Fatalf("invalid continuation %s = %v", tc.caller, err)
				}
			}
			s := e.getOrCreateSession(t.Name())
			s.connMu.Lock()
			old := s.conn
			s.connMu.Unlock()
			e.invalidateUpstreamConnWithoutDisconnectNotify(s, old, "test_disconnect", nil)
			if err := runCodexDeviceWSTurn(t, e, t.Context(), auth, opts, valid, false); !core.IsUpstreamWebsocketReplayRequired(err) {
				t.Fatalf("lost continuation = %v", err)
			}
			if len(frames) != 0 || connections.Load() != 1 {
				t.Fatal("foreign/lost continuation sent upstream")
			}
			if err := runCodexDeviceWSTurn(t, e, t.Context(), auth, opts, fresh, true); err != nil {
				t.Fatal(err)
			}
			next := <-frames
			if first.connection == next.connection || connections.Load() != 2 {
				t.Fatal("new independent request failed to open new socket")
			}
		})
	}
}

// A direct SDK invocation has no manager continuity context. A rejected
// upgrade and its HTTP retry still represent the same anonymous logical call.
func TestCodexWebsocketHTTPUpgradeRetryIdentity(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream_%v", stream), func(t *testing.T) {
			var mu sync.Mutex
			var attempts []http.Header
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hdr := r.Header.Clone()
				hdr.Del("Authorization")
				hdr.Del("Sec-Websocket-Key")
				mu.Lock()
				attempts = append(attempts, hdr)
				mu.Unlock()
				if websocket.IsWebSocketUpgrade(r) {
					http.Error(w, "use HTTP", http.StatusUpgradeRequired)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"http-retry-receipt","status":"completed","output":[]}}`+"\n\n")
			}))
			defer server.Close()
			auth := codexDeviceWSAuth(server.URL)
			auth.Metadata["chatgpt_user_id"] = "retry-member"
			e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}})
			opts := core.Options{SourceFormat: translator.FromString("codex"), Headers: http.Header{"X-Codex-Turn-Metadata": {`{}`}, "X-Client-Request-Id": {"request-retried"}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "sdk-caller"}}
			if err := runCodexDeviceWSTurn(t, e, t.Context(), auth, opts, `{"input":[],"client_metadata":{"x-codex-turn-metadata":"{}"}}`, stream); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(attempts) != 2 {
				t.Fatalf("got %d attempts", len(attempts))
			}
			for i, h := range attempts {
				raw, _ := json.Marshal(h)
				t.Logf("WS_426_RECEIVER attempt=%d headers=%s", i+1, raw)
			}
			for _, key := range []string{"Thread-Id", "X-Codex-Window-Id", "X-Codex-Turn-Metadata", "X-Client-Request-Id"} {
				if a, b := attempts[0].Get(key), attempts[1].Get(key); a == "" || a != b {
					t.Errorf("%s differs across 426 fallback %q vs %q", key, a, b)
				}
			}
			turn := ojson.Parse(attempts[1].Get("X-Codex-Turn-Metadata"))
			if turn.Get("turn_id").Str == "" || turn.Get("turn_started_at_unix_ms").Int() <= 0 {
				t.Errorf("turn incomplete: %s", turn.Raw)
			}
		})
	}
}

// A retained 101 without a business frame still carries the first turn in its
// handshake. Once the first frame is committed, later turns may change time
// and turn ID while keeping the same stable wire identity.
func TestCodexWebsocketConvergedHandshakeBeforeFrame(t *testing.T) {
	server, frames, count := newCodexDeviceWSServer(t)
	e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}})
	e.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer e.CloseExecutionSession(t.Name())
	auth := codexDeviceWSAuth(server.URL)
	auth.Metadata["chatgpt_user_id"] = "member"
	opts := managedInstructionsOptions(t)
	opts.Metadata[core.CallerScopeMetadataKey] = "caller"
	opts.Headers = http.Header{"Session-Id": {"root"}, "X-Codex-Turn-Metadata": {`{}`}}
	payload := func(n int) string {
		doc := ojson.NewDocString(`{"input":[{"role":"user","content":"next"}],"client_metadata":{}}`)
		_ = doc.Set("client_metadata.x-codex-turn-metadata", fmt.Sprintf(`{"turn_id":"turn-%d","turn_started_at_unix_ms":190000000000%d}`, n, n))
		return doc.String()
	}
	sess := e.getOrCreateSession(t.Name())
	first, err := e.prepareCodexWebsocketStream(t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: []byte(payload(1))}, opts, sess)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, upgrade, err := e.ensureUpstreamConnWithSIWC(t.Context(), auth, sess, auth.ID, first.wsURL, first.wsHeaders, first.useSIWC, first.device)
	if err != nil || conn == nil || upgrade == nil || upgrade.StatusCode != 101 {
		t.Fatalf("upgrade before create: %v %v", upgrade, err)
	}
	if len(frames) != 0 || count.Load() != 1 {
		t.Fatal("unexpected first business frame")
	}
	t.Log("WS_101_RECEIVER empty upgrade, 1 connection 0 business frames")
	for _, turn := range []int{2, 3} {
		if err := runCodexDeviceWSTurn(t, e, t.Context(), auth, opts, payload(turn), false); err != nil {
			t.Fatal(err)
		}
		got := <-frames
		if got.connection != 2 || count.Load() != 2 {
			t.Fatalf("turn %d arrived on connection %d after %d upgrades", turn, got.connection, count.Load())
		}
		if v := ojson.Get(got.headers.Get("X-Codex-Turn-Metadata"), "turn_id").String(); v != "turn-2" {
			t.Fatalf("frozen 101 turn %q", v)
		}
		frameTurn := ojson.Get(ojson.GetBytesNoCopy(got.body, "client_metadata.x-codex-turn-metadata").Str, "turn_id").Str
		if frameTurn != fmt.Sprintf("turn-%d", turn) {
			t.Fatalf("wrong frame turn %q", frameTurn)
		}
		t.Logf("WS_101_RECEIVER turn=%d conn=%d header_turn=%s frame_turn=%s", turn, got.connection, got.headers.Get("X-Codex-Turn-Metadata"), frameTurn)
	}
}

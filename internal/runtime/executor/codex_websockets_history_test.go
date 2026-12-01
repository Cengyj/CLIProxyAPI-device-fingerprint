package executor

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestCodexTerminalHistoryModel(t *testing.T) {
	for _, seed := range []uint64{1, 42, 20261130} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
			h := codexTerminalHistory{bounded: true}
			var want []string
			incomplete := false
			for step := 0; step < 20000; step++ {
				id := fmt.Sprintf("response-%d", step)
				if step > 4500 && rng.IntN(4) == 0 {
					id = fmt.Sprintf("response-%d", rng.IntN(step))
				}
				if step%1703 == 1702 {
					id = strings.Repeat("x", (1<<20)+1)
				}
				h.remember(id)
				if len(id) > 1<<20 {
					incomplete = true
				} else if !slices.Contains(want, id) {
					want = append(want, id)
					bytes := 0
					for _, v := range want {
						bytes += len(v)
					}
					for len(want) > 4096 || bytes > 1<<20 {
						bytes -= len(want[0])
						want = want[1:]
						incomplete = true
					}
				}
				if len(h.entries) != len(want) || h.incomplete != incomplete || len(h.entries) > 4096 || h.bytes > 1<<20 {
					t.Fatalf("seed=%d step=%d bounds differ", seed, step)
				}
				if step%127 == 0 {
					for _, v := range want {
						if !h.contains(v) {
							t.Fatalf("seed=%d step=%d lost %q", seed, step, v)
						}
					}
					wanted := make(map[string]bool, len(want))
					for _, v := range want {
						wanted[v] = true
					}
					for v := range h.entries {
						if !wanted[v] {
							t.Fatalf("seed=%d step=%d unexpected %q", seed, step, v)
						}
					}
				}
			}
		})
	}
}

func TestCodexTerminalHistoryByteLimitAndDuplicates(t *testing.T) {
	h := codexTerminalHistory{bounded: true}
	a, b, c := strings.Repeat("a", 400000), strings.Repeat("b", 400000), strings.Repeat("c", 400000)
	h.remember(a)
	h.remember(b)
	h.remember(a)
	h.remember(c)
	if h.contains(a) || !h.contains(b) || !h.contains(c) || !h.incomplete || h.bytes != 800000 {
		t.Fatal("byte eviction or duplicate FIFO order incorrect")
	}
	h.remember(strings.Repeat("z", (1<<20)+1))
	if len(h.entries) != 2 || h.bytes != 800000 {
		t.Fatal("oversized ID disturbed retained receipts")
	}
	off := codexTerminalHistory{}
	for i := 0; i < 5000; i++ {
		off.remember(fmt.Sprint(i))
	}
	if len(off.entries) != 5000 || off.incomplete || len(off.order) != 0 {
		t.Fatal("off history contract changed")
	}
}

func TestCodexDuplexTerminalWindowContinuation(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			const turns = 4100
			var frames atomic.Int32
			peerDone := make(chan struct{})
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(peerDone)
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				for {
					_, _, err := conn.ReadMessage()
					if err != nil {
						return
					}
					n := frames.Add(1)
					id := fmt.Sprintf("r%d", n)
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q}}`, id)))
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"output":[]}}`, id)))
				}
			}))
			defer peer.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			auth := codexDeviceWSAuth(peer.URL)
			auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
			ctx, cancel := context.WithTimeout(usage.WithAPIKey(t.Context(), "window-caller"), 20*time.Second)
			defer cancel()
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			opts := managedInstructionsOptions(t)
			opts.Metadata[core.CallerScopeMetadataKey] = session.CallerScope("window-caller")
			result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"first","client_metadata":{"session_id":"root"}}`)}, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				for range result.Chunks {
				}
			}()
			last := ""
			wait := func() string {
				t.Helper()
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if ojson.GetBytes(chunk.Payload, "type").Str == "response.completed" {
						return ojson.GetBytes(chunk.Payload, "response.id").Str
					}
					if ojson.GetBytes(chunk.Payload, "type").Str == "error" {
						t.Fatalf("valid latest continuation failed: %s", chunk.Payload)
					}
				}
				t.Fatal("stream ended")
				return ""
			}
			for n := 1; n <= turns; n++ {
				if n > 1 {
					input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":"next"}`, last))}
				}
				last = wait()
			}
			sess := exec.getOrCreateSession(t.Name())
			sess.activeMu.Lock()
			size, bytes, incomplete := len(sess.terminalResponses.entries), sess.terminalResponses.bytes, sess.terminalResponses.incomplete
			sess.activeMu.Unlock()
			if size != 4096 || bytes > 1<<20 || !incomplete {
				t.Fatalf("history not bounded: %d/%d incomplete=%t", size, bytes, incomplete)
			}
			if err := exec.InterruptExecutionSession(ctx, t.Name(), []byte(`{"type":"response.interrupt","response_id":"r1"}`)); !errors.Is(err, core.ErrUpstreamWebsocketInterruptRejected) {
				t.Fatalf("expired interrupt = %v", err)
			}
			{
				input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","previous_response_id":"r1","input":"old"}`)}
				chunk := <-result.Chunks
				if chunk.Err != nil || ojson.GetBytes(chunk.Payload, "error.code").Str != "previous_response_not_found" {
					t.Fatalf("expired parent not rejected: %s %v", chunk.Payload, chunk.Err)
				}
			}
			input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":"latest still works"}`, last))}
			if got := wait(); got != "r4101" || frames.Load() != 4101 {
				t.Fatalf("latest chain lost or old operation was sent: %s frames=%d", got, frames.Load())
			}
			cancel()
			for range result.Chunks {
			}
			select {
			case <-peerDone:
			case <-time.After(3 * time.Second):
				t.Fatal("peer not released")
			}
		})
	}
}

// Seed only the history state; the long-connection test above independently
// verifies reaching that state through 4100 real exchanges.
func TestCodexDuplexExpiredFailureAttribution(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		for _, before := range []bool{true, false} {
			for _, status := range []int{400, 401, 403, 429} {
				for _, idless := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/before=%t/status=%d/idless=%t", mode, before, status, idless), func(t *testing.T) {
						failure := fmt.Sprintf(`{"type":"error","status":%d,"error":{"type":"invalid_request_error","message":"late failure"},"response_id":"old-0"}`, status)
						if idless {
							failure = strings.Replace(failure, `,"response_id":"old-0"`, "", 1)
						}
						peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
							if err != nil {
								return
							}
							defer c.Close()
							for n := 1; ; n++ {
								if _, _, err = c.ReadMessage(); err != nil {
									return
								}
								created := fmt.Sprintf(`{"type":"response.created","response":{"id":"r%d"}}`, n)
								if n == 2 && before {
									_ = c.WriteMessage(websocket.TextMessage, []byte(failure))
								}
								_ = c.WriteMessage(websocket.TextMessage, []byte(created))
								if n == 2 && !before {
									_ = c.WriteMessage(websocket.TextMessage, []byte(failure))
								}
								_ = c.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"r%d","output":[]}}`, n)))
							}
						}))
						defer peer.Close()
						exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}})
						exec.store = &codexWebsocketSessionStore{}
						defer exec.CloseExecutionSession(t.Name())
						ctx, cancel := context.WithTimeout(usage.WithAPIKey(t.Context(), "expired-failure-caller"), 5*time.Second)
						defer cancel()
						input := make(chan core.WebsocketInput, 1)
						ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
						result, err := exec.ExecuteStream(ctx, codexDeviceWSAuth(peer.URL), core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"first","client_metadata":{"session_id":"root"}}`)}, managedInstructionsOptions(t))
						if err != nil {
							t.Fatal(err)
						}
						defer func() {
							cancel()
							for range result.Chunks {
							}
						}()
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								t.Fatal(chunk.Err)
							}
							if ojson.GetBytes(chunk.Payload, "type").Str == "response.completed" {
								break
							}
						}
						sess := exec.getOrCreateSession(t.Name())
						sess.activeMu.Lock()
						for n := 0; n < 4100; n++ {
							sess.terminalResponses.remember(fmt.Sprintf("old-%d", n))
						}
						sess.activeMu.Unlock()
						input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","input":"second","client_metadata":{"session_id":"root"}}`)}
						sawFailure := false
						for chunk := range result.Chunks {
							if string(chunk.Payload) == failure {
								sawFailure = true
							}
							if chunk.Err != nil {
								if !sawFailure {
									t.Fatal("connection ended before forwarding original failure")
								}
								if status != 400 {
									var code interface{ StatusCode() int }
									if !errors.As(chunk.Err, &code) || code.StatusCode() != status {
										t.Fatalf("credential health classification lost: %v", chunk.Err)
									}
								} else {
									var connectionErr *codexDuplexConnectionError
									if !errors.As(chunk.Err, &connectionErr) {
										t.Fatalf("ambiguous failure not connection scoped: %v", chunk.Err)
									}
								}
								if status == 400 && !before && !idless {
									t.Fatalf("explicit old failure ended known current response: %v", chunk.Err)
								}
								return
							}
							if ojson.GetBytes(chunk.Payload, "type").Str == "response.completed" && ojson.GetBytes(chunk.Payload, "response.id").Str == "r2" {
								if !sawFailure || status != 400 || before || idless {
									t.Fatal("ambiguous/credential failure was attributed to active or pending response")
								}
								return
							}
						}
						t.Fatal("stream ended without expected result")
					})
				}
			}
		}
	}
}

func TestCodexTerminalHistoryResetsOnlyOnNewPhysicalConnection(t *testing.T) {
	first, second := &websocket.Conn{}, &websocket.Conn{}
	sess := &codexWebsocketSession{conn: first}
	sess.device.policy.Enabled = true
	sess.resetTerminalError(first)
	for n := 0; n < 4100; n++ {
		sess.terminalResponses.remember(fmt.Sprint(n))
	}
	sess.resetTerminalError(first)
	if !sess.terminalResponses.incomplete || len(sess.terminalResponses.entries) != 4096 {
		t.Fatal("same physical connection lost history")
	}
	sess.conn = second
	sess.resetTerminalError(second)
	if sess.terminalResponses.incomplete || len(sess.terminalResponses.entries) != 0 || !sess.terminalResponses.bounded {
		t.Fatal("new connection did not start a fresh bounded history")
	}
}

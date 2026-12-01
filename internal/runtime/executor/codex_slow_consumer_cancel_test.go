package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// This pauses consumption at the executor's real output boundary. A published
// terminal usage record proves the terminal event has been parsed, while the
// full output channel proves it cannot be delivered. Cancellation must release
// the producer and upstream without first making room in that channel.
func TestCodexSlowConsumerCancellation(t *testing.T) {
	for _, transport := range []string{"http-sse", "websocket-stream", "duplex"} {
		for _, mode := range []string{"off", "device", "session", "full"} {
			t.Run(transport+"/"+mode, func(t *testing.T) {
				const created = `{"type":"response.created","response":{"id":"resp_slow","output":[]}}`
				const delta = `{"type":"response.output_text.delta","item_id":"msg_slow","output_index":0,"content_index":0,"delta":"ready"}`
				const completed = `{"type":"response.completed","response":{"id":"resp_slow","status":"completed","output":[{"type":"message","id":"msg_slow","role":"assistant","content":[{"type":"output_text","text":"ready"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
				var requests, creates atomic.Int32
				captured := make(chan fingerprintHTTPCapture, 1)
				allowTerminal := make(chan struct{})
				serverDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if requests.Add(1) != 1 {
						t.Error("unexpected second upstream request")
						http.Error(w, "unexpected replay", http.StatusConflict)
						return
					}
					defer close(serverDone)
					var body []byte
					var write func(string) error
					var waitClosed func()
					if transport == "http-sse" {
						var err error
						body, err = io.ReadAll(r.Body)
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
						creates.Add(1)
						w.Header().Set("Content-Type", "text/event-stream")
						write = func(event string) error {
							_, err := fmt.Fprintf(w, "data: %s\n\n", event)
							w.(http.Flusher).Flush()
							return err
						}
						waitClosed = func() { <-r.Context().Done() }
					} else {
						conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if err != nil {
							t.Error(err)
							return
						}
						defer conn.Close()
						_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
						_, body, err = conn.ReadMessage()
						if err != nil {
							t.Error(err)
							return
						}
						creates.Add(1)
						write = func(event string) error { return conn.WriteMessage(websocket.TextMessage, []byte(event)) }
						waitClosed = func() {
							for {
								_, next, err := conn.ReadMessage()
								if err != nil {
									return
								}
								if ojson.GetBytes(next, "type").String() == "response.create" {
									creates.Add(1)
								}
							}
						}
					}
					captured <- fingerprintHTTPCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
					if err := write(created); err != nil {
						t.Error(err)
						return
					}
					if transport != "duplex" {
						if err := write(delta); err != nil {
							t.Error(err)
							return
						}
					}
					select {
					case <-allowTerminal:
					case <-r.Context().Done():
						return
					}
					if err := write(completed); err != nil {
						t.Error(err)
						return
					}
					waitClosed()
				}))
				defer server.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ctx = coreusage.WithRequestedModelAlias(ctx, t.Name())
				capture := &codexResponseModelUsageCapture{alias: t.Name(), records: make(chan coreusage.Record, 2)}
				coreusage.RegisterNamedPlugin(t.Name(), capture)
				t.Cleanup(func() { coreusage.RegisterNamedPlugin(t.Name(), codexResponseModelNoopUsagePlugin{}) })
				auth := codexOAuthTestAuth(server.URL)
				auth.ID = t.Name() + ".json"
				auth.Metadata["chatgpt_user_id"] = "slow-consumer-member"
				auth.Metadata["plan_type"] = "team"
				raw, err := json.Marshal(auth.Metadata)
				if err != nil {
					t.Fatal(err)
				}
				auth.BindFileSnapshot(auth.ID, raw)
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, StreamBootstrapBuffering: true, ResponseSteering: transport == "duplex"}}
				opts := core.Options{SourceFormat: translator.FromString("codex"), Metadata: map[string]any{core.CallerScopeMetadataKey: "verified-slow-consumer"}}
				req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":"hello","client_metadata":{"session_id":"original-root","thread_id":"original-thread","x-codex-turn-metadata":"{\"session_id\":\"original-root\",\"thread_id\":\"original-thread\"}"}}`)}
				var ws *CodexWebsocketsExecutor
				var result *core.StreamResult
				terminalPending := make(chan struct{}, 1)
				if transport == "http-sse" {
					opts.SourceFormat = translator.FormatOpenAIResponse
					result, err = NewCodexExecutor(cfg).ExecuteStream(ctx, auth, req, opts)
				} else {
					ws = NewCodexWebsocketsExecutor(cfg)
					ws.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					if transport == "duplex" {
						ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), make(chan core.WebsocketInput))
						opts.Metadata[core.ExecutionSessionMetadataKey] = t.Name()
						ws.duplexStateObserver = func(event string, _ bool) {
							if event == "terminal_pending" {
								terminalPending <- struct{}{}
							}
						}
						defer ws.CloseExecutionSession(t.Name())
					}
					result, err = ws.ExecuteStream(ctx, auth, req, opts)
				}
				if err != nil {
					t.Fatal(err)
				}
				got := <-captured
				installation := got.headers.Get("X-Codex-Installation-Id")
				if mode == "off" {
					if installation != "" {
						t.Fatalf("off installed an identity: %q", installation)
					}
				} else if _, err := uuid.Parse(installation); err != nil {
					t.Fatalf("%s did not converge the installation: %q", mode, installation)
				}
				if mode == "session" || mode == "full" {
					turn := ojson.Parse(ojson.GetBytes(got.body, "client_metadata.x-codex-turn-metadata").String())
					session, thread := turn.Get("session_id").String(), turn.Get("thread_id").String()
					_, sessionErr := uuid.Parse(session)
					_, threadErr := uuid.Parse(thread)
					if sessionErr != nil || threadErr != nil || (mode == "full") != (session == thread) {
						t.Fatalf("%s did not converge session/thread: %s", mode, got.body)
					}
				}
				if transport == "duplex" || transport == "http-sse" {
					// Native HTTP preserves the separator after the bootstrap delta.
					// Receiving the first event leaves room for that separator, then
					// the terminal event encounters the full output queue.
					select {
					case chunk := <-result.Chunks:
						payload := chunk.Payload
						if transport == "http-sse" {
							payload = bytes.TrimSpace(bytes.TrimPrefix(payload, []byte("data:")))
						}
						if chunk.Err != nil || ojson.GetBytes(payload, "type").String() != "response.created" {
							t.Fatalf("initial event: %+v", chunk)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				close(allowTerminal)
				if transport == "duplex" {
					select {
					case <-terminalPending:
					case <-ctx.Done():
						t.Fatal("terminal event never reached the output boundary")
					}
				} else {
					capture.await(t)
				}
				if len(result.Chunks) != cap(result.Chunks) {
					t.Fatalf("consumer was not paused with a full buffer: len=%d cap=%d", len(result.Chunks), cap(result.Chunks))
				}
				select {
				case <-serverDone:
					t.Fatal("upstream closed before cancellation released the blocked producer")
				default:
				}
				cancel()
				// Do not consume anything until the upstream has closed. Draining
				// first would hide an output send which ignores cancellation.
				select {
				case <-serverDone:
				case <-time.After(3 * time.Second):
					t.Fatal("cancellation did not close upstream while output remained blocked")
				}
				drainDone := make(chan struct{})
				go func() {
					for range result.Chunks {
					}
					close(drainDone)
				}()
				select {
				case <-drainDone:
				case <-time.After(3 * time.Second):
					t.Fatal("output producer did not exit after cancellation")
				}
				if requests.Load() != 1 || creates.Load() != 1 {
					t.Fatalf("unexpected replay: connections=%d creates=%d", requests.Load(), creates.Load())
				}
				if ws != nil {
					ws.store.mu.Lock()
					defer ws.store.mu.Unlock()
					if len(ws.store.ephemeralDevices) != 0 {
						t.Fatal("ephemeral credential ownership survived cancellation")
					}
					for _, sess := range ws.store.sessions {
						if !sess.reqMu.TryLock() {
							t.Fatal("execution lock survived cancellation")
						}
						sess.reqMu.Unlock()
						sess.activeMu.Lock()
						active := sess.activeConn != nil || sess.activeCh != nil || sess.activeCancel != nil
						sess.activeMu.Unlock()
						sess.connMu.Lock()
						connected := sess.conn != nil
						sess.connMu.Unlock()
						if active || connected {
							t.Fatalf("session survived cancellation: active=%t connected=%t", active, connected)
						}
					}
				}
			})
		}
	}
}

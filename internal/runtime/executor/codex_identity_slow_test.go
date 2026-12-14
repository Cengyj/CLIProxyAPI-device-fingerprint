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
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexIdentityPausedReader(t *testing.T) {
	const events = 64
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, cancelled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cancel=%t", mode, cancelled), func(t *testing.T) {
				burst := make(chan struct{})
				finished := make(chan struct{})
				var submitted atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if submitted.Add(1) != 1 {
						t.Error("unexpected replay")
						w.WriteHeader(http.StatusConflict)
						return
					}
					defer close(finished)
					socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer func() {
						if errClose := socket.Close(); errClose != nil {
							t.Log(errClose)
						}
					}()
					if _, _, errRead := socket.ReadMessage(); errRead != nil {
						t.Error(errRead)
						return
					}
					want := ""
					if mode == "device" {
						want = "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"
					}
					if r.Header.Get("X-Codex-Installation-Id") != want {
						t.Error("incorrect installation")
					}
					write := func(msg string) {
						if errWrite := socket.WriteMessage(websocket.TextMessage, []byte(msg)); errWrite != nil {
							t.Error(errWrite)
						}
					}
					write(`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`)
					for i := range events {
						write(fmt.Sprintf(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"one","delta":"%d"}`, i))
					}
					write(identityDone)
					close(burst)
					_, _, _ = socket.ReadMessage()
				}))
				defer up.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				a, req, opts := codexIdentityFixture(up.URL)
				opts.Stream = true
				opts.Metadata = map[string]any{coreexecutor.CallerScopeMetadataKey: "reader", coreexecutor.ExecutionSessionMetadataKey: t.Name()}
				cfg := identityConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				e := NewCodexWebsocketsExecutor(cfg)
				defer e.CloseExecutionSession(t.Name())
				stream, err := e.ExecuteStream(ctx, a, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-burst:
				case <-finished:
					t.Fatal("reader stopped before the burst")
				}
				if cancelled {
					cancel()
				}
				var deltas, completed int
				for chunk := range stream.Chunks {
					if chunk.Err != nil && !cancelled {
						t.Fatal(chunk.Err)
					}
					for _, line := range bytes.Split(chunk.Payload, []byte("\n")) {
						frame := ojson.ParseBytes(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))))
						switch frame.Get("type").String() {
						case "response.output_text.delta":
							if completed != 0 || frame.Get("delta").String() != fmt.Sprint(deltas) {
								t.Fatal("unordered output")
							}
							deltas++
						case "response.completed":
							completed++
						}
					}
				}
				e.CloseExecutionSession(t.Name())
				<-finished
				if submitted.Load() != 1 || !cancelled && (deltas != events || completed != 1) {
					t.Fatalf("submits=%d deltas=%d completions=%d", submitted.Load(), deltas, completed)
				}
			})
		}
	}
}

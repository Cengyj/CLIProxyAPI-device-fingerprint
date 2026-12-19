package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexHeaderCacheConcurrentTransports(t *testing.T) {
	identities := []struct{ caller, header, id, parent, agent string }{
		{"A", "X-Session-ID", "S1", "", ""},
		{"B", "X-Session-ID", "S1", "", ""},
		{"A", "X-Session-ID", "S2", "", ""},
		{"A", "X-Session-ID", "S1", "P1", "worker-a"},
		{"A", "X-Session-ID", "S1", "P1", "worker-b"},
		{"A", "X-Session-ID", "S1", "P2", "worker-a"},
		{"B", "X-Session-ID", "S1", "P1", "worker-a"},
		{"A", "X-Session-Affinity", "S1", "P1", "worker-a"},
	}
	const modes = 4 // HTTP and WebSocket, each with and without streaming.
	total := len(identities) * modes
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type capture struct{ turn, key string }
	arrivals := make(chan capture, total)
	release := make(chan struct{})
	respond := func(body []byte, h http.Header) []string {
		turn := ojson.GetBytesNoCopy(body, "input.0.content.0.text").String()
		key := ojson.GetBytesNoCopy(body, "prompt_cache_key").Str
		if err := uuid.Validate(key); err != nil {
			t.Errorf("%s: invalid cache UUID: %v", turn, err)
		}
		if strings.EqualFold(h.Get("Upgrade"), "websocket") {
			if h.Get("session_id") != key || h.Get("Conversation_id") != key || ojson.GetBytesNoCopy(body, "type").Str != "response.create" {
				t.Errorf("%s: WebSocket handshake and create frame disagree", turn)
			}
		} else if h.Get("Session-Id") != key {
			t.Errorf("%s: HTTP session header and body disagree", turn)
		}
		// Hold every upstream response until all requests are in flight together.
		select {
		case arrivals <- capture{turn, key}:
		case <-ctx.Done():
			return nil
		}
		select {
		case <-release:
			return standardCodexWSFrames(turn)
		case <-ctx.Done():
			return nil
		}
	}
	server, wsHits, httpHits := newMockCodexHTTPToWSServer(t, respond, 0, func(w http.ResponseWriter, r *http.Request) {
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Error(errRead)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range respond(body, r.Header) {
			if _, errWrite := fmt.Fprintf(w, "data: %s\n\n", frame); errWrite != nil {
				t.Error(errWrite)
				return
			}
		}
	})
	exec := NewCodexAutoExecutor(&config.Config{})
	results := make(chan error, total)
	pending := make(map[string]int, total)
	for i, identity := range identities {
		// The four transports deliberately share read-only caller metadata and headers.
		headers := http.Header{}
		headers.Set(identity.header, identity.id)
		if identity.parent != "" {
			headers.Set("X-Parent-Session-ID", identity.parent)
			headers.Set("X-Agent-Id", identity.agent)
		}
		meta := map[string]any{cliproxyexecutor.CallerScopeMetadataKey: session.CallerScope(identity.caller)}
		for mode := range modes {
			turn := fmt.Sprintf("request-%d-%d", i, mode)
			pending[turn] = i
			doc := ojson.NewDocString(`{"model":"gpt-6.3-astra"}`)
			if errSet := doc.Set("input", turn); errSet != nil {
				t.Fatal(errSet)
			}
			req := cliproxyexecutor.Request{Model: "gpt-6.3-astra", Payload: doc.Bytes()}
			opts := cliproxyexecutor.Options{
				SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: req.Payload,
				Headers: headers, Metadata: meta, Stream: mode%2 == 1,
			}
			go func() {
				auth := codexOAuthTestAuth(server.URL)
				auth.ProxyURL = "direct"
				if mode >= 2 {
					auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "true"
				}
				var output string
				var err error
				if opts.Stream {
					var stream *cliproxyexecutor.StreamResult
					stream, err = exec.ExecuteStream(ctx, auth, req, opts)
					if err == nil {
						output, err = drainChunks(stream)
					}
				} else {
					var resp cliproxyexecutor.Response
					resp, err = exec.Execute(ctx, auth, req, opts)
					output = string(resp.Payload)
				}
				if err == nil && (!strings.Contains(output, turn) || (opts.Stream && !strings.Contains(output, "response.completed"))) {
					err = fmt.Errorf("%s: missing or misdirected response: %s", turn, output)
				}
				results <- err
			}()
		}
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	keys := make(map[int]string)
	owners := make(map[string]int)
	for len(pending) > 0 {
		select {
		case got := <-arrivals:
			id, ok := pending[got.turn]
			if !ok {
				t.Fatalf("unexpected or duplicate turn %q", got.turn)
			}
			delete(pending, got.turn)
			if key, seen := keys[id]; seen && key != got.key {
				t.Errorf("identity %d changed keys across transports", id)
			}
			if owner, seen := owners[got.key]; seen && owner != id {
				t.Errorf("identities %d and %d shared a key", owner, id)
			}
			keys[id], owners[got.key] = got.key, id
		case err := <-results:
			t.Fatalf("request ended before all transports overlapped: %v", err)
		case <-deadline.C:
			t.Fatalf("missing upstream requests: %v", pending)
		}
	}
	close(release)
	success := 0
	for range total {
		select {
		case err := <-results:
			if err != nil {
				t.Error(err)
			} else {
				success++
			}
		case <-deadline.C:
			t.Fatalf("only %d/%d requests completed successfully", success, total)
		}
	}
	if int(wsHits.Load()) != total/2 || int(httpHits.Load()) != total/2 {
		t.Errorf("unexpected request counts: WS=%d HTTP=%d", wsHits.Load(), httpHits.Load())
	}
	t.Logf("overlap=%d success=%d HTTP=%d WS=%d identities=%d unique_keys=%d collisions=%d", total, success, httpHits.Load(), wsHits.Load(), len(identities), len(owners), len(identities)-len(owners))
}

func TestCodexHeaderCacheCancellation(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		t.Run(transport, func(t *testing.T) {
			testCtx := t.Context()
			ctx, cancel := context.WithCancel(testCtx)
			defer cancel()
			disconnected := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body []byte
				var err error
				var conn *websocket.Conn
				if transport == "websocket" {
					upgrader := websocket.Upgrader{}
					conn, err = upgrader.Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					closePeer := func() {
						if errClose := conn.Close(); errClose != nil {
							t.Error(errClose)
						}
					}
					stop := context.AfterFunc(testCtx, closePeer)
					defer func() {
						if stop() {
							closePeer()
						}
					}()
					_, body, err = conn.ReadMessage()
				} else {
					body, err = io.ReadAll(r.Body)
				}
				if err != nil {
					t.Error(err)
					return
				}
				if key := ojson.GetBytesNoCopy(body, "prompt_cache_key").Str; key == "" || codexSessionHeaderValue(r.Header) != key {
					t.Error("missing cache binding before cancellation")
				}
				if conn != nil {
					if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(codexOutputDeltaEvent)); errWrite != nil {
						t.Error(errWrite)
						return
					}
					_, _, err = conn.ReadMessage()
					disconnected <- err
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if _, errWrite := fmt.Fprintf(w, "data: %s\n\n", codexOutputDeltaEvent); errWrite != nil {
					t.Error(errWrite)
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					disconnected <- r.Context().Err()
				case <-testCtx.Done():
				}
			}))
			t.Cleanup(server.Close)
			auth := codexOAuthTestAuth(server.URL)
			auth.ProxyURL = "direct"
			if transport == "websocket" {
				auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = "true"
			}
			req, opts := codexTestRequest()
			opts.Headers = http.Header{"X-Session-Id": {"cancel"}}
			opts.Metadata = map[string]any{cliproxyexecutor.CallerScopeMetadataKey: session.CallerScope("caller")}
			done := make(chan error, 1)
			go func() {
				stream, err := NewCodexAutoExecutor(&config.Config{}).ExecuteStream(ctx, auth, req, opts)
				if err == nil {
					for chunk := range stream.Chunks {
						if chunk.Err != nil && !errors.Is(chunk.Err, context.Canceled) {
							err = chunk.Err
						}
						if bytes.Contains(chunk.Payload, []byte("response.output_text.delta")) {
							cancel()
						}
					}
				}
				done <- err
			}()
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			select {
			case err := <-done:
				if err != nil || !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatalf("stream did not stop on cancellation after delta: %v, context=%v", err, ctx.Err())
				}
			case <-deadline.C:
				t.Fatal("stream outlived cancellation")
			}
			select {
			case err := <-disconnected:
				if err == nil || (transport == "http" && !errors.Is(err, context.Canceled)) {
					t.Fatalf("expected upstream disconnect, got %v", err)
				}
			case <-deadline.C:
				t.Fatal("upstream connection was not released")
			}
		})
	}
}

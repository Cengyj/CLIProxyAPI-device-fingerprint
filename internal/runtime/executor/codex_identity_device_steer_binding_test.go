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
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityDeviceSteerInterceptorConnectionBinding(t *testing.T) {
	for _, interceptor := range []string{"before_auth", "after_auth"} {
		for _, change := range []string{"unchanged", "session", "session_alias", "thread", "request", "no_metadata"} {
			t.Run(interceptor+"/"+change, func(t *testing.T) {
				headers := codexIdentityIntegrationHeaders()
				if change == "session_alias" {
					headers.Del("Session-Id")
					headers.Set("Session_id", codexIdentityOriginalUUID)
				}
				opts := core.Options{Headers: headers}
				intercept := func(_ context.Context, req core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
					if ojson.GetBytes(req.Body, "event_id").String() != "binding-steer" {
						return core.RequestAfterAuthInterceptResponse{}
					}
					key := map[string]string{"session": "Session-Id", "session_alias": "Session_id", "thread": "Thread-Id", "request": "X-Client-Request-Id"}[change]
					if key == "" {
						return core.RequestAfterAuthInterceptResponse{}
					}
					// Before-auth returns a complete view. Preserve the other
					// identity sources so this tests only the named change.
					updated := req.Headers.Clone()
					updated.Set(key, "019b2000-1234-7abc-8def-0123456789ac")
					return core.RequestAfterAuthInterceptResponse{Headers: updated}
				}
				if interceptor == "before_auth" {
					opts.RequestBeforeAuthInterceptor = intercept
				} else {
					opts.RequestAfterAuthInterceptor = intercept
				}
				steer := ojson.NewDoc(codexIdentityIntegrationPayload(t))
				if change == "no_metadata" {
					_ = steer.Delete("client_metadata")
				}
				_ = steer.Set("type", "response.steer")
				_ = steer.Set("event_id", "binding-steer")
				_ = steer.Set("previous_response_id", "binding-r1")
				wantReject := change == "session" || change == "session_alias" || change == "thread"
				testCodexIdentityDeviceSteerBinding(t, codexIdentityIntegrationPayload(t), steer.Bytes(), opts, wantReject)
			})
		}
	}
}

func TestCodexIdentityDeviceSteerFrameConnectionBinding(t *testing.T) {
	for _, initialMetadata := range []bool{true, false} {
		for _, change := range []string{"no_metadata", "same_session", "same_thread", "changed_session", "changed_thread", "request"} {
			t.Run(fmt.Sprintf("initial_metadata=%t/%s", initialMetadata, change), func(t *testing.T) {
				initial := ojson.NewDoc(codexIdentityIntegrationPayload(t))
				if !initialMetadata {
					_ = initial.Delete("client_metadata")
				}
				steer := ojson.NewDocString(`{"type":"response.steer","event_id":"binding-steer","previous_response_id":"binding-r1","input":"continue this response"}`)
				value := codexIdentityOriginalUUID
				if change == "changed_session" || change == "changed_thread" || change == "request" {
					value = "019b2000-1234-7abc-8def-0123456789ac"
				}
				switch change {
				case "same_session", "changed_session":
					_ = steer.Set("client_metadata.session_id", value)
				case "same_thread", "changed_thread":
					_ = steer.Set("client_metadata.thread_id", value)
				case "request":
					_ = steer.Set("client_metadata.x-client-request-id", value)
				}
				// Frame metadata is not a device handshake identity source.
				testCodexIdentityDeviceSteerBinding(t, initial.Bytes(), steer.Bytes(), core.Options{}, false)
			})
		}
	}
}

func TestCodexIdentityDeviceSuccessorFrameConnectionBinding(t *testing.T) {
	for _, initialMetadata := range []bool{true, false} {
		for _, change := range []string{"unchanged", "session", "thread", "request"} {
			t.Run(fmt.Sprintf("initial_metadata=%t/%s", initialMetadata, change), func(t *testing.T) {
				initial := ojson.NewDoc(codexIdentityIntegrationPayload(t))
				if !initialMetadata {
					_ = initial.Delete("client_metadata")
				}
				successor := ojson.NewDoc(initial.Bytes())
				_ = successor.Set("type", "response.create")
				_ = successor.Set("event_id", "binding-successor")
				_ = successor.Set("previous_response_id", "binding-r1")
				field := map[string]string{"session": "session_id", "thread": "thread_id", "request": "x-client-request-id"}[change]
				if field != "" {
					_ = successor.Set("client_metadata."+field, "019b2000-1234-7abc-8def-0123456789ac")
				}
				testCodexIdentityDeviceSteerBinding(t, initial.Bytes(), successor.Bytes(), core.Options{}, false)
			})
		}
	}
}

func testCodexIdentityDeviceSteerBinding(t *testing.T, initial, next []byte, opts core.Options, wantReject bool) {
	t.Helper()
	var frames, handshakes atomic.Int32
	captures := make(chan codexIdentityIntegrationCapture, 2)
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
				t.Logf("close steer binding fixture: %v", errClose)
			}
		}()
		handshakes.Add(1)
		for {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			frame := frames.Add(1)
			captures <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone(), path: r.URL.Path}
			if ojson.GetBytes(body, "type").String() == "response.steer" {
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.failed","steer":{"id":"binding-steer","previous_response_id":"binding-r1"}}`)); errWrite != nil {
					return
				}
				continue
			}
			for _, kind := range []string{"response.created", "response.completed"} {
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"binding-r%d","status":"completed","output":[]}}`, kind, frame))); errWrite != nil {
					return
				}
			}
		}
	}))
	defer server.Close()
	cfg := codexIdentityIntegrationConfig()
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	cfg.Codex.ResponseSteering = true
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexIdentityIntegrationAuth(server.URL)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := make(chan core.WebsocketInput)
	ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
	opts.SourceFormat = sdktranslator.FormatOpenAIResponse
	opts.ResponseFormat = sdktranslator.FormatOpenAIResponse
	opts.Metadata = map[string]any{core.ExecutionSessionMetadataKey: t.Name()}
	result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: initial}, opts)
	if errExecute != nil {
		t.Fatal(errExecute)
	}
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
			break
		}
	}
	input <- core.WebsocketInput{Payload: next}
	var terminalErr error
	acknowledged := false
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			terminalErr = chunk.Err
		}
		switch ojson.GetBytes(chunk.Payload, "type").String() {
		case "error":
			terminalErr = fmt.Errorf("unexpected local frame rejection: %s", chunk.Payload)
			cancel()
		case "response.steer.failed":
			acknowledged = true
			cancel()
		case "response.completed":
			if ojson.GetBytes(chunk.Payload, "response.id").String() == "binding-r2" {
				acknowledged = true
				cancel()
			}
		}
	}
	<-serverDone
	wantFrames := int32(2)
	if wantReject {
		wantFrames = 1
		if !core.IsUpstreamWebsocketReplayRequired(terminalErr) || acknowledged {
			t.Errorf("changed connection identity reached existing socket: error=%v acknowledged=%t; want replay-required before next frame send", terminalErr, acknowledged)
		}
	} else if terminalErr != nil || !acknowledged {
		t.Errorf("unchanged binding: error=%v acknowledged=%t", terminalErr, acknowledged)
	}
	if handshakes.Load() != 1 || frames.Load() != wantFrames {
		t.Errorf("handshakes=%d frames=%d, want 1/%d", handshakes.Load(), frames.Load(), wantFrames)
	}
	close(captures)
	frameIndex := 0
	for captured := range captures {
		original := initial
		if frameIndex > 0 {
			original = next
		}
		assertCodexDeviceFixtureMetadata(t, original, captured.body)
		t.Logf("type=%s handshake_session=%q handshake_session_alias=%q handshake_thread=%q frame_session=%q frame_thread=%q frame_request=%q", ojson.GetBytes(captured.body, "type").String(), captured.headers.Get("Session-Id"), captured.headers.Get("Session_id"), captured.headers.Get("Thread-Id"), ojson.GetBytes(captured.body, "client_metadata.session_id").String(), ojson.GetBytes(captured.body, "client_metadata.thread_id").String(), ojson.GetBytes(captured.body, "client_metadata.x-client-request-id").String())
		frameIndex++
	}
}

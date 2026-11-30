package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestCodexDuplexControlsUseTargetResponse(t *testing.T) {
	wire := make(chan []byte, 10)
	var connections atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		connections.Add(1)
		for {
			_, body, err := conn.ReadMessage()
			if err != nil {
				return
			}
			wire <- body
			send := func(kind, id string) {
				if err := conn.WriteJSON(map[string]any{"type": kind, "response": map[string]any{"id": id, "status": "completed", "output": []any{}}}); err != nil {
					t.Error(err)
				}
			}
			switch ojson.GetBytes(body, "type").Str {
			case "response.create":
				id := ojson.GetBytes(body, "event_id").Str
				send("response.created", id)
				if id == "first" || id == "warm" {
					send("response.completed", id)
				}
			case "response.steer":
				_ = conn.WriteJSON(map[string]any{"type": "response.steer.failed", "steer": map[string]any{"previous_response_id": ojson.GetBytes(body, "previous_response_id").Str}})
			case "response.interrupt":
				send("response.completed", ojson.GetBytes(body, "response_id").Str)
			}
		}
	}))
	defer peer.Close()
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session", ResponseSteering: true}}
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"event_id": "retarget"}}}}, Params: map[string]any{"previous_response_id": "first"}}}
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexDeviceWSAuth(peer.URL)
	auth.Metadata["chatgpt_user_id"] = "member"
	auth.Metadata["plan_type"] = "team"
	// Both roots can use the same final handshake, while each create still
	// carries its own thread and window in the business frame.
	auth.Attributes["header:Thread-Id"] = "fixed-handshake-thread"
	auth.Attributes["header:X-Codex-Window-Id"] = "fixed-handshake-window"
	ctx, cancel := context.WithTimeout(usage.WithAPIKey(t.Context(), "fixture-caller"), 10*time.Second)
	defer cancel()
	input := make(chan core.WebsocketInput, 1)
	ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
	opts := managedInstructionsOptions(t)
	opts.Metadata[core.CallerScopeMetadataKey] = session.CallerScope("fixture-caller")
	create := func(id string) []byte {
		return []byte(fmt.Sprintf(`{"type":"response.create","event_id":%q,"input":[],"client_metadata":{"session_id":%q}}`, id, id))
	}
	// The first duplex create itself can reuse a connection established by
	// a preceding synchronous turn under the same effective header rules.
	if err := runCodexDeviceWSTurn(t, exec, ctx, auth, opts, string(create("warm")), false); err != nil {
		t.Fatal(err)
	}
	warm := <-wire
	result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: create("first")}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range result.Chunks {
		}
	}()
	await := func(kind string) {
		t.Helper()
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
			if ojson.GetBytes(chunk.Payload, "type").Str == kind {
				if kind == "error" && ojson.GetBytes(chunk.Payload, "error.code").Str != "previous_response_not_found" {
					t.Fatalf("wrong rejection: %s", chunk.Payload)
				}
				return
			}
		}
		t.Fatalf("stream ended before %s", kind)
	}
	await("response.completed")
	first := <-wire
	input <- core.WebsocketInput{Payload: create("second")}
	await("response.created")
	second := <-wire
	thread := func(raw []byte) string { return ojson.GetBytes(raw, "client_metadata.thread_id").Str }
	if connections.Load() != 1 || thread(first) == "" || thread(second) == "" || thread(first) == thread(second) || thread(first) == thread(warm) {
		t.Fatalf("wrong same-socket roots: %s %s", first, second)
	}
	control := func(kind, attr, id string) []byte {
		return []byte(fmt.Sprintf(`{"type":%q,"%s":%q,"input":[],"event_id":"control","client_metadata":{"thread_id":"local","x-codex-window-id":"local:0","x-codex-turn-metadata":"{\"thread_id\":\"local\",\"turn_id\":\"client-control\",\"turn_started_at_unix_ms\":123}"},"extension":9007199254740993}`, kind, attr, id))
	}
	check := func(kind, id, wantThread string) {
		t.Helper()
		got := <-wire
		meta := ojson.GetBytes(got, "client_metadata")
		nested := ojson.Parse(meta.Get("x-codex-turn-metadata").Str)
		if thread(got) != wantThread || meta.Get("x-codex-window-id").Str != wantThread+":0" || nested.Get("thread_id").Str != wantThread ||
			nested.Get("turn_id").Str != "client-control" || nested.Get("turn_started_at_unix_ms").Raw != "123" || ojson.GetBytes(got, "extension").Raw != "9007199254740993" {
			t.Errorf("%s target %s wanted %s, got %s", kind, id, wantThread, got)
		}
	}
	// Target the newer response, then deliberately steer the older response.
	for _, frame := range []struct{ id, want string }{{"second", thread(second)}, {"first", thread(first)}} {
		input <- core.WebsocketInput{Payload: control("response.steer", "previous_response_id", frame.id)}
		await("response.steer.failed")
		check("steer", frame.id, frame.want)
	}
	// Missing wire parent preserves the protocol's implicit current response.
	implicit := ojson.NewDoc(control("response.steer", "previous_response_id", "second"))
	_ = implicit.Delete("previous_response_id")
	input <- core.WebsocketInput{Payload: implicit.Bytes()}
	await("response.steer.failed")
	check("implicit steer", "second", thread(second))

	for _, invalid := range []struct{ parent, event string }{{"foreign", "unknown"}, {"second", "retarget"}} {
		doc := ojson.NewDoc(control("response.steer", "previous_response_id", invalid.parent))
		_ = doc.Set("event_id", invalid.event)
		input <- core.WebsocketInput{Payload: doc.Bytes()}
		await("error")
		if len(wire) != 0 {
			t.Fatal("unowned or retargeted steer reached receiver")
		}
	}
	if err := exec.InterruptExecutionSession(ctx, t.Name(), control("response.interrupt", "response_id", "first")); err != nil {
		t.Fatal(err)
	}
	if err := exec.InterruptExecutionSession(ctx, t.Name(), control("response.interrupt", "response_id", "second")); err != nil {
		t.Fatal(err)
	}
	await("response.completed")
	check("interrupt", "second", thread(second))
	if len(wire) != 0 || connections.Load() != 1 {
		t.Fatal("late interrupt wrote a frame or control opened a socket")
	}
}

func TestCodexDuplexCreateUsesInterceptedParent(t *testing.T) {
	peer, wire, connections := newCodexDeviceWSServer(t)
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session", ResponseSteering: true}}
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"event_id": "switch-after-preparation"}}}}, Params: map[string]any{"previous_response_id": "r0"}}}
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexDeviceWSAuth(peer.URL)
	auth.Metadata["chatgpt_user_id"], auth.Metadata["plan_type"] = "member", "team"
	auth.Attributes["header:Thread-Id"], auth.Attributes["header:X-Codex-Window-Id"] = "stable-header", "stable-window"
	opts := managedInstructionsOptions(t)
	var rewritten atomic.Int32
	opts.RequestAfterAuthInterceptor = func(ctx context.Context, in core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
		if ojson.GetBytes(in.Body, "event_id").Str == "intercept" {
			doc := ojson.NewDoc(in.Body)
			_ = doc.Set("previous_response_id", "r1")
			rewritten.Add(1)
			return core.RequestAfterAuthInterceptResponse{Body: doc.Bytes()}
		}
		return core.RequestAfterAuthInterceptResponse{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	input := make(chan core.WebsocketInput, 1)
	ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
	defer cancel()
	result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[],"client_metadata":{"session_id":"first"}}`)}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range result.Chunks {
		}
	}()
	wait := func(want string) {
		t.Helper()
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
			kind := ojson.GetBytes(chunk.Payload, "type").Str
			if kind == "response.completed" || kind == "error" {
				if kind != want {
					t.Fatalf("want %s, got %s", want, chunk.Payload)
				}
				return
			}
		}
		t.Fatalf("stream closed before %s", want)
	}
	wait("response.completed")
	first := (<-wire).body
	input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","input":[],"client_metadata":{"session_id":"second"}}`)}
	wait("response.completed")
	second := (<-wire).body
	input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","previous_response_id":"r0","event_id":"intercept","input":[]}`)}
	wait("response.completed")
	reparented := (<-wire).body
	thread := func(b []byte) string { return ojson.GetBytes(b, "client_metadata.thread_id").Str }
	if connections.Load() != 1 || rewritten.Load() != 1 || thread(first) == thread(second) || thread(reparented) != thread(second) || ojson.GetBytes(reparented, "previous_response_id").Str != "r1" {
		t.Errorf("interceptor calls=%d handshakes=%d first=%s second=%s sent=%s", rewritten.Load(), connections.Load(), thread(first), thread(second), reparented)
	}
	input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","previous_response_id":"r1","event_id":"switch-after-preparation","input":[]}`)}
	wait("error")
	if len(wire) != 0 {
		t.Fatal("final payload rule redirected a prepared business frame into the other root")
	}
}

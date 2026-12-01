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

func TestCodexDuplexDuplicateSteerReceiptCannotPinCompletedParent(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		for _, afterComplete := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/after_complete=%t", mode, afterComplete), func(t *testing.T) {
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
					read := func() bool {
						_, _, err := conn.ReadMessage()
						if err == nil {
							frames.Add(1)
						}
						return err == nil
					}
					write := func(s string) { _ = conn.WriteMessage(websocket.TextMessage, []byte(s)) }
					if !read() {
						return
					}
					write(`{"type":"response.created","response":{"id":"r1"}}`)
					if !read() {
						return
					}
					const receipt = `{"type":"response.steer.accepted","steer":{"id":"s1","previous_response_id":"r1"},"extension":9007199254740993}`
					write(receipt)
					write(`{"type":"response.completed","response":{"id":"r1","output":[]}}`)
					write(`{"type":"response.created","response":{"id":"r2"}}`)
					if !afterComplete {
						write(receipt)
					}
					write(`{"type":"response.completed","response":{"id":"r2","output":[]}}`)
					if afterComplete {
						write(receipt)
					}
					if !read() {
						return
					}
					write(`{"type":"response.created","response":{"id":"r3"}}`)
					write(`{"type":"response.completed","response":{"id":"r3","output":[]}}`)
					_, _, _ = conn.ReadMessage()
				}))
				defer peer.Close()
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}})
				exec.store = &codexWebsocketSessionStore{}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexDeviceWSAuth(peer.URL)
				auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				input := make(chan core.WebsocketInput, 1)
				ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
				result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"first","client_metadata":{"session_id":"root"}}`)}, managedInstructionsOptions(t))
				if err != nil {
					t.Fatal(err)
				}
				accepted, secondCompleted, sentNext, complete := 0, false, false, false
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Error(chunk.Err)
						break
					}
					event := ojson.GetBytes(chunk.Payload, "type").Str
					id := ojson.GetBytes(chunk.Payload, "response.id").Str
					if event == "response.created" && id == "r1" {
						input <- core.WebsocketInput{Payload: []byte(`{"type":"response.steer","previous_response_id":"r1","input":"steer"}`)}
					}
					if event == "response.steer.accepted" {
						accepted++
						if ojson.GetBytes(chunk.Payload, "extension").Raw != "9007199254740993" {
							t.Error("receipt extension changed")
						}
					}
					if event == "response.completed" && id == "r2" {
						secondCompleted = true
					}
					if accepted == 2 && secondCompleted && !sentNext {
						sentNext = true
						input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","previous_response_id":"r2","input":"next"}`)}
					}
					if event == "response.completed" && id == "r3" {
						complete = true
						cancel()
					}
				}
				cancel()
				for range result.Chunks {
				}
				select {
				case <-peerDone:
				case <-time.After(3 * time.Second):
					t.Fatal("peer survived cancellation")
				}
				if !complete || frames.Load() != 3 || accepted != 2 {
					t.Fatalf("duplicate receipt blocked continuation: complete=%t frames=%d accepted=%d", complete, frames.Load(), accepted)
				}
			})
		}
	}
}

// An upstream may accept steering while waiting for tool input. A resource
// limit must reject only the new submission, leaving room for that input and
// for the original operations to complete. It must not block the writer.
func TestCodexDuplexOutstandingSteerLimitPreservesContinuation(t *testing.T) {
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			var steers, creates, interrupts atomic.Int32
			peerDone := make(chan struct{})
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(peerDone)
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				write := func(s string) { _ = conn.WriteMessage(websocket.TextMessage, []byte(s)) }
				for {
					_, raw, err := conn.ReadMessage()
					if err != nil {
						return
					}
					switch ojson.GetBytes(raw, "type").Str {
					case "response.create":
						n := creates.Add(1)
						id := fmt.Sprintf("r%d", n)
						write(fmt.Sprintf(`{"type":"response.created","response":{"id":%q}}`, id))
						if n == 1 {
							write(`{"type":"response.completed","response":{"id":"r1","output":[{"type":"function_call","call_id":"tool-1","name":"lookup","arguments":"{}"}]}}`)
						} else if ojson.GetBytes(raw, "input.0.call_id").Str != "tool-1" {
							t.Error("tool continuation changed")
						}
					case "response.interrupt":
						interrupts.Add(1)
						if ojson.GetBytes(raw, "response_id").Str != "r2" {
							t.Error("interrupt targeted another response")
						}
						write(`{"type":"response.completed","response":{"id":"r2","output":[]}}`)
					case "response.steer":
						n := steers.Add(1)
						if n == 65 && mode != "off" {
							if ojson.GetBytes(raw, "event_id").Str != "after-release" {
								t.Error("65th outstanding steer reached upstream")
							}
							write(`{"type":"response.steer.accepted","steer":{"id":"released","previous_response_id":"r2"}}`)
							continue
						}
						write(fmt.Sprintf(`{"type":"response.steer.accepted","steer":{"id":"s%d","previous_response_id":"r1"}}`, n))
						write(fmt.Sprintf(`{"type":"response.steer.pending","steer":{"id":"s%d","previous_response_id":"r1"},"reason":"waiting_for_required_input","required_input":[{"type":"function_call_output","call_id":"tool-1"}]}`, n))
					}
				}
			}))
			defer peer.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			auth := codexDeviceWSAuth(peer.URL)
			auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
			ctx, cancel := context.WithTimeout(usage.WithAPIKey(t.Context(), "steer-limit-caller"), 3*time.Second)
			defer cancel()
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			opts := managedInstructionsOptions(t)
			opts.Metadata[core.CallerScopeMetadataKey] = session.CallerScope("steer-limit-caller")
			result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"first","client_metadata":{"session_id":"root"}}`)}, opts)
			if err != nil {
				t.Fatal(err)
			}
			sent, rejected, resumed, released := 0, false, false, false
			sendSteer := func(event string) {
				input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":"response.steer","previous_response_id":"r1","event_id":%q,"input":"steer"}`, event))}
			}
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					t.Error(chunk.Err)
					break
				}
				event, id := ojson.GetBytes(chunk.Payload, "type").Str, ojson.GetBytes(chunk.Payload, "response.id").Str
				if event == "response.completed" && id == "r1" {
					sent++
					sendSteer("pending-1")
				}
				if event == "response.steer.pending" {
					if sent < 65 {
						sent++
						sendSteer(fmt.Sprintf("pending-%d", sent))
					} else if mode == "off" {
						cancel()
					}
				}
				if event == "error" {
					if ojson.GetBytes(chunk.Payload, "error.code").Str != "too_many_pending_steers" || ojson.GetBytes(chunk.Payload, "error.event_id").Str != "pending-65" {
						t.Fatalf("uncorrelated resource error: %s", chunk.Payload)
					}
					rejected = true
					input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","previous_response_id":"r1","input":[{"type":"function_call_output","call_id":"tool-1","output":"verified"}]}`)}
				}
				if event == "response.created" && id == "r2" {
					if err := exec.InterruptExecutionSession(ctx, t.Name(), []byte(`{"type":"response.interrupt","response_id":"r2"}`)); err != nil {
						t.Fatal(err)
					}
				}
				if event == "response.completed" && id == "r2" {
					resumed = true
					input <- core.WebsocketInput{Payload: []byte(`{"type":"response.steer","previous_response_id":"r2","event_id":"after-release","input":"new steer"}`)}
				}
				if event == "response.steer.accepted" && ojson.GetBytes(chunk.Payload, "steer.id").Str == "released" {
					released = true
					cancel()
				}
			}
			cancel()
			for range result.Chunks {
			}
			select {
			case <-peerDone:
			case <-time.After(3 * time.Second):
				t.Fatal("peer survived cancellation")
			}
			if mode == "off" {
				if rejected || steers.Load() != 65 {
					t.Fatalf("off contract changed: rejected=%t steers=%d", rejected, steers.Load())
				}
				return
			}
			if !rejected || !resumed || !released || steers.Load() != 65 || creates.Load() != 2 || interrupts.Load() != 1 {
				t.Fatalf("limit failed: rejected=%t resumed=%t released=%t steers=%d creates=%d", rejected, resumed, released, steers.Load(), creates.Load())
			}
		})
	}
}

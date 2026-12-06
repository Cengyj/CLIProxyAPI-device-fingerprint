package executor

import (
	"bytes"
	"context"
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
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityIsolationOriginalSessionTurnBoundary(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		for _, frameType := range []string{"response.create", "response.steer"} {
			for _, change := range []string{"same", "other_session", "missing_session", "uuid_alias", "thread_only"} {
				t.Run(string(mode)+"/"+frameType+"/"+change, func(t *testing.T) {
					var frames, handshakes atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if errUpgrade != nil {
							t.Error(errUpgrade)
							return
						}
						defer func() {
							if errClose := conn.Close(); errClose != nil {
								t.Logf("close original-session receiver: %v", errClose)
							}
						}()
						handshakes.Add(1)
						for {
							_, body, errRead := conn.ReadMessage()
							if errRead != nil {
								return
							}
							frames.Add(1)
							if ojson.GetBytes(body, "type").String() == "response.steer" {
								if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.failed","steer":{"id":"boundary-steer","previous_response_id":"boundary-r1"}}`)); errWrite != nil {
									return
								}
								continue
							}
							for _, kind := range []string{"response.created", "response.completed"} {
								if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"boundary-r1","status":"completed","output":[]}}`, kind))); errWrite != nil {
									return
								}
							}
						}
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode, cfg.Codex.ResponseSteering = mode, true
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := codexIdentityIntegrationAuth(server.URL)
					ctx, cancel := context.WithCancel(core.WithDownstreamWebsocket(t.Context()))
					defer cancel()
					input := make(chan core.WebsocketInput, 1)
					ctx = core.WithWebsocketInput(ctx, input)
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {codexIdentityOriginalUUID}}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					opts.RequestBeforeAuthInterceptor = func(_ context.Context, request core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
						if ojson.GetBytes(request.Body, "event_id").String() != "boundary-next" {
							return core.RequestAfterAuthInterceptResponse{}
						}
						// The before-auth hook returns the complete header view.
						response := core.RequestAfterAuthInterceptResponse{Headers: request.Headers.Clone()}
						switch change {
						case "other_session":
							response.Headers.Set("Session-Id", "another-original-session")
						case "missing_session":
							response.Headers.Del("Session-Id")
						case "uuid_alias":
							response.Headers.Set("Session-Id", "URN:UUID:"+strings.ToUpper(codexIdentityOriginalUUID))
						case "thread_only":
							response.Headers.Set("Thread-Id", "another-client-thread")
						}
						return response
					}
					result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[],"event_id":"boundary-first"}`)}, opts)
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
					input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":%q,"event_id":"boundary-next","previous_response_id":"boundary-r1","input":[]}`, frameType))}
					var terminalErr error
					acknowledged := false
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							terminalErr = chunk.Err
						}
						switch ojson.GetBytes(chunk.Payload, "type").String() {
						case "response.completed", "response.steer.failed":
							acknowledged = true
							cancel()
						case "error":
							terminalErr = fmt.Errorf("unexpected local frame error: %s", chunk.Payload)
							cancel()
						}
					}
					// Raw UUID spelling and added thread sources change the actual
					// 0.7.0 handshake projection and require a fresh connection.
					changed := change != "same"
					wantFrames := int32(2)
					if changed {
						wantFrames = 1
						if !core.IsUpstreamWebsocketReplayRequired(terminalErr) || acknowledged {
							t.Errorf("original session changed across live turn: error=%v acknowledged=%t", terminalErr, acknowledged)
						}
					} else if terminalErr != nil || !acknowledged {
						t.Errorf("unchanged original identity rejected: error=%v acknowledged=%t", terminalErr, acknowledged)
					}
					if frames.Load() != wantFrames || handshakes.Load() != 1 {
						t.Errorf("frames=%d handshakes=%d, want %d/1", frames.Load(), handshakes.Load(), wantFrames)
					}
					t.Logf("mode=%s type=%s change=%s model_frames=%d handshakes=%d replay_required=%t", mode, frameType, change, frames.Load(), handshakes.Load(), core.IsUpstreamWebsocketReplayRequired(terminalErr))
				})
			}
		}
	}
}

func TestCodexIdentityDeviceRootChildHistoryIsolation(t *testing.T) {
	for _, sameOriginal := range []bool{false, true} {
		t.Run(fmt.Sprintf("same_original_session=%t", sameOriginal), func(t *testing.T) { testCodexIdentityDeviceRootChildHistoryIsolation(t, sameOriginal) })
	}
}

func testCodexIdentityDeviceRootChildHistoryIsolation(t *testing.T, sameOriginal bool) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			receiver := newCodexIdentityInstructionReceiver(t)
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			auth := codexIdentityIntegrationAuth(receiver.server.URL)
			ctx := core.WithDownstreamWebsocket(t.Context())
			names := []string{"root", "child-A", "child-B"}
			baseline := func(lane int) string {
				if sameOriginal {
					return "SHARED_BASELINE"
				}
				return "PRIVATE_" + names[lane]
			}
			options := make([]core.Options, len(names))
			last := make([]codexIdentityInstructionFrame, len(names))
			for i, name := range names {
				key := t.Name() + "/" + name
				t.Cleanup(func() { exec.CloseExecutionSession(key) })
				originalSession := codexIdentityOriginalUUID
				if !sameOriginal {
					originalSession = key
				}
				options[i] = core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {originalSession}, "Thread-Id": {name}, "X-Codex-Installation-Id": {"client-installation"}}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: key, core.CallerScopeMetadataKey: "same-verified-caller"}}
			}
			payload := func(lane int, raw string) []byte {
				t.Helper()
				doc := ojson.NewDoc(codexIdentityInstructionPayload(t, raw))
				if errSet := doc.Set("client_metadata.session_id", options[lane].Headers.Get("Session-Id")); errSet != nil {
					t.Fatal(errSet)
				}
				if errSet := doc.Set("client_metadata.thread_id", names[lane]); errSet != nil {
					t.Fatal(errSet)
				}
				return doc.Bytes()
			}
			send := func(lane int, raw string) codexIdentityInstructionFrame {
				t.Helper()
				output := codexIdentityIntegrationRun(t, exec, ctx, auth, core.Request{Model: "gpt-5.4", Payload: payload(lane, raw)}, options[lane], stream)
				frame := <-receiver.frames
				checkCodexIdentityInstructionFrame(t, config.CodexConvergenceDevice, frame, payload(lane, raw))
				if !bytes.Contains(output, []byte(frame.responseID)) || !bytes.Contains(output, []byte("instructions-fixture-ok")) {
					t.Fatal("root/child did not return its own completed response")
				}
				for other, name := range names {
					if other != lane && bytes.Contains(frame.body, []byte("PRIVATE_"+name)) {
						t.Fatalf("%s received private instructions from %s", names[lane], name)
					}
				}
				return frame
			}
			for i, name := range names {
				last[i] = send(i, fmt.Sprintf(`{"type":"response.create","input":%q,"instructions":%q,"client_metadata":{"cpa_session_instructions":"start"}}`, "PRIVATE_"+name, baseline(i)))
				if ojson.GetBytes(last[i].body, "input.0.content.0.text").String() != baseline(i) {
					t.Fatal("initial instructions did not bind to the correct execution session")
				}
				if last[i].headers.Get("X-Codex-Installation-Id") != codexIdentityDeviceInstallation || i > 0 && last[i].connection == last[0].connection {
					t.Fatal("device native WS must share installation while retaining separate physical execution sessions")
				}
			}
			for _, lane := range []int{2, 0, 1} {
				previous, connection := last[lane].responseID, last[lane].connection
				last[lane] = send(lane, fmt.Sprintf(`{"type":"response.append","input":%q,"instructions":%q,"client_metadata":{"cpa_session_instructions":"reuse"}}`, "PRIVATE_"+names[lane], "PRIVATE_"+names[lane]))
				if ojson.GetBytes(last[lane].body, "previous_response_id").String() != previous || last[lane].connection != connection {
					t.Fatal("interleaved root/child continuation used another response or socket")
				}
			}
			reject := func(lane int, previous string) {
				t.Helper()
				beforeFrames, beforeHandshakes := receiver.modelFrames.Load(), receiver.handshakes.Load()
				req := core.Request{Model: "gpt-5.4", Payload: payload(lane, fmt.Sprintf(`{"type":"response.create","input":"unsafe delta","previous_response_id":%q}`, previous))}
				var errExecute error
				if stream {
					_, errExecute = exec.ExecuteStream(ctx, auth, req, options[lane])
				} else {
					_, errExecute = exec.Execute(ctx, auth, req, options[lane])
				}
				var turnErr *core.UpstreamWebsocketTurnError
				if !errors.As(errExecute, &turnErr) || !turnErr.FullContextRequired || turnErr.StatusCode() != http.StatusConflict || receiver.modelFrames.Load() != beforeFrames || receiver.handshakes.Load() != beforeHandshakes {
					t.Fatalf("unsafe parent must reject409 before model send/handshake: err=%v", errExecute)
				}
			}
			reject(1, last[0].responseID)
			sess := exec.getOrCreateSession(t.Name() + "/child-A")
			sess.connMu.Lock()
			old := sess.conn
			sess.connMu.Unlock()
			exec.invalidateUpstreamConnWithoutDisconnectNotify(sess, old, "device_child_disconnect", nil)
			reject(1, last[1].responseID)
			replayed := send(1, `{"type":"response.create","input":"complete replay","client_metadata":{"cpa_session_instructions":"reuse"}}`)
			if replayed.connection == last[1].connection || ojson.GetBytes(replayed.body, "previous_response_id").Exists() || ojson.GetBytes(replayed.body, "input.0.content.0.text").String() != baseline(1) {
				t.Fatal("reconnected child lost its isolated instruction baseline")
			}
			if receiver.handshakes.Load() != 4 || receiver.modelFrames.Load() != 7 || receiver.historyRejections.Load() != 0 || receiver.httpRequests.Load() != 0 {
				t.Fatalf("handshakes=%d model_frames=%d foreign_history_sends=%d HTTP=%d", receiver.handshakes.Load(), receiver.modelFrames.Load(), receiver.historyRejections.Load(), receiver.httpRequests.Load())
			}
			t.Logf("device same_account=true same_original_session=%t root_children=3 external_installation_equal=true native_ws_body_scoped=true separate_execution_sessions=3 model_frames=7 handshakes=4 local_foreign_or_lost_parent_rejections=2", sameOriginal)
		})
	}
}

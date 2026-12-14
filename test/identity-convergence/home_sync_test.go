package convergence_test

import (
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
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executionregistry"
	sdkexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Exercise the synchronous SDK independently from Gin's streaming path.
// Closing a replaced socket must not cancel a rejection or the fresh turn.
func TestCodexOAuthSynchronousHome(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"device", "off"} {
		for _, change := range []string{"none", "unknown", "mode", "direct", "proxy", "repeat", "caller", "cancel"} {
			t.Run(string(mode)+"/"+change, func(t *testing.T) {
				var dials, frames atomic.Int32
				closed := make(chan int32, 32)
				type receipt struct{ parent, reply string }
				receipts := make(chan receipt, 8)
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					c, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error("unexpected upgrade failure")
						return
					}
					dial := dials.Add(1)
					defer func() {
						if errClose := c.Close(); errClose != nil {
							closed <- -dial
							return
						}
						closed <- dial
					}()
					for {
						_, raw, errRead := c.ReadMessage()
						if errRead != nil {
							return
						}
						seq := frames.Add(1)
						v := ojson.ParseBytes(raw)
						if v.Get("model").String() != "gpt-5.5" || v.Get("audit").Raw != `["once"]` || !v.Get("input.0").Exists() ||
							v.Get("client_metadata.thread_id").Exists() || v.Get("client_metadata.session_id").String() != "override" {
							t.Error("incorrect business payload")
						}
						id := fmt.Sprintf("resp_%d_%d", dial, seq)
						receipts <- receipt{v.Get("previous_response_id").String(), id}
						d := ojson.NewDocString(`{"type":"response.completed","response":{"status":"completed","object":"response","model":"gpt-5.5","output":[{"type":"message","role":"assistant","content":[{"type":"output_text"}]}]}}`)
						_ = d.Set("response.id", id)
						_ = d.Set("response.output.0.content.0.text", "answer-"+id)
						if c.WriteMessage(websocket.TextMessage, d.Bytes()) != nil {
							return
						}
					}
				}))
				defer up.Close()
				cfg := &config.Config{}
				cfg.Home.Enabled = true
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.IdentityConvergence.InstallationID = "fixed"
				models := []config.PayloadModelRule{{Name: "*"}}
				cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "client_metadata.session_id": "override"}}}
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata.thread_id"}}}
				manager := auth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				manager.RegisterExecutor(executor.NewCodexAutoExecutor(cfg))
				dispatcher := &codexRuntimeDispatcher{endpoint: up.URL}
				manager.PublishHomeDispatch(dispatcher, executionregistry.New(), 1)
				reg := registry.GetGlobalRegistry()
				reg.RegisterClient("fixture-home", "codex", []*registry.ModelInfo{{ID: "gpt-5.5"}})
				defer reg.UnregisterClient("fixture-home")
				session := t.Name()
				defer func() {
					manager.CloseExecutionSession(session)
					seen := make(map[int32]bool)
					for range dials.Load() {
						i := <-closed
						if i <= 0 || seen[i] {
							t.Error("failed to close each transport exactly once")
						}
						seen[i] = true
					}
					if _, ok := manager.GetExecutionSessionAuthByID(session, "fixture-home"); ok {
						t.Error("retained grant after close")
					}
				}()
				ctx := manager.WithCodexWebsocketLookup(sdkexecutor.WithDownstreamWebsocket(t.Context()), func(id string) (*auth.Auth, bool) {
					return manager.GetExecutionSessionAuthByID(session, id)
				})
				caller := "local"
				send := func(parent string, refuse bool) string {
					t.Helper()
					doc := ojson.NewDocString(`{"model":"gpt-5.5","input":[{"type":"message","role":"user","content":"hello"}],"client_metadata":{"thread_id":"source"}}`)
					if parent != "" {
						_ = doc.Set("previous_response_id", parent)
					}
					request := sdkexecutor.Request{Model: "gpt-5.5", Payload: doc.Bytes()}
					opts := sdkexecutor.Options{
						SourceFormat: translator.FormatOpenAIResponse,
						Headers:      http.Header{"Session-Id": {"syn"}},
						Metadata:     map[string]any{sdkexecutor.ExecutionSessionMetadataKey: session, sdkexecutor.CallerScopeMetadataKey: caller},
					}
					before := frames.Load()
					response, err := manager.Execute(ctx, []string{"codex"}, request, opts)
					if ctx.Err() != nil {
						if !errors.Is(err, context.Canceled) || frames.Load() != before {
							t.Fatal("lost cancellation or wrote frame")
						}
						return ""
					}
					if refuse {
						var turn *sdkexecutor.UpstreamWebsocketTurnError
						if !errors.As(err, &turn) || turn.StatusCode() != 409 || !turn.FullContextRequired || !turn.NotSent || frames.Load() != before || !strings.Contains(turn.Error(), "previous_response_not_found") {
							t.Fatalf("wrong rejection, error type=%T canceled=%t arrived=%d", err, errors.Is(err, context.Canceled), frames.Load()-before)
						}
						return ""
					}
					if err != nil || frames.Load() != before+1 {
						t.Fatalf("legitimate response error=%T canceled=%t arrived=%d", err, errors.Is(err, context.Canceled), frames.Load()-before)
					}
					got := <-receipts
					data := ojson.ParseBytes(response.Payload)
					if got.parent != parent || data.Get("id").String() != got.reply || data.Get("output.0.content.0.text").String() != "answer-"+got.reply {
						t.Fatal("reply or parent mismatch")
					}
					return got.reply
				}
				root := send("", false)
				rebuild := func() {
					t.Helper()
					fresh := send("", false)
					second := send(fresh, false)
					send(second, false)
					if frames.Load() != 4 || dials.Load() != 2 {
						t.Fatal("bad rebuild count")
					}
				}
				switch change {
				case "cancel":
					canceled, cancel := context.WithCancel(ctx)
					cancel()
					ctx = canceled
					send(root, true)
					return
				case "caller":
					caller = "other"
					send(root, true)
					rebuild()
					return
				case "mode", "direct", "repeat":
					next := *cfg
					next.Codex.IdentityConvergence.Mode = "device"
					if mode == "device" {
						next.Codex.IdentityConvergence.Mode = "off"
					}
					manager.SetConfig(&next)
					manager.SetConfig(cfg)
					if change == "repeat" {
						for i := range 12 {
							if i != 0 {
								manager.SetConfig(&next)
								manager.SetConfig(cfg)
							}
							fresh := send("", false)
							send(fresh, false)
						}
						if frames.Load() != 25 || dials.Load() != 13 || dispatcher.calls.Load() != 1 {
							t.Fatal("lost admission or reused transport after change")
						}
						return
					}
					if change != "direct" {
						send(root, true)
					}
					if frames.Load() != 1 || dials.Load() != 1 {
						t.Fatal("replay on rejected parent")
					}
					rebuild()
					return
				case "unknown":
					send("resp_unknown", mode == "device")
				case "proxy":
					next := *cfg
					next.ProxyURL = "http://127.0.0.1:1"
					manager.SetConfig(&next)
				}
				second := send(root, false)
				third := send(second, false)
				if third == root || third == second || dials.Load() != 1 || dispatcher.calls.Load() != 1 {
					t.Fatal("unnecessary redial or redispatch")
				}
			})
		}
	}
}

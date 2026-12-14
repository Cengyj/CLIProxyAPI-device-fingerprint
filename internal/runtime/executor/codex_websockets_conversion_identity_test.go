package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Exercise the real Manager entry point without the downstream WS handler.
func TestCodexConvertedWebsocketOwnership(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, path := range []string{"sync", "stream"} {
			for _, change := range []string{"same", "rotate", "replace", "disable", "mode", "sdk-veto", "unrelated"} {
				for _, transport := range []string{"upgrade", "fallback"} {
					t.Run(strings.Join([]string{mode, path, change, transport}, "/"), func(t *testing.T) {
						cfg := identityConfig()
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceMode(mode)
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						m := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
						m.SetConfig(cfg)
						m.SetRetryConfig(0, 0, 1)
						m.RegisterExecutor(NewCodexAutoExecutor(cfg))
						id := t.Name()
						ctx := coreauth.WithSkipPersist(t.Context())
						var denied atomic.Bool
						if change == "sdk-veto" {
							ctx = m.WithCodexWebsocketLookup(ctx, func(id string) (*coreauth.Auth, bool) {
								if denied.Load() {
									return nil, false
								}
								return m.GetByID(id)
							})
						}
						var dials, writes atomic.Int32
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							var body []byte
							ws := websocket.IsWebSocketUpgrade(r)
							if ws {
								if dials.Add(1) != 1 {
									t.Error("unexpected second dial")
									w.WriteHeader(403)
									return
								}
								a, ok := m.GetByID(id)
								if !ok {
									t.Error("missing credential")
									w.WriteHeader(403)
									return
								}
								switch change {
								case "replace", "disable", "rotate", "unrelated":
									switch change {
									case "replace":
										a.Metadata["chatgpt_user_id"] = "user-B"
									case "disable":
										a.Disabled = true
										a.Status = coreauth.StatusDisabled
									case "rotate":
										a.Metadata["access_token"] = "rotated"
									case "unrelated":
										a.Metadata["note"] = "metadata only"
									}
									if _, e := m.Update(ctx, a); e != nil {
										t.Errorf("update: %v", e)
									}
								case "mode":
									updated := *cfg
									if mode == "device" {
										updated.Codex.IdentityConvergence.Mode = "off"
									} else {
										updated.Codex.IdentityConvergence.Mode = "device"
									}
									m.SetConfig(&updated)
								case "sdk-veto":
									denied.Store(true)
								}
								if transport == "fallback" {
									w.WriteHeader(http.StatusUpgradeRequired)
									return
								}
								conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
								if err != nil {
									t.Error(err)
									return
								}
								defer func() { _ = conn.Close() }()
								_, body, err = conn.ReadMessage()
								if err != nil {
									return
								}
								defer func() {
									_ = conn.WriteMessage(websocket.TextMessage, []byte(strings.ReplaceAll(identityDone, "gpt-5.5", "gpt-6.3-astra")))
								}()
							} else {
								var err error
								body, err = io.ReadAll(r.Body)
								if err != nil {
									t.Error(err)
									return
								}
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "data: "+strings.ReplaceAll(identityDone, "gpt-5.5", "gpt-6.3-astra")+"\n\n")
							}
							writes.Add(1)
							if ws != (transport == "upgrade") {
								t.Error("unexpected transport")
							}
							out := ojson.ParseBytes(body)
							if out.Get("reasoning.effort").String() != "disabled" || out.Get("audit.#").Int() != 1 || out.Get("audit.0").String() != "once" || out.Get("input.0.content.0.text").String() != "hi" {
								t.Errorf("unexpected final payload: %s", body)
							}
							session := "frame-session"
							if mode == "device" {
								session = "client-session-74ed1d76e301f75d"
								if ws {
									session = "frame-session-7761945389786ab8"
								}
								if r.Header.Get("X-Codex-Installation-Id") != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
									t.Errorf("unexpected installation")
								}
							}
							if out.Get("client_metadata.session_id").String() != session {
								t.Error("unexpected session mapping")
							}
						}))
						defer server.Close()
						a, req, opts := codexIdentityFixture(server.URL)
						a.ID = id
						a.Status = coreauth.StatusActive
						a.Metadata["http_to_websockets"] = true
						req.Model = "gpt-6.3-astra"
						doc := ojson.NewDoc(req.Payload)
						_ = doc.Set("model", req.Model)
						_ = doc.Set("reasoning.effort", "disabled")
						req.Payload = doc.Bytes()
						registry.GetGlobalRegistry().RegisterClient(id, "codex", []*registry.ModelInfo{registry.LookupStaticModelInfo(req.Model)})
						defer registry.GetGlobalRegistry().UnregisterClient(id)
						if _, e := m.Register(ctx, a); e != nil {
							t.Fatal(e)
						}
						var err error
						if path == "sync" {
							_, err = m.Execute(ctx, []string{"codex"}, req, opts)
						} else {
							opts.Stream = true
							var result *coreexecutor.StreamResult
							result, err = m.ExecuteStream(ctx, []string{"codex"}, req, opts)
							if result != nil {
								for chunk := range result.Chunks {
									if chunk.Err != nil {
										err = chunk.Err
									}
								}
							}
						}
						server.Close()
						if dials.Load() != 1 {
							t.Fatalf("dials=%d err=%v", dials.Load(), err)
						}
						switch change {
						case "same", "rotate", "unrelated":
							if err != nil || writes.Load() != 1 {
								t.Fatalf("wanted one successful delivery, writes=%d err=%v", writes.Load(), err)
							}
						default:
							if err == nil || writes.Load() != 0 {
								t.Fatalf("outdated request delivered, writes=%d err=%v", writes.Load(), err)
							}
						}
					})
				}
			}
		}
	}
}

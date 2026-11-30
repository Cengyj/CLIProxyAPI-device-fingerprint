package executor

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
)

// Measure a complete synchronous executor round trip, including request
// preparation, socket compatibility, framing, translation and the local peer.
func BenchmarkCodexDeviceFingerprintWebsocketReuse(b *testing.B) {
	level := log.GetLevel()
	log.SetLevel(log.WarnLevel)
	b.Cleanup(func() { log.SetLevel(level) })
	for _, mode := range []string{"off", "device"} {
		b.Run(mode, func(b *testing.B) {
			var handshakes, frames atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				installation := r.Header.Get("X-Codex-Installation-Id")
				if (mode == "device") != (installation != "") {
					b.Errorf("%s handshake has installation %q", mode, installation)
				}
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					b.Error(err)
					return
				}
				defer conn.Close()
				handshakes.Add(1)
				completed := []byte(`{"type":"response.completed","response":{"id":"bench-response","status":"completed","output":[]}}`)
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					frames.Add(1)
					if err := conn.WriteMessage(websocket.TextMessage, completed); err != nil {
						return
					}
				}
			}))
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(b.Name())
			auth := codexOAuthTestAuth(server.URL)
			auth.ID = "bench.json"
			auth.BindFileSnapshot(auth.ID, []byte(`{"type":"codex","access_token":"oauth-token"}`))
			opts := core.Options{
				SourceFormat: sdktranslator.FormatOpenAIResponse,
				Metadata:     map[string]any{core.ExecutionSessionMetadataKey: b.Name()},
				Headers:      http.Header{"Session-Id": {"bench-session"}, "X-Codex-Turn-Metadata": {`{"installation_id":"client","turn":"bench"}`}},
			}
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"bench"}],"client_metadata":{"x-codex-installation-id":"client"}}`)}
			ctx := b.Context()
			if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if handshakes.Load() != 1 || frames.Load() != int64(b.N+1) {
				b.Fatalf("got %d handshakes and %d frames for %d turns including warmup", handshakes.Load(), frames.Load(), b.N+1)
			}
			b.ReportMetric(float64(handshakes.Load()-1), "redials")
		})
	}
}

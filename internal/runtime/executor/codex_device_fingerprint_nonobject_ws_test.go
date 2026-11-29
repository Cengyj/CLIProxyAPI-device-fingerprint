package executor

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// Direct WebSocket counterpart of the HTTP non-object client_metadata wire test.
// The business frame carries the body container and the handshake carries the
// headers. Without inject-missing the container must reach the frame unchanged
// and the standalone installation header must be absent from the handshake.
func TestCodexDeviceFingerprintNonObjectClientMetadataWSWire(t *testing.T) {
	shapes := []struct{ name, raw string }{
		{"null", `null`},
		{"array", `["client-device",{"unknown":900719925474099312345}]`},
		{"string", `"雪 client-device"`},
		{"boolean", `false`},
		{"number", `900719925474099312345`},
	}
	installationPath := "client_metadata.x-codex-installation-id"
	match := []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{installationPath: codexDeviceTestA}}}}
	for _, inject := range []bool{true, false} {
		rules := []string{"builtin"}
		if inject {
			rules = append(rules, "filter-metadata", "filter-id", "override")
		}
		for _, stream := range []bool{false, true} {
			for _, shape := range shapes {
				for _, rule := range rules {
					t.Run(fmt.Sprintf("inject=%v/stream=%v/%s/%s", inject, stream, shape.name, rule), func(t *testing.T) {
						enabled := inject
						cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &enabled}}
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						wantID := codexDeviceTestA
						switch rule {
						case "filter-metadata":
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: match, Params: []string{"client_metadata"}}}
						case "filter-id":
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: match, Params: []string{installationPath}}}
						case "override":
							cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: match, Params: map[string]any{installationPath: codexDeviceTestB}})
							wantID = codexDeviceTestB
						}
						body := fmt.Sprintf(`{"model":"gpt-5.4","input":[],"prompt_cache_key":"cache-original","audit":[],"outside":{"big":900719925474099312345,"text":"雪 🚀"},"client_metadata":%s}`, shape.raw)
						headers := http.Header{
							"X-Codex-Installation-Id": {"client-header"},
							"X-Codex-Turn-Metadata":   {`{"installation_id":"old","turn_id":"turn-original","big":900719925474099312345}`},
							"X-Client-Request-Id":     {"request-original"},
						}
						before := fmt.Sprint(headers)
						server, frames, connections := newCodexDeviceWSServer(t)
						exec := NewCodexWebsocketsExecutor(cfg)
						exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
						defer exec.CloseExecutionSession(t.Name())
						opts := managedInstructionsOptions(t)
						opts.Headers = headers
						evaluations := helps.PayloadConfigEvaluationCount()
						if errExecute := runCodexDeviceWSTurn(t, exec, t.Context(), codexDeviceWSAuth(server.URL), opts, body, stream); errExecute != nil {
							t.Fatal(errExecute)
						}
						frame := <-frames
						if frame.connection != 1 || connections.Load() != 1 || ojson.GetBytes(frame.body, "type").String() != "response.create" {
							t.Fatal("expected one business frame on one direct upstream WebSocket")
						}
						if count := helps.PayloadConfigEvaluationCount() - evaluations; count != 1 {
							t.Fatalf("payload rules evaluated %d times, want one", count)
						}
						wire := ojson.ParseBytes(frame.body)
						if wire.Get("audit").Raw != `["once"]` {
							t.Fatalf("final rules missing: %s", frame.body)
						}
						metadata := wire.Get("client_metadata")
						switch {
						case !inject:
							if metadata.Raw != shape.raw {
								t.Fatalf("inject=false changed client_metadata: %s", frame.body)
							}
						case rule == "filter-metadata":
							if metadata.Exists() {
								t.Fatalf("filtered metadata restored: %s", frame.body)
							}
						case rule == "filter-id":
							if !metadata.IsObject() || metadata.Get("x-codex-installation-id").Exists() {
								t.Fatalf("filtered installation restored or container not normalized: %s", frame.body)
							}
						default:
							if !metadata.IsObject() || metadata.Get("x-codex-installation-id").String() != wantID {
								t.Fatalf("wrong final installation: %s", frame.body)
							}
						}
						if wire.Get("outside.big").Raw != "900719925474099312345" || wire.Get("outside.text").String() != "雪 🚀" || wire.Get("prompt_cache_key").String() != "cache-original" {
							t.Fatalf("unrelated payload values changed: %s", frame.body)
						}
						values := frame.headers.Values("X-Codex-Installation-Id")
						if inject && (len(values) != 1 || values[0] != codexDeviceTestA) || !inject && len(values) != 0 {
							t.Fatalf("wrong standalone handshake header: %v", values)
						}
						turn := ojson.Parse(frame.headers.Get("X-Codex-Turn-Metadata"))
						if turn.Get("installation_id").String() != codexDeviceTestA || turn.Get("turn_id").String() != "turn-original" || turn.Get("big").Raw != "900719925474099312345" {
							t.Fatalf("wrong turn handshake header: %s", frame.headers.Get("X-Codex-Turn-Metadata"))
						}
						if frame.headers.Get("X-Client-Request-Id") != "request-original" || fmt.Sprint(headers) != before {
							t.Fatal("request identity or caller headers changed")
						}
					})
				}
			}
		}
	}
}

package executor

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexDeviceFingerprintNonObjectExecutorFinalBarrier(t *testing.T) {
	shapes := []struct {
		name string
		raw  string
	}{
		{name: "null", raw: `null`},
		{name: "array", raw: `["client-device",{"unknown":900719925474099312345}]`},
		{name: "string", raw: `"雪 \\\\ \\\" client-device"`},
		{name: "boolean", raw: `false`},
		{name: "number", raw: `900719925474099312345`},
	}
	for _, route := range []string{"http", "sse", "compact", "ws", "ws-stream"} {
		for _, shape := range shapes {
			for _, rule := range []string{"builtin", "filter-metadata", "filter-id", "override", "default-id", "default-metadata"} {
				t.Run(route+"/"+shape.name+"/"+rule, func(t *testing.T) {
					inject := true
					cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &inject}}
					installationPath := "client_metadata.x-codex-installation-id"
					matchNormalized := []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{installationPath: codexDeviceTestA}}}}
					// Selectors must see the normalized object. Defaults still test
					// field existence against the original unconfigured input.
					cfg.Payload.Default = []config.PayloadRule{{Models: matchNormalized, Params: map[string]any{"normalized_marker": "seen"}}}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					wantID := codexDeviceTestA
					switch rule {
					case "filter-metadata":
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: matchNormalized, Params: []string{"client_metadata"}}}
					case "filter-id":
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: matchNormalized, Params: []string{installationPath}}}
					case "override":
						cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: matchNormalized, Params: map[string]any{installationPath: codexDeviceTestB}})
						wantID = codexDeviceTestB
					case "default-id":
						cfg.Payload.Default = append(cfg.Payload.Default, config.PayloadRule{Models: matchNormalized, Params: map[string]any{installationPath: codexDeviceTestB}})
						wantID = codexDeviceTestB
					case "default-metadata":
						cfg.Payload.Default = append(cfg.Payload.Default, config.PayloadRule{Models: matchNormalized, Params: map[string]any{"client_metadata": map[string]any{"x-codex-installation-id": codexDeviceTestB}}})
					}

					body := fmt.Sprintf(`{"model":"gpt-5.4","input":[],"prompt_cache_key":"cache-original","audit":[],"outside":{"big":900719925474099312345,"text":"雪 \\\\ \\\" 🚀"},"client_metadata":%s}`, shape.raw)
					headers := http.Header{
						"X-Codex-Installation-Id": {"client-header"},
						"X-Codex-Turn-Metadata":   {`{"session_id":"session-original","thread_id":"thread-original","window_id":"window-original","turn_id":"turn-original","big":900719925474099312345}`},
						"X-Client-Request-Id":     {"request-original"},
					}
					originalHeaders := headers.Clone()
					var wireBody []byte
					var wireHeaders http.Header
					evaluations := helps.PayloadConfigEvaluationCount()
					if route == "ws" || route == "ws-stream" {
						server, frames, connections := newCodexDeviceWSServer(t)
						exec := NewCodexWebsocketsExecutor(cfg)
						exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
						defer exec.CloseExecutionSession(t.Name())
						opts := managedInstructionsOptions(t)
						opts.Headers = headers
						if errExecute := runCodexDeviceWSTurn(t, exec, t.Context(), codexDeviceWSAuth(server.URL), opts, body, route == "ws-stream"); errExecute != nil {
							t.Fatal(errExecute)
						}
						frame := <-frames
						wireBody, wireHeaders = frame.body, frame.headers
						if frame.connection != 1 || connections.Load() != 1 || ojson.GetBytes(wireBody, "type").String() != "response.create" {
							t.Fatal("expected a business frame on one direct upstream WebSocket")
						}
					} else {
						server, captured := fingerprintHTTPServer(t, false)
						auth := fingerprintHTTPAuth(server.URL)
						auth.Metadata["codex_installation_id"] = codexDeviceTestA
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
						wantPath := "/responses"
						if route == "compact" {
							opts.Alt = "responses/compact"
							wantPath = "/responses/compact"
						}
						fingerprintRunHTTP(t, t.Context(), NewCodexExecutor(cfg), auth, core.Request{Model: "gpt-5.4", Payload: []byte(body)}, opts, route == "sse")
						capturedRequest := <-captured
						wireBody, wireHeaders = capturedRequest.body, capturedRequest.headers
						if capturedRequest.path != wantPath {
							t.Fatalf("unexpected upstream path: %s", capturedRequest.path)
						}
					}
					if count := helps.PayloadConfigEvaluationCount() - evaluations; count != 1 {
						t.Fatalf("payload rules evaluated %d times, want one", count)
					}
					wire := ojson.ParseBytes(wireBody)
					if wire.Get("audit").Raw != `["once"]` || wire.Get("normalized_marker").String() != "seen" {
						t.Fatalf("final rules did not observe normalization exactly once: %s", wireBody)
					}
					metadata := wire.Get("client_metadata")
					switch rule {
					case "filter-metadata":
						if metadata.Exists() {
							t.Fatalf("filtered metadata restored: %s", wireBody)
						}
					case "filter-id":
						if !metadata.IsObject() || metadata.Get("x-codex-installation-id").Exists() {
							t.Fatalf("filtered installation restored or container changed: %s", wireBody)
						}
					default:
						if !metadata.IsObject() || metadata.Get("x-codex-installation-id").String() != wantID {
							t.Fatalf("wrong final installation ID: %s", wireBody)
						}
					}
					if wire.Get("outside.big").Raw != "900719925474099312345" || wire.Get("outside.text").String() != ojson.Get(body, "outside.text").String() || wire.Get("prompt_cache_key").String() != "cache-original" {
						t.Fatalf("normalization changed unrelated payload values: %s", wireBody)
					}
					if values := wireHeaders.Values("X-Codex-Installation-Id"); len(values) != 1 || values[0] != codexDeviceTestA {
						t.Fatalf("wrong independent header identity: %v", values)
					}
					turn := ojson.Parse(wireHeaders.Get("X-Codex-Turn-Metadata"))
					if turn.Get("installation_id").String() != codexDeviceTestA || turn.Get("big").Raw != "900719925474099312345" {
						t.Fatal("turn header lost device identity or integer precision")
					}
					for _, field := range []string{"session_id", "thread_id", "window_id", "turn_id"} {
						if turn.Get(field).String() != ojson.Get(headers.Get("X-Codex-Turn-Metadata"), field).String() {
							t.Fatalf("device normalization changed header %s", field)
						}
					}
					if wireHeaders.Get("X-Client-Request-Id") != "request-original" || !reflect.DeepEqual(headers, originalHeaders) {
						t.Fatal("request identity or caller headers changed")
					}
				})
			}
		}
	}
}

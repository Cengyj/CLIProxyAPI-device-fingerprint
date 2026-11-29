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

func TestCodexDeviceFingerprintEscapedSingletonWire(t *testing.T) {
	for _, raw := range []string{
		`{"input":[],"client_\u006detadata":{"x-codex-installation-\u0069d":"old","unknown":900719925474099312345}}`,
		`{"input":[],"client_metadata":{"x-codex-turn-\u006detadata":"{\"installation_\\u0069d\":\"old\",\"unknown\":900719925474099312345}"}}`,
		`{"input":[],"client_metadata":{"x-codex-installation-id":null,"x-codex-installation-\u0069d":"old","unknown":900719925474099312345}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			server, captured := fingerprintHTTPServer(t, false)
			exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			fingerprintRunHTTP(t, t.Context(), exec, fingerprintHTTPAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: []byte(raw)}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}, false)
			wire := <-captured
			var metadata ojson.Result
			metadataCount := 0
			ojson.ParseBytes(wire.body).ForEach(func(key, value ojson.Result) bool {
				if key.String() == "client_metadata" {
					metadata = value
					metadataCount++
				}
				return true
			})
			if metadataCount != 1 {
				t.Fatal("escaped outer object was duplicated or lost")
			}
			count := 0
			metadata.ForEach(func(key, value ojson.Result) bool {
				if key.String() == "x-codex-installation-id" {
					count++
					if value.String() != fingerprintHTTPID {
						t.Fatal("escaped installation survived on wire")
					}
				}
				if key.String() == "x-codex-turn-metadata" {
					ojson.Parse(value.String()).ForEach(func(innerKey, innerValue ojson.Result) bool {
						if innerKey.String() == "installation_id" {
							count++
							if innerValue.String() != fingerprintHTTPID {
								t.Fatal("escaped turn installation survived on wire")
							}
						}
						return true
					})
				}
				return true
			})
			if count != 1 {
				t.Fatalf("wire has %d device values, want one", count)
			}
		})
	}
}

// Non-object client_metadata is replaced by the standard carrier only when
// inject-missing is on; otherwise it must reach the wire byte-identical. The
// independent installation header exists on the wire only with injection, and
// final payload rules run exactly once per constructed attempt.
func TestCodexDeviceFingerprintNonObjectClientMetadataHTTPWire(t *testing.T) {
	shapes := []struct{ name, raw string }{
		{"null", `null`},
		{"array", `["client-device",{"unknown":900719925474099312345}]`},
		{"string", `"雪 client-device"`},
		{"boolean", `false`},
		{"number", `900719925474099312345`},
	}
	installationPath := "client_metadata.x-codex-installation-id"
	match := []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{installationPath: fingerprintHTTPID}}}}
	for _, inject := range []bool{true, false} {
		rules := []string{"builtin"}
		if inject {
			rules = append(rules, "filter-metadata", "filter-id", "override")
		}
		for _, route := range []string{"http", "sse", "compact"} {
			for _, shape := range shapes {
				for _, rule := range rules {
					t.Run(fmt.Sprintf("inject=%v/%s/%s/%s", inject, route, shape.name, rule), func(t *testing.T) {
						enabled := inject
						cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &enabled}}
						cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
						wantID := fingerprintHTTPID
						switch rule {
						case "filter-metadata":
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: match, Params: []string{"client_metadata"}}}
						case "filter-id":
							cfg.Payload.Filter = []config.PayloadFilterRule{{Models: match, Params: []string{installationPath}}}
						case "override":
							cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: match, Params: map[string]any{installationPath: fingerprintOperatorID}})
							wantID = fingerprintOperatorID
						}
						body := fmt.Sprintf(`{"model":"gpt-5.4","input":[],"prompt_cache_key":"cache-original","audit":[],"outside":{"big":900719925474099312345,"text":"雪 🚀"},"client_metadata":%s}`, shape.raw)
						headers := http.Header{
							"X-Codex-Installation-Id": {"client-header"},
							"X-Codex-Turn-Metadata":   {`{"installation_id":"old","turn_id":"turn-original","big":900719925474099312345}`},
							"X-Client-Request-Id":     {"request-original"},
						}
						before := headers.Clone()
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
						wantPath := "/responses"
						if route == "compact" {
							opts.Alt = "responses/compact"
							wantPath = "/responses/compact"
						}
						server, captured := fingerprintHTTPServer(t, false)
						evaluations := helps.PayloadConfigEvaluationCount()
						fingerprintRunHTTP(t, t.Context(), NewCodexExecutor(cfg), fingerprintHTTPAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: []byte(body)}, opts, route == "sse")
						got := <-captured
						if got.path != wantPath {
							t.Fatalf("unexpected upstream path %s", got.path)
						}
						if count := helps.PayloadConfigEvaluationCount() - evaluations; count != 1 {
							t.Fatalf("payload rules evaluated %d times, want one", count)
						}
						wire := ojson.ParseBytes(got.body)
						if wire.Get("audit").Raw != `["once"]` {
							t.Fatalf("final rules missing: %s", got.body)
						}
						metadata := wire.Get("client_metadata")
						switch {
						case !inject:
							if metadata.Raw != shape.raw {
								t.Fatalf("inject=false changed client_metadata: %s", got.body)
							}
						case rule == "filter-metadata":
							if metadata.Exists() {
								t.Fatalf("filtered metadata restored: %s", got.body)
							}
						case rule == "filter-id":
							if !metadata.IsObject() || metadata.Get("x-codex-installation-id").Exists() {
								t.Fatalf("filtered installation restored or container not normalized: %s", got.body)
							}
						default:
							if !metadata.IsObject() || metadata.Get("x-codex-installation-id").String() != wantID {
								t.Fatalf("wrong final installation: %s", got.body)
							}
						}
						if wire.Get("outside.big").Raw != "900719925474099312345" || wire.Get("outside.text").String() != "雪 🚀" || wire.Get("prompt_cache_key").String() != "cache-original" {
							t.Fatalf("unrelated payload values changed: %s", got.body)
						}
						values := got.headers.Values("X-Codex-Installation-Id")
						if inject && (len(values) != 1 || values[0] != fingerprintHTTPID) || !inject && len(values) != 0 {
							t.Fatalf("wrong standalone installation header: %v", values)
						}
						turn := ojson.Parse(got.headers.Get("X-Codex-Turn-Metadata"))
						if turn.Get("installation_id").String() != fingerprintHTTPID || turn.Get("turn_id").String() != "turn-original" || turn.Get("big").Raw != "900719925474099312345" {
							t.Fatalf("wrong turn header: %s", got.headers.Get("X-Codex-Turn-Metadata"))
						}
						if got.headers.Get("X-Client-Request-Id") != "request-original" || !reflect.DeepEqual(headers, before) {
							t.Fatal("request identity or caller headers changed")
						}
					})
				}
			}
		}
	}
}

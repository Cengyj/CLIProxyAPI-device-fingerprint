package executor

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Include the outbound header finalizer missing from the historical FPPaths
// benchmark. Do not manufacture an operation for the normal off path.
func BenchmarkCodexFPPrepare(b *testing.B) {
	const model = "codex-fp-override-bench"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(b.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{betaFeatures: "operator", "X-Extra": "preserve"}}}})
	defer reg.UnregisterClient(b.Name())
	for _, mode := range []config.CodexFingerprintMode{"off", "device", "session", "full"} {
		for _, proto := range []string{"http", "ws"} {
			for _, variant := range []string{"standard", "mixed", "override", "nested", "long", "retry", "parallel", "no-extension", "number", "ascii", "unicode", "escaped", "body-unicode", "both-unicode", "aliases"} {
				b.Run(string(mode)+"/"+proto+"/"+variant, func(b *testing.B) {
					n := 1
					if variant == "long" {
						n = 4096
					}
					cfg, auth, req, opts := fingerprintBenchmarkSetup(mode, n)
					opts.Headers = betaClientHeaders(variant == "mixed")
					opts.ResponseFormat = opts.SourceFormat
					if variant == "nested" {
						opts.Headers.Set("X-Codex-Turn-Metadata", `{"thread_id":"client-thread","extension":{"n":9007199254740993,"v":[1,2]}}`)
						req.Payload = fingerprintBenchmarkPayload(n, "embedded")
						opts.OriginalRequest = req.Payload
					}
					switch variant {
					case "no-extension", "number", "ascii", "unicode", "escaped":
						opts.Headers.Set("X-Codex-Turn-Metadata", benchmarkTurnHeader(variant))
					case "body-unicode", "both-unicode", "aliases":
						raw := benchmarkTurnHeader("unicode")
						doc := ojson.NewDoc(req.Payload)
						if variant == "aliases" {
							const fields = `{"session_id":"P","session-id":"P","thread_id":"T","thread-id":"T","turn_id":"U","turn-id":"U","window_id":"T:0","x-codex-window-id":"T:0","x-client-request-id":"R","client_request_id":"R"}`
							if err := doc.SetRaw("client_metadata", fields); err != nil {
								b.Fatal(err)
							}
							raw = fields
						}
						if variant != "body-unicode" {
							opts.Headers.Set("X-Codex-Turn-Metadata", raw)
						}
						if err := doc.Set("client_metadata.x-codex-turn-metadata", raw); err != nil {
							b.Fatal(err)
						}
						req.Payload = doc.Bytes()
						opts.OriginalRequest = req.Payload
					}
					if variant == "override" {
						req.Model = model
						auth.Attributes["header:"+betaFeatures] = "credential"
					}
					cfg.DisableImageGeneration = config.DisableImageGenerationAll
					ws := NewCodexWebsocketsExecutor(cfg)
					base := b.Context()
					if proto == "ws" {
						base = core.WithDownstreamWebsocket(base)
					}
					if variant == "retry" && mode != "off" {
						base = core.WithCodexFingerprintOperation(base, &core.CodexFingerprintOperation{})
					}
					// Each parallel worker owns its credential view.
					worker := func(pb *testing.PB) {
						a := auth.Clone()
						for i := 0; (pb == nil && i < b.N) || (pb != nil && pb.Next()); i++ {
							var ctx context.Context = base
							if mode != "off" && variant != "retry" {
								ctx = core.WithCodexFingerprintOperation(ctx, &core.CodexFingerprintOperation{})
							}
							var headers http.Header
							if proto == "ws" {
								p, err := ws.prepareCodexWebsocketStream(ctx, a, req, opts)
								if err != nil {
									b.Error(err)
									return
								}
								if len(p.clientBody) == 0 {
									b.Error("missing WS body")
									return
								}
								headers = p.wsHeaders
							} else {
								c, err := helps.PrepareCodexFingerprint(ctx, cfg, a, req, opts)
								if err != nil {
									b.Error(err)
									return
								}
								doc := ojson.NewDoc(req.Payload)
								r, body, err := ws.cacheHelperDoc(c, opts.SourceFormat, "http://127.0.0.1/responses", req, doc, a, opts.Headers)
								if err != nil {
									b.Error(err)
									return
								}
								applyCodexHeaders(r, a, "synthetic", true, cfg, opts.Headers)
								applyCodexRoutingHint(c, r.Header, a, req.Model, body, opts.Headers)
								applyModelHeaderOverrides(r.Header, req.Model)
								alignCodexContentEncoding(r)
								if err = helps.CodexHTTPHeaderFinalizer(a, opts.Headers, req.Model, helps.CodexResponses, doc)(r); err != nil {
									b.Error(err)
									return
								}
								if len(body) == 0 {
									b.Error("missing HTTP body")
									return
								}
								headers = r.Header
							}
							if variant == "override" && headers.Get(betaFeatures) != "operator" {
								b.Error("lost model override")
								return
							}
							if mode != "off" && headers.Get(betaFeatures) == "" {
								b.Error("missing negotiation")
								return
							}
						}
					}
					b.ReportAllocs()
					b.ResetTimer()
					if variant == "parallel" {
						b.RunParallel(worker)
					} else {
						worker(nil)
					}
				})
			}
		}
	}
}

// Keep wire length equal for ASCII and UTF-8. The JSON escape spelling is
// longer on the wire but decodes to the same 960-byte note.
func benchmarkTurnHeader(variant string) string {
	const base = `{"thread_id":"client-thread","extension":{"n":9007199254740993`
	var note string
	switch variant {
	case "no-extension":
		return `{"thread_id":"client-thread"}`
	case "number":
		return base + "}}"
	case "ascii":
		note = strings.Repeat("a", 960)
	case "unicode":
		note = strings.Repeat("项目🙂", 96)
	case "escaped":
		note = strings.Repeat(`\u9879\u76ee\ud83d\ude42`, 96)
	}
	return base + `,"note":"` + note + `"}}`
}

// Measure the connection key separately with a real finalized handshake.
// Preparing the request and handling an actual socket are distinct measurements.
func BenchmarkCodexFPHandshakeKey(b *testing.B) {
	for _, mode := range []config.CodexFingerprintMode{"off", "device", "session", "full"} {
		for _, variant := range []string{"standard", "ascii", "unicode", "escaped", "note", "fields", "reverse", "array", "deep"} {
			b.Run(string(mode)+"/ws/"+variant, func(b *testing.B) {
				cfg, auth, req, opts := fingerprintBenchmarkSetup(mode, 1)
				opts.Headers = betaClientHeaders(false)
				opts.ResponseFormat = opts.SourceFormat
				if variant != "standard" {
					opts.Headers.Set("X-Codex-Turn-Metadata", benchmarkStructuredTurnHeader(variant))
				}
				cfg.DisableImageGeneration = config.DisableImageGenerationAll
				ctx := core.WithDownstreamWebsocket(b.Context())
				p, err := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(ctx, auth, req, opts)
				if err != nil {
					b.Fatal(err)
				}
				if p.fingerprint != nil {
					ctx = helps.WithCodexFingerprintSnapshot(ctx, p.fingerprint)
				}
				key := helps.CodexFingerprintConnectionKey(ctx, p.wsHeaders)
				if (key == "") != (mode == "off") {
					b.Fatal("unexpected key scope")
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if helps.CodexFingerprintConnectionKey(ctx, p.wsHeaders) != key {
						b.Fatal("unstable connection key")
					}
				}
			})
		}
	}
}

// Keep structured samples comparable in size. The reverse case changes only
// object member order, not the number assigned to each member.
func benchmarkStructuredTurnHeader(variant string) string {
	var extension string
	switch variant {
	case "note":
		extension = `{"note":"` + strings.Repeat("a", 949) + `"}`
	case "fields", "reverse":
		parts := make([]string, 96)
		for i := range parts {
			n := 10
			if i == 0 {
				n = 9
			}
			parts[i] = fmt.Sprintf(`"k%03d":%d`, i, n)
		}
		if variant == "reverse" {
			slices.Reverse(parts)
		}
		extension = "{" + strings.Join(parts, ",") + "}"
	case "array":
		extension = `{"items":[1` + strings.Repeat(",10", 315) + `]}`
	case "deep":
		extension = `{"note":"` + strings.Repeat("a", 252) + `"}`
		for range 20 {
			extension = `{"z":10,"y":"example","a":` + extension + "}"
		}
	default:
		return benchmarkTurnHeader(variant)
	}
	return `{"thread_id":"client-thread","extension":` + extension + "}"
}

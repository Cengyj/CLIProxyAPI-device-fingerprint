package executor

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

var fingerprintEscapingSnapshot *helps.CodexFingerprintSnapshot

func fingerprintBenchmarkPayload(n int, layout string) []byte {
	const row = `{"type":"message","role":"user","content":"the next synthetic turn","n":9007199254740993}`
	input := `"input":[` + strings.Repeat(row+",", n-1) + row + "]"
	meta := `"client_metadata":{"session_id":"P","thread_id":"T"},"prompt_cache_key":"K"`
	switch layout {
	case "first":
		return []byte("{" + meta + "," + input + "}")
	case "missing":
		return []byte("{" + input + "}")
	case "embedded":
		meta = `"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"P\",\"thread_id\":\"T\"}"}`
	case "duplicate":
		meta += `,"prompt_cache_key":"K2"`
	case "invalid":
		return []byte("{" + input + "," + meta + ",")
	}
	return []byte("{" + input + "," + meta + "}")
}

func BenchmarkCodexFPCapture(b *testing.B) {
	headers := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}
	for _, layout := range []string{"short", "first", "last", "missing", "embedded", "duplicate", "invalid"} {
		b.Run(layout, func(b *testing.B) {
			n := 4096
			if layout == "short" {
				n = 1
			}
			raw := fingerprintBenchmarkPayload(n, layout)
			if (layout == "first" || layout == "last") && len(raw) != 368727 {
				b.Fatalf("length %d", len(raw))
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			b.ResetTimer()
			for range b.N {
				_, err := helps.CaptureCodexFingerprintInput(headers, raw, "", true)
				if (err != nil) != (layout == "duplicate") {
					b.Fatal("unexpected validation result", err)
				}
			}
		})
	}
}

func fingerprintBenchmarkSetup(mode config.CodexFingerprintMode, n int) (*config.Config, *cliproxyauth.Auth, core.Request, core.Options) {
	cfg := &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: mode}}}
	auth := fingerprintExecutorAuth("http://127.0.0.1")
	auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = helps.CodexFingerprintIdentityProfile
	raw := fingerprintBenchmarkPayload(n, "last")
	req := core.Request{Model: "gpt-6-astra", Payload: raw}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}, OriginalRequest: raw}
	return cfg, auth, req, opts
}

func BenchmarkCodexFPPaths(b *testing.B) {
	for _, mode := range []config.CodexFingerprintMode{"off", "device", "session", "full"} {
		b.Run(string(mode), func(b *testing.B) {
			cfg, auth, req, opts := fingerprintBenchmarkSetup(mode, 1)
			ctx := core.WithCodexFingerprintOperation(b.Context(), &core.CodexFingerprintOperation{})
			ctx, err := helps.PrepareCodexFingerprint(ctx, cfg, auth, req, opts)
			if err != nil {
				b.Fatal(err)
			}
			if (helps.CodexFingerprintFromContext(ctx) == nil) != (mode == "off") {
				b.Fatal("mode gate")
			}
			handshake := opts.Headers.Clone()
			handshake.Set("X-Codex-Turn-Metadata", `{"thread_id":"T","turn_id":"U","extra":{"a":[1,2]}}`)
			b.Run("key", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					helps.CodexFingerprintConnectionKey(ctx, handshake)
				}
			})
			b.Run("snapshot", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					helps.CodexFingerprintFromContext(ctx)
				}
			})
			b.Run("detached", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					fingerprintEscapingSnapshot = helps.CodexFingerprintFromContext(ctx)
				}
				runtime.KeepAlive(fingerprintEscapingSnapshot)
			})
			b.Run("project", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					doc := ojson.NewDoc(req.Payload)
					if err := helps.ApplyCodexFingerprintBody(ctx, doc, true, false); err != nil {
						b.Fatal(err)
					}
					doc.Bytes()
				}
			})
			for _, op := range []string{"new", "retry", "child", "hot", "http-short", "http-long", "ws-short", "ws-long"} {
				b.Run(op, func(b *testing.B) {
					n := 1
					if strings.HasSuffix(op, "long") {
						n = 4096
					}
					cfg, auth, req, opts := fingerprintBenchmarkSetup(mode, n)
					e := NewCodexExecutor(cfg)
					stable := helps.CodexFingerprintFromContext(ctx)
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						var c context.Context
						switch op {
						case "retry":
							c = ctx
						case "child":
							c = helps.WithCodexFingerprintSuboperation(ctx, "summary")
						default:
							c = core.WithCodexFingerprintOperation(b.Context(), &core.CodexFingerprintOperation{})
						}
						prepared, errPrep := helps.PrepareCodexFingerprint(c, cfg, auth, req, opts)
						if errPrep != nil {
							b.Fatal(errPrep)
						}
						switch {
						case op == "hot":
							if _, errPin := helps.WithPinnedCodexFingerprintTurn(prepared, stable); errPin != nil {
								b.Fatal(errPin)
							}
						case strings.HasPrefix(op, "http-"):
							r, _, errHTTP := e.cacheHelperDoc(prepared, opts.SourceFormat, "https://chatgpt.com/backend-api/codex/responses", req, ojson.NewDoc(req.Payload), auth, opts.Headers)
							if errHTTP != nil {
								b.Fatal(errHTTP)
							}
							if errHeaders := helps.ApplyCodexFingerprintHeaders(r.Context(), r.Header); errHeaders != nil {
								b.Fatal(errHeaders)
							}
							helps.ProjectCodexFingerprintHTTPHeaders(r.Context(), r.Header)
						case strings.HasPrefix(op, "ws-"):
							doc := ojson.NewDoc(req.Payload)
							var source codexPromptCacheProvenance
							headers, _, errWS := applyCodexPromptCacheHeadersWithSourceDoc(prepared, opts.SourceFormat, req, doc, &source, opts.Headers)
							if errWS != nil {
								b.Fatal(errWS)
							}
							if errBody := helps.ApplyCodexFingerprintBody(prepared, doc, true, source.automatic); errBody != nil {
								b.Fatal(errBody)
							}
							if errHeaders := helps.ApplyCodexFingerprintHeaders(prepared, headers); errHeaders != nil {
								b.Fatal(errHeaders)
							}
							helps.CodexFingerprintConnectionKey(prepared, headers)
							doc.Bytes()
						}
					}
				})
			}
		})
	}
}

func BenchmarkCodexFPConcurrentRetry(b *testing.B) {
	cfg, auth, req, opts := fingerprintBenchmarkSetup("session", 1)
	ctx := core.WithCodexFingerprintOperation(b.Context(), &core.CodexFingerprintOperation{})
	ctx, err := helps.PrepareCodexFingerprint(ctx, cfg, auth, req, opts)
	if err != nil {
		b.Fatal(err)
	}
	want := helps.CodexFingerprintFromContext(ctx).Turn
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			got, err := helps.PrepareCodexFingerprint(ctx, cfg, auth, req, opts)
			if err != nil || helps.CodexFingerprintFromContext(got).Turn != want {
				b.Error("operation changed on retry")
				return
			}
		}
	})
}

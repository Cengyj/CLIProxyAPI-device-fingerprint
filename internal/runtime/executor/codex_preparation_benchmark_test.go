package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
)

var errCodexPreparationCaptured = errors.New("benchmark stopped at transport boundary")

type codexPreparationCapture struct {
	stop    func()
	count   int
	body    []byte
	headers http.Header
	record  bool
	context context.Context
}

func (c *codexPreparationCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	if c.stop != nil {
		c.stop()
	}
	c.count++
	if c.record {
		c.context = req.Context()
		c.headers = req.Header.Clone()
		c.body, _ = io.ReadAll(req.Body)
	}
	return nil, errCodexPreparationCaptured
}

func codexPreparationFixture(shape string) (core.Request, core.Options) {
	doc := ojson.NewDocString(`{"model":"gpt-5.4","instructions":"fixture instructions","prompt_cache_key":"preparation-cache","input":[{"role":"user","content":"hello"}],"client_metadata":{"session_id":"019b2000-1234-7abc-8def-0123456789ab","thread_id":"thread-A","x-codex-window-id":"window-A:0007","x-client-request-id":"request-A","x-codex-installation-id":"client-installation","x-codex-turn-metadata":"{\"session_id\":\"turn-session\",\"turn_id\":\"turn-A\",\"turn_started_at_unix_ms\":1796160000123,\"extension\":9007199254740993}"}}`)
	from := sdktranslator.FormatOpenAIResponse
	switch shape {
	case "History64":
		var input []any
		for i := 0; i < 64; i++ {
			role := "user"
			if i%2 != 0 {
				role = "assistant"
			}
			input = append(input, map[string]any{"role": role, "content": strings.Repeat("history ", 96) + strconv.Itoa(i)})
		}
		_ = doc.Set("input", input)
	case "Tools32":
		var tools []any
		for i := 0; i < 32; i++ {
			properties := make(map[string]any)
			for j := 0; j < 12; j++ {
				properties["field_"+strconv.Itoa(j)] = map[string]any{"type": "string", "description": strings.Repeat("tool property ", 8)}
			}
			tools = append(tools, map[string]any{"type": "function", "name": "tool_" + strconv.Itoa(i), "description": "fixture", "parameters": map[string]any{"type": "object", "properties": properties}})
		}
		_ = doc.Set("tools", tools)
	case "Chat":
		_ = doc.Delete("input")
		_ = doc.Set("messages", []any{map[string]any{"role": "system", "content": "fixture instructions"}, map[string]any{"role": "user", "content": "hello"}})
		from = sdktranslator.FormatOpenAI
	}
	raw := doc.Bytes()
	headers := codexIdentityIntegrationHeaders()
	headers.Set("User-Agent", "codex_exec/0.154.0 (Linux; x86_64)")
	headers.Set("Originator", "codex_exec")
	return core.Request{Model: "gpt-5.4", Payload: raw}, core.Options{SourceFormat: from, OriginalRequest: raw, Headers: headers}
}

func codexPreparationAuth() *coreauth.Auth {
	auth := codexIdentityIntegrationAuth("https://chatgpt.com/backend-api/codex")
	auth.Metadata["access_token"] = codexSubjectPreparationToken("account-A", "user-A")
	auth.Metadata["id_token"] = codexSubjectPreparationToken("account-A", "user-A")
	return auth
}

func codexPreparationConfig(mode config.CodexConvergenceMode) *config.Config {
	cfg := codexIdentityIntegrationConfig()
	cfg.Codex.IdentityConvergence.Mode = mode
	cfg.Payload = config.PayloadConfig{Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once", "instructions": "operator-final"}}}}
	return cfg
}

// HTTP/SSE call the real executors, stopping the timer on entry to RoundTrip.
// This includes translation, business preparation, final rules, header creation,
// final validation, logging to io.Discard and client selection, but excludes
// response handling, network/model time and capture copying. Fresh credential and
// header copies are deliberately inside the timed scope; fixture generation is not.
func BenchmarkCodexExecutorPreparation(b *testing.B) {
	benchmarkCodexExecutorPreparation(b, true)
}

// Measure the request-scoped matching snapshot and final rule pass on the same
// native Responses payloads used by the executor benchmark. Final serialization
// is excluded; the complete executor measurement includes it.
func BenchmarkCodexPreparationPayloadRules(b *testing.B) {
	cfg := codexPreparationConfig(config.CodexConvergenceDevice)
	auth := codexPreparationAuth()
	for _, shape := range []string{"Small", "History64", "Tools32"} {
		b.Run(shape, func(b *testing.B) {
			req, opts := codexPreparationFixture(shape)
			parent := b.Context()
			var doc *ojson.Doc
			b.ReportAllocs()
			for b.Loop() {
				ctx := helps.WithPayloadRules(parent, cfg, "codex", req.Model, "codex", "", req.Payload, req, opts, auth)
				doc = ojson.NewDoc(req.Payload)
				helps.FinalizePayloadDoc(ctx, doc)
			}
			if doc.Get("audit.#").Int() != 1 || doc.Get("instructions").String() != "operator-final" {
				b.Fatal("final payload rule did not apply exactly once")
			}
		})
	}
}

// WholeCall avoids per-iteration timer instrumentation for useful CPU profiles.
// It includes the sentinel error unwind after the transport boundary. It is
// reported separately and is not a successful response or service benchmark.
func BenchmarkCodexExecutorPreparationWholeCall(b *testing.B) {
	benchmarkCodexExecutorPreparation(b, false)
}

// Use the same client inputs as BenchmarkCodexExecutorPreparation, and capture
// the final body from the real HTTP executor before timing either guard. This
// measures each validation boundary separately on its actual representation.
func BenchmarkCodexPreparationValidation(b *testing.B) {
	for _, shape := range []string{"Small", "History64", "Tools32", "Chat"} {
		b.Run(shape, func(b *testing.B) {
			req, opts := codexPreparationFixture(shape)
			capture := &codexPreparationCapture{record: true}
			ctx := context.WithValue(b.Context(), "cliproxy.roundtripper", http.RoundTripper(capture))
			e := NewCodexExecutor(codexPreparationConfig(config.CodexConvergenceDevice))
			_, err := e.Execute(ctx, codexPreparationAuth(), req, opts)
			if !errors.Is(err, errCodexPreparationCaptured) || capture.count != 1 || len(capture.body) == 0 {
				b.Fatalf("capture failed: %v, sends=%d", err, capture.count)
			}
			snapshot := helps.CodexIdentityFromContext(capture.context)
			if snapshot == nil {
				b.Fatal("device validation is inactive")
			}
			b.Run("Original", func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(req.Payload)))
				for b.Loop() {
					if err := helps.ValidateCodexReferencePrewarm(req.Payload, opts.Headers); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("Final", func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(capture.body)))
				for b.Loop() {
					if err := helps.CheckCodexIdentityFinal(snapshot, capture.body); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func benchmarkCodexExecutorPreparation(b *testing.B, stopAtBoundary bool) {
	logger := log.StandardLogger()
	previousLevel, previousOutput := logger.GetLevel(), logger.Out
	logger.SetOutput(io.Discard)
	b.Cleanup(func() { logger.SetLevel(previousLevel); logger.SetOutput(previousOutput) })
	for _, level := range []log.Level{log.InfoLevel, log.DebugLevel} {
		b.Run(level.String(), func(b *testing.B) {
			logger.SetLevel(level)
			for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
				b.Run(string(mode), func(b *testing.B) {
					cfg, auth := codexPreparationConfig(mode), codexPreparationAuth()
					for _, shape := range []string{"Small", "History64", "Tools32", "Chat"} {
						b.Run(shape, func(b *testing.B) {
							req, template := codexPreparationFixture(shape)
							for _, lane := range []string{"HTTP", "SSE"} {
								b.Run(lane, func(b *testing.B) {
									e := NewCodexExecutor(cfg)
									capture := &codexPreparationCapture{}
									if stopAtBoundary {
										capture.stop = b.StopTimer
									}
									ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", http.RoundTripper(capture))
									b.ReportAllocs()
									b.ResetTimer()
									if stopAtBoundary {
										b.StopTimer()
									}
									for i := 0; i < b.N; i++ {
										if stopAtBoundary {
											b.StartTimer()
										}
										opts := template
										opts.Headers = template.Headers.Clone()
										var err error
										if lane == "HTTP" {
											_, err = e.Execute(ctx, auth.Clone(), req, opts)
										} else {
											_, err = e.ExecuteStream(ctx, auth.Clone(), req, opts)
										}
										if stopAtBoundary {
											b.StopTimer()
										}
										if !errors.Is(err, errCodexPreparationCaptured) || capture.count != i+1 {
											b.Fatalf("expected one boundary capture: %v, count=%d", err, capture.count)
										}
									}
								})
							}
						})
					}
				})
			}
		})
	}
}

// WS measures its real production prepare function, including translator and
// binding. TwoCreates includes both full-context business preparations using the
// same ephemeral session; it does not simulate network handshake or claim a
// previous_response_id continuation. Public deployment covers actual continuation.
func BenchmarkCodexWebsocketPreparation(b *testing.B) {
	logger := log.StandardLogger()
	previousLevel, previousOutput := logger.GetLevel(), logger.Out
	logger.SetLevel(log.InfoLevel)
	logger.SetOutput(io.Discard)
	b.Cleanup(func() { logger.SetLevel(previousLevel); logger.SetOutput(previousOutput) })
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, shape := range []string{"Small", "History64", "Tools32"} {
			for _, turns := range []string{"First", "TwoCreates"} {
				b.Run(string(mode)+"/"+shape+"/"+turns, func(b *testing.B) {
					e := NewCodexWebsocketsExecutor(codexPreparationConfig(mode))
					auth := codexPreparationAuth()
					req, template := codexPreparationFixture(shape)
					ctx := core.WithDownstreamWebsocket(context.Background())
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						current := auth.Clone()
						sess := newEphemeralCodexWebsocketSession()
						opts := template
						opts.Headers = template.Headers.Clone()
						prepared, err := e.prepareCodexWebsocketStream(ctx, current, req, opts, sess)
						if err != nil || len(prepared.clientBody) == 0 {
							b.Fatalf("first preparation: %v", err)
						}
						if turns == "TwoCreates" {
							opts.Headers = template.Headers.Clone()
							opts.Headers.Set("Thread-Id", "second-frame-thread")
							_, err = e.prepareCodexWebsocketStream(ctx, current, req, opts, sess)
							if err != nil {
								b.Fatalf("second preparation: %v", err)
							}
						}
					}
				})
			}
		}
	}
}

// The harness guard checks that real translation/finalization reached the
// transport boundary, rather than accepting an early failure as a fast result.
func TestCodexExecutorPreparationBenchmarkBoundary(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, shape := range []string{"Small", "History64", "Tools32", "Chat"} {
			for _, stream := range []bool{false, true} {
				t.Run(string(mode)+"/"+shape+"/"+strconv.FormatBool(stream), func(t *testing.T) {
					req, opts := codexPreparationFixture(shape)
					original := bytes.Clone(req.Payload)
					capture := &codexPreparationCapture{record: true}
					ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", http.RoundTripper(capture))
					e := NewCodexExecutor(codexPreparationConfig(mode))
					var err error
					if stream {
						_, err = e.ExecuteStream(ctx, codexPreparationAuth(), req, opts)
					} else {
						_, err = e.Execute(ctx, codexPreparationAuth(), req, opts)
					}
					if !errors.Is(err, errCodexPreparationCaptured) || capture.count != 1 {
						t.Fatalf("did not reach boundary once: %v, %d", err, capture.count)
					}
					if !bytes.Equal(original, req.Payload) || ojson.GetBytes(capture.body, "instructions").String() != "operator-final" || ojson.GetBytes(capture.body, "audit.#").Int() != 1 {
						t.Fatal("input ownership or final rules changed")
					}
					if ojson.GetBytes(capture.body, "messages").Exists() || !ojson.GetBytes(capture.body, "input").Exists() {
						t.Fatal("real input translation was not exercised")
					}
					if mode == config.CodexConvergenceDevice && capture.headers.Get("Chatgpt-Account-Id") != "account-A" {
						t.Fatal("actual OAuth account header missing")
					}
					if mode == config.CodexConvergenceDevice && shape != "Chat" && ojson.GetBytes(capture.body, "client_metadata.session_id").String() != codexIdentityDeviceMappedUUID {
						t.Fatal("body projection did not match the independent account vector")
					}
					identity := helps.CodexIdentityFromContext(capture.context)
					if (identity != nil) != (mode == config.CodexConvergenceDevice) {
						t.Fatal("actual transport context does not match selected mode")
					}
					if errFinal := helps.CheckCodexIdentityFinalHeaders(capture.context, capture.headers); errFinal != nil {
						t.Fatal(errFinal)
					}
				})
			}
		}
	}
}

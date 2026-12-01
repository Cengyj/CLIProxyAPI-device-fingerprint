package executor

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Run compiled baseline/candidate binaries sequentially with -test.cpu=2.
// Eight workers exercise local transport reuse; this is not an upstream capacity test.
func BenchmarkCodexConvergenceConcurrentHTTP(b *testing.B) {
	for _, mode := range []string{"off", "device", "session", "full", "api-key"} {
		for _, shape := range []string{"small", "large", "long-session", "fallback"} {
			b.Run(mode+"/"+shape, func(b *testing.B) {
				var connections, attempts atomic.Int64
				peer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					attempts.Add(1)
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						b.Error(err)
						return
					}
					if r.Header.Get("Content-Encoding") == "zstd" {
						w.WriteHeader(http.StatusUnsupportedMediaType)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: "+codexCompletedEventBody+"\n\n")
				}))
				peer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
					if state == http.StateNew {
						connections.Add(1)
					}
				}
				peer.Start()
				defer peer.Close()
				destination, err := url.Parse(peer.URL)
				if err != nil {
					b.Fatal(err)
				}
				wire := &http.Transport{MaxIdleConnsPerHost: 16}
				defer wire.CloseIdleConnections()
				rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					mapped := req.Clone(req.Context())
					mapped.URL.Scheme, mapped.URL.Host, mapped.Host = destination.Scheme, destination.Host, destination.Host
					return wire.RoundTrip(mapped)
				})
				ctx := context.WithValue(b.Context(), "cliproxy.roundtripper", rt)
				cfg := codexCompressionConfig()
				cfg.Codex.UpstreamRequestCompression = shape == "fallback"
				cfg.Codex.DeviceFingerprintMode = mode
				if mode == "api-key" {
					cfg.Codex.DeviceFingerprintMode = "full"
				}
				exec := NewCodexExecutor(cfg)
				auth := fingerprintHTTPAuth("https://chatgpt.com/backend-api/codex")
				auth.Metadata["plan_type"] = "plus"
				if mode == "api-key" {
					auth.Attributes["api_key"] = "benchmark-key"
				}
				manager := coreauth.NewManager(nil, nil, nil)
				auth, err = manager.Register(ctx, auth)
				if err != nil {
					b.Fatal(err)
				}
				doc := ojson.NewDocString(`{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}}`)
				input := strings.Repeat("a", 128)
				if shape == "large" {
					input = strings.Repeat("a", 128<<10)
				}
				if shape == "fallback" {
					input = strings.Repeat("compressible ", 1000)
				}
				_ = doc.Set("input", input)
				if shape == "long-session" {
					messages := make([]map[string]string, 64)
					for i := range messages {
						role := "user"
						if i%2 != 0 {
							role = "assistant"
						}
						messages[i] = map[string]string{"role": role, "content": strings.Repeat("history ", 64)}
					}
					_ = doc.Set("input", messages)
				}
				req := core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}
				opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"root"}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "benchmark-caller"}}
				samples := make([]int64, b.N)
				var sampleIndex atomic.Int64
				b.SetParallelism(4)
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					// Manager dispatch normally supplies a per-attempt Auth snapshot.
					selected := auth.Clone()
					for pb.Next() {
						started := time.Now()
						_, err := exec.Execute(ctx, selected, req, opts)
						samples[sampleIndex.Add(1)-1] = time.Since(started).Nanoseconds()
						if err != nil {
							b.Error(err)
						}
					}
				})
				b.StopTimer()
				want := int64(b.N)
				if shape == "fallback" && mode != "api-key" {
					want *= 2
				}
				if attempts.Load() != want {
					b.Fatalf("received %d attempts, want %d", attempts.Load(), want)
				}
				slices.Sort(samples)
				for percentile, label := range map[int]string{50: "p50-us", 95: "p95-us", 99: "p99-us"} {
					b.ReportMetric(float64(samples[(len(samples)*percentile+99)/100-1])/1e3, label)
				}
				var memory runtime.MemStats
				runtime.ReadMemStats(&memory)
				b.ReportMetric(float64(memory.HeapAlloc)/(1<<20), "end-heap-MiB")
				b.ReportMetric(float64(connections.Load()), "connections")
				b.ReportMetric(float64(attempts.Load()), "attempts")
			})
		}
	}
}

// Cancellation starts only after a real upstream event has reached each client.
// Count both dispatches and released peer requests so a fast local return cannot
// hide a retained connection or a duplicate send.
func BenchmarkCodexConvergenceConcurrentCancel(b *testing.B) {
	for _, mode := range []string{"off", "device", "session", "full", "api-key"} {
		b.Run(mode, func(b *testing.B) {
			var attempts, released, connections atomic.Int64
			peer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"cancel-response\",\"output\":[]}}\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				released.Add(1)
			}))
			peer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			peer.Start()
			defer peer.Close()
			destination, _ := url.Parse(peer.URL)
			wire := &http.Transport{MaxIdleConnsPerHost: 16}
			defer wire.CloseIdleConnections()
			rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				mapped := req.Clone(req.Context())
				mapped.URL.Scheme, mapped.URL.Host, mapped.Host = destination.Scheme, destination.Host, destination.Host
				return wire.RoundTrip(mapped)
			})
			ctx := context.WithValue(b.Context(), "cliproxy.roundtripper", rt)
			cfg := codexCompressionConfig()
			cfg.Codex.UpstreamRequestCompression = false
			cfg.Codex.DeviceFingerprintMode = mode
			auth := fingerprintHTTPAuth("https://chatgpt.com/backend-api/codex")
			auth.Metadata["plan_type"] = "plus"
			if mode == "api-key" {
				cfg.Codex.DeviceFingerprintMode = "full"
				auth.Attributes["api_key"] = "benchmark-key"
			}
			manager := coreauth.NewManager(nil, nil, nil)
			var err error
			auth, err = manager.Register(ctx, auth)
			if err != nil {
				b.Fatal(err)
			}
			exec := NewCodexExecutor(cfg)
			doc := ojson.NewDocString(`{"client_metadata":{"session_id":"cancel-root"}}`)
			_ = doc.Set("input", strings.Repeat("long input ", 12000))
			req := core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Metadata: map[string]any{core.CallerScopeMetadataKey: "benchmark-caller"}}
			samples := make([]int64, b.N)
			var index atomic.Int64
			b.SetParallelism(4)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				selected := auth.Clone()
				for pb.Next() {
					call, cancel := context.WithTimeout(ctx, 5*time.Second)
					stream, err := exec.ExecuteStream(call, selected, req, opts)
					if err != nil {
						cancel()
						b.Error(err)
						continue
					}
					chunk, ok := <-stream.Chunks
					if !ok || chunk.Err != nil || len(chunk.Payload) == 0 {
						b.Errorf("missing actual upstream event: ok=%t err=%v", ok, chunk.Err)
					}
					started := time.Now()
					cancel()
					for range stream.Chunks {
					}
					samples[index.Add(1)-1] = time.Since(started).Nanoseconds()
				}
			})
			b.StopTimer()
			deadline := time.Now().Add(time.Second)
			for released.Load() < int64(b.N) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if attempts.Load() != int64(b.N) || released.Load() != int64(b.N) {
				b.Fatalf("attempts=%d released=%d want=%d", attempts.Load(), released.Load(), b.N)
			}
			slices.Sort(samples)
			for percentile, label := range map[int]string{50: "cancel-p50-us", 95: "cancel-p95-us", 99: "cancel-p99-us"} {
				b.ReportMetric(float64(samples[(len(samples)*percentile+99)/100-1])/1e3, label)
			}
			b.ReportMetric(float64(attempts.Load()), "attempts")
			b.ReportMetric(float64(released.Load()), "released")
			b.ReportMetric(float64(connections.Load()), "connections")
		})
	}
}

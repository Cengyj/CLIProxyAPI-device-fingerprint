package executor

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Exercise the complete HTTP executor, the transport and the receiving socket.
// Fixed loop counts allow the same workload to be rerun against a source snapshot.
func BenchmarkCodexSessionHTTPReceiver(b *testing.B) {
	for _, mode := range []string{"off", "device", "session", "full"} {
		for _, path := range []string{"plain", "fallback"} {
			b.Run(mode+"/"+path, func(b *testing.B) {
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
				wire := &http.Transport{}
				defer wire.CloseIdleConnections()
				rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					mapped := req.Clone(req.Context())
					mapped.URL.Scheme, mapped.URL.Host, mapped.Host = destination.Scheme, destination.Host, destination.Host
					return wire.RoundTrip(mapped)
				})
				ctx := context.WithValue(b.Context(), "cliproxy.roundtripper", rt)
				cfg := codexCompressionConfig()
				cfg.Codex.UpstreamRequestCompression = path == "fallback"
				cfg.Codex.DeviceFingerprintMode = mode
				exec := NewCodexExecutor(cfg)
				auth := fingerprintHTTPAuth("https://chatgpt.com/backend-api/codex")
				auth.Metadata["plan_type"] = "plus"
				doc := ojson.NewDocString(fingerprintHTTPBody)
				_ = doc.Set("input", strings.Repeat("compressible ", 1000))
				req := core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}
				opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"header-root"}, "X-Codex-Turn-Metadata": {`{"turn_id":"benchmark"}`}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "benchmark-caller"}}
				samples := make([]int64, b.N)
				b.ReportAllocs()
				b.ResetTimer()
				for i := range b.N {
					started := time.Now()
					if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
						b.Fatal(err)
					}
					samples[i] = time.Since(started).Nanoseconds()
				}
				b.StopTimer()
				slices.Sort(samples)
				want := int64(b.N)
				if path == "fallback" {
					want *= 2
				}
				if attempts.Load() != want {
					b.Fatalf("received %d attempts, want %d", attempts.Load(), want)
				}
				for percentile, label := range map[int]string{50: "p50-us", 95: "p95-us", 99: "p99-us"} {
					b.ReportMetric(float64(samples[(len(samples)*percentile+99)/100-1])/1e3, label)
				}
				b.ReportMetric(float64(connections.Load()), "connections")
				b.ReportMetric(float64(attempts.Load()), "attempts")
			})
		}
	}
}

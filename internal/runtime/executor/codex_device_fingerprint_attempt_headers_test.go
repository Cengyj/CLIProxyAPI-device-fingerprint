package executor

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexDeviceFingerprintOperatorSessionHeadersOnWire(t *testing.T) {
	for _, route := range []string{"http", "sse", "compact", "ws-stream"} {
		for _, override := range []string{"credential", "model"} {
			t.Run(route+"/"+override, func(t *testing.T) {
				const model = "operator-session-headers"
				wantSession := "client-approved-session"
				if override == "model" {
					wantSession = "model-session"
					registry.GetGlobalRegistry().RegisterClient(t.Name(), "codex", []*registry.ModelInfo{
						{ID: model, Type: "codex", Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Session-Id": wantSession}}},
					})
					t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(t.Name()) })
				}
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
				opts := managedInstructionsOptions(t)
				opts.Headers.Set("X-Approved-Session", "client-approved-session")
				req := core.Request{Model: model, Payload: []byte(`{"model":"operator-session-headers","input":[]}`)}
				attrs := map[string]string{
					"header:Session_id": "$X-Approved-Session", "header:Thread-Id": "operator-thread",
					"header:X-Codex-Window-Id": "operator-window",
				}
				var headers http.Header
				if route == "ws-stream" {
					peer, frames, _ := newCodexDeviceWSServer(t)
					exec := NewCodexWebsocketsExecutor(cfg)
					defer exec.CloseExecutionSession(t.Name())
					auth := codexDeviceWSAuth(peer.URL)
					for name, value := range attrs {
						auth.Attributes[name] = value
					}
					result, err := exec.ExecuteStream(t.Context(), auth, req, opts)
					if err != nil {
						t.Fatal(err)
					}
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatal(chunk.Err)
						}
					}
					headers = (<-frames).headers
				} else {
					if route == "compact" {
						opts.Alt = "responses/compact"
					}
					peer, frames := fingerprintHTTPServer(t, false)
					auth := fingerprintHTTPAuth(peer.URL)
					for name, value := range attrs {
						auth.Attributes[name] = value
					}
					fingerprintRunHTTP(t, t.Context(), NewCodexExecutor(cfg), auth, req, opts, route == "sse")
					headers = (<-frames).headers
				}
				got := append(slices.Clone(headers.Values("Session-Id")), headers.Values("Session_id")...)
				if !slices.Equal(got, []string{wantSession}) || headers.Get("Thread-Id") != "operator-thread" ||
					headers.Get("X-Codex-Window-Id") != "operator-window" {
					t.Fatalf("operator headers on wire: session %q, thread %q, window %q", got, headers.Get("Thread-Id"), headers.Get("X-Codex-Window-Id"))
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintWebsocketHeadersUseSelectedAttempt(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", mode, stream), func(t *testing.T) {
				peer, frames, _ := newCodexDeviceWSServer(t)
				e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{
					DeviceFingerprintMode: mode,
				}})
				e.store = &codexWebsocketSessionStore{}
				defer e.CloseExecutionSession(t.Name())
				opts := managedInstructionsOptions(t)
				opts.Headers.Set("X-Codex-Turn-Metadata", `{"installation_id":"client","turn_id":"keep"}`)
				stale := helps.CodexDevicePolicy{Enabled: true, ID: codexDeviceTestB, SIWC: true}
				ctx := helps.WithCodexDevicePolicy(t.Context(), stale)
				if err := runCodexDeviceWSTurn(t, e, ctx, codexDeviceWSAuth(peer.URL), opts,
					`{"input":[],"client_metadata":{"x-codex-installation-id":"client"}}`, stream); err != nil {
					t.Fatal(err)
				}
				frame := <-frames
				want, wantHeader := "client", ""
				if mode == "device" {
					want, wantHeader = codexDeviceTestA, codexDeviceTestA
				}
				turn := frame.headers.Get("X-Codex-Turn-Metadata")
				if ojson.GetBytes(frame.body, "client_metadata.x-codex-installation-id").String() != want ||
					frame.headers.Get("X-Codex-Installation-Id") != wantHeader || ojson.Get(turn, "installation_id").String() != want ||
					ojson.Get(turn, "turn_id").String() != "keep" {
					t.Fatalf("wrong attempt on wire: body=%s, installation=%q, turn=%s", frame.body, frame.headers.Get("X-Codex-Installation-Id"), turn)
				}
			})
		}
	}
}

func BenchmarkCodexDeviceFingerprintWebsocketPreparation(b *testing.B) {
	for _, mode := range []string{"off", "device"} {
		b.Run(mode, func(b *testing.B) {
			e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{
				DeviceFingerprintMode: mode,
			}})
			auth := codexDeviceWSAuth("http://127.0.0.1")
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{
				"Session-Id": {"bench-session"}, "X-Codex-Turn-Metadata": {`{"installation_id":"client","turn_id":"keep"}`},
			}}
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":[],"client_metadata":{"x-codex-installation-id":"client"}}`)}
			b.ReportAllocs()
			for b.Loop() {
				result, err := e.prepareCodexWebsocketStream(b.Context(), auth, req, opts)
				if err != nil || result.wsHeaders.Get("Authorization") == "" {
					b.Fatal("unexpected preparation result", err)
				}
			}
		})
	}
}

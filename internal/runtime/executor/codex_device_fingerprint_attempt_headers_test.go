package executor

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexDeviceFingerprintWebsocketHeadersUseSelectedAttempt(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", mode, stream), func(t *testing.T) {
				peer, frames, _ := newCodexDeviceWSServer(t)
				inject := true
				e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{
					DeviceFingerprintMode: mode, DeviceFingerprintInjectMissing: &inject,
				}})
				e.store = &codexWebsocketSessionStore{}
				defer e.CloseExecutionSession(t.Name())
				opts := managedInstructionsOptions(t)
				opts.Headers.Set("X-Codex-Turn-Metadata", `{"installation_id":"client","turn_id":"keep"}`)
				stale := helps.CodexDevicePolicy{Enabled: true, ID: codexDeviceTestB, SIWC: true, InjectMissing: true}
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
	for _, mode := range []string{"off", "device", "inject"} {
		b.Run(mode, func(b *testing.B) {
			inject := mode == "inject"
			policy := mode
			if inject {
				policy = "device"
			}
			e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{
				DeviceFingerprintMode: policy, DeviceFingerprintInjectMissing: &inject,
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

package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func codexIdentityFallbackPayload(t *testing.T, cache any, previous string) []byte {
	t.Helper()
	doc := ojson.NewDocString(`{"type":"response.create","model":"gpt-5.4","input":"continue the same conversation"}`)
	if errSet := doc.Set("prompt_cache_key", cache); errSet != nil {
		t.Fatal(errSet)
	}
	if previous != "" {
		if errSet := doc.Set("previous_response_id", previous); errSet != nil {
			t.Fatal(errSet)
		}
	}
	return doc.Bytes()
}

func runCodexIdentityFallback(t *testing.T, exec *CodexWebsocketsExecutor, ctx context.Context, auth *cliproxyauth.Auth, payload []byte, opts core.Options, stream bool) ([]byte, error) {
	t.Helper()
	req := core.Request{Model: "gpt-5.4", Payload: payload}
	if !stream {
		response, errExecute := exec.Execute(ctx, auth, req, opts)
		return response.Payload, errExecute
	}
	response, errExecute := exec.ExecuteStream(ctx, auth, req, opts)
	if errExecute != nil {
		return nil, errExecute
	}
	var output []byte
	var terminalErr error
	for chunk := range response.Chunks {
		if chunk.Err != nil && terminalErr == nil {
			terminalErr = chunk.Err
		}
		output = append(output, chunk.Payload...)
	}
	return output, terminalErr
}

func TestCodexIdentityDeviceWebsocketFallbackSessionReuse(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, cache := range []struct {
			name  string
			value any
		}{{name: "null", value: nil}, {name: "empty", value: ""}} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", mode, cache.name, stream), func(t *testing.T) {
					testCodexIdentityFallbackReuse(t, mode, cache.value, stream, false)
				})
			}
		}
	}
}

func TestCodexIdentityDeviceWebsocketFallbackWithoutCloaking(t *testing.T) {
	for _, cache := range []struct {
		name  string
		value any
	}{{name: "null", value: nil}, {name: "empty", value: ""}} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", cache.name, stream), func(t *testing.T) {
				testCodexIdentityFallbackReuse(t, config.CodexConvergenceDevice, cache.value, stream, true)
			})
		}
	}
}

func testCodexIdentityFallbackReuse(t *testing.T, mode config.CodexConvergenceMode, cache any, stream, disableCloaking bool) {
	t.Helper()
	receiver := newCodexIdentityInstructionReceiver(t)
	cfg := codexIdentityIntegrationConfig()
	cfg.Codex.IdentityConvergence.Mode = mode
	cfg.Codex.DisableCodexCloaking = disableCloaking
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexIdentityIntegrationAuth(receiver.server.URL)
	ctx := core.WithDownstreamWebsocket(t.Context())
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
		Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
	firstOutput, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, cache, ""), opts, stream)
	if errFirst != nil {
		t.Fatal(errFirst)
	}
	first := <-receiver.frames
	id, errID := uuid.Parse(first.headers.Get("Session_id"))
	if errID != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		t.Fatalf("first handshake fallback is not UUIDv4: %q", first.headers.Get("Session_id"))
	}
	if !bytes.Contains(firstOutput, []byte(first.responseID)) || ojson.GetBytes(first.body, "client_metadata").Exists() {
		t.Fatalf("first response lost its terminal or synthesized identity metadata: output=%s body=%s", firstOutput, first.body)
	}
	secondOutput, errSecond := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, cache, first.responseID), opts, stream)
	t.Logf("first_handshake_session=%q handshakes=%d frames=%d second_error=%v replay_required=%t", first.headers.Get("Session_id"), receiver.handshakes.Load(), receiver.modelFrames.Load(), errSecond, core.IsUpstreamWebsocketReplayRequired(errSecond))
	if errSecond != nil {
		t.Errorf("unchanged connection without client session/cache must reuse its sent fallback Session_id: %v", errSecond)
	} else {
		second := <-receiver.frames
		if second.connection != first.connection || second.headers.Get("Session_id") != first.headers.Get("Session_id") || !bytes.Contains(secondOutput, []byte(second.responseID)) {
			t.Errorf("successor did not finish on the original handshake: first=%q second=%q output=%s", first.headers.Get("Session_id"), second.headers.Get("Session_id"), secondOutput)
		}
		if ojson.GetBytes(second.body, "client_metadata").Exists() {
			t.Errorf("connection fallback leaked into body metadata: %s", second.body)
		}
	}
	if receiver.handshakes.Load() != 1 || receiver.modelFrames.Load() != 2 || receiver.httpRequests.Load() != 0 || receiver.historyRejections.Load() != 0 {
		t.Errorf("want one WS handshake, two owned creates and no HTTP fallback: handshakes=%d frames=%d http=%d history_rejections=%d", receiver.handshakes.Load(), receiver.modelFrames.Load(), receiver.httpRequests.Load(), receiver.historyRejections.Load())
	}
}

func TestCodexIdentityDeviceDuplexFallbackSessionReuse(t *testing.T) {
	for _, cache := range []struct {
		name  string
		value any
	}{{name: "null", value: nil}, {name: "empty", value: ""}} {
		t.Run(cache.name, func(t *testing.T) {
			initial := codexIdentityFallbackPayload(t, cache.value, "")
			next := ojson.NewDoc(codexIdentityFallbackPayload(t, cache.value, "binding-r1"))
			if errSet := next.SetRaw("input", `[{"role":"user","content":"continue the same conversation"}]`); errSet != nil {
				t.Fatal(errSet)
			}
			if errSet := next.Set("event_id", "fallback-successor"); errSet != nil {
				t.Fatal(errSet)
			}
			// No client header or frame identity exists. The outgoing handshake
			// fallback is connection state and must not become a fresh turn input.
			testCodexIdentityDeviceSteerBinding(t, initial, next.Bytes(), core.Options{}, false)
		})
	}
}

func TestCodexIdentityDeviceWebsocketFallbackDoesNotAdoptClientSource(t *testing.T) {
	for _, source := range []string{"header", "frame_session", "explicit_cache"} {
		for _, stream := range []bool{false, true} {
			for _, disableCloaking := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/cloaking_disabled=%t", source, stream, disableCloaking), func(t *testing.T) {
					receiver := newCodexIdentityInstructionReceiver(t)
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.DisableCodexCloaking = disableCloaking
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := codexIdentityIntegrationAuth(receiver.server.URL)
					ctx := core.WithDownstreamWebsocket(t.Context())
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
						Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					firstPayload := ojson.NewDoc(codexIdentityFallbackPayload(t, nil, ""))
					switch source {
					case "header":
						opts.Headers.Set("Session-Id", codexIdentityOriginalUUID)
					case "frame_session":
						if errSet := firstPayload.Set("client_metadata.session_id", codexIdentityOriginalUUID); errSet != nil {
							t.Fatal(errSet)
						}
					case "explicit_cache":
						if errSet := firstPayload.Set("prompt_cache_key", codexIdentityOriginalUUID); errSet != nil {
							t.Fatal(errSet)
						}
					}
					if _, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, firstPayload.Bytes(), opts, stream); errFirst != nil {
						t.Fatal(errFirst)
					}
					first := <-receiver.frames
					if source == "frame_session" {
						fallback, errID := uuid.Parse(first.headers.Get("Session_id"))
						if errID != nil || fallback.Version() != 4 || fallback.Variant() != uuid.RFC4122 || first.headers.Get("Session-Id") != "" {
							t.Fatalf("frame metadata became a handshake identity source: headers=%v", first.headers)
						}
						if got := ojson.GetBytes(first.body, "client_metadata.session_id").String(); got != codexIdentityDeviceMappedUUID {
							t.Fatalf("device did not map the frame independently of fallback headers: %q", got)
						}
					} else if first.headers.Get("Session_id") != codexIdentityDeviceMappedUUID {
						t.Fatalf("first request did not establish its explicit session source: %q", first.headers.Get("Session_id"))
					}
					opts.Headers = http.Header{}
					secondOutput, errSecond := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, nil, first.responseID), opts, stream)
					wantFrames := int32(1)
					if source == "frame_session" || source == "explicit_cache" {
						// Neither body metadata nor cache can rewrite an already sent handshake.
						wantFrames = 2
						if errSecond != nil {
							t.Fatalf("body-only source removal changed the connection binding: %v", errSecond)
						}
						second := <-receiver.frames
						if second.connection != first.connection || second.headers.Get("Session_id") != first.headers.Get("Session_id") || !bytes.Contains(secondOutput, []byte(second.responseID)) || ojson.GetBytes(second.body, "client_metadata").Exists() {
							t.Errorf("body-only metadata removal lost the owned continuation or restored metadata: first=%q second=%q output=%s body=%s", first.headers.Get("Session_id"), second.headers.Get("Session_id"), secondOutput, second.body)
						}
						if cache := ojson.GetBytes(second.body, "prompt_cache_key"); cache.Raw != "null" {
							t.Errorf("retaining the handshake restored the cleared frame cache: %s", second.body)
						}
					} else if !core.IsUpstreamWebsocketReplayRequired(errSecond) {
						t.Errorf("removing explicit %s must not adopt its previous value as a generated fallback: %v", source, errSecond)
					}
					if receiver.handshakes.Load() != 1 || receiver.modelFrames.Load() != wantFrames || receiver.httpRequests.Load() != 0 || receiver.historyRejections.Load() != 0 {
						t.Errorf("source removal changed its expected connection boundary: handshakes=%d frames=%d want_frames=%d http=%d history_rejections=%d", receiver.handshakes.Load(), receiver.modelFrames.Load(), wantFrames, receiver.httpRequests.Load(), receiver.historyRejections.Load())
					}
				})
			}
		}
	}
}

func TestCodexIdentityDeviceWebsocketFallbackOwnerAndTargetBoundary(t *testing.T) {
	for _, change := range []string{"token_only", "account", "user", "credential_mode_off", "config_mode_off", "base_url", "proxy_url"} {
		for _, stream := range []bool{false, true} {
			for _, initialCache := range []any{nil, codexIdentityOriginalUUID} {
				t.Run(fmt.Sprintf("%s/stream=%t/initial_cache=%v", change, stream, initialCache), func(t *testing.T) {
					receiver := newCodexIdentityInstructionReceiver(t)
					otherReceiver := newCodexIdentityInstructionReceiver(t)
					proxy, connects := newCodexIdentityInstructionProxy(t)
					otherProxy, otherConnects := newCodexIdentityInstructionProxy(t)
					cfg := codexIdentityIntegrationConfig()
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := codexIdentityIntegrationAuth(receiver.server.URL)
					auth.ProxyURL = proxy.URL
					ctx := core.WithDownstreamWebsocket(t.Context())
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
						Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					if _, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, initialCache, ""), opts, stream); errFirst != nil {
						t.Fatal(errFirst)
					}
					first := <-receiver.frames
					changed := auth.Clone()
					nextExecutor := exec
					switch change {
					case "token_only":
						changed.Metadata["access_token"] = "rotated-token-same-owner"
					case "account":
						changed.Metadata["account_id"] = "account-B"
					case "user":
						changed.Metadata["chatgpt_user_id"] = "user-B"
					case "credential_mode_off":
						changed.Metadata[config.CodexConvergenceMetadataKey] = "off"
					case "config_mode_off":
						nextConfig := codexIdentityIntegrationConfig()
						nextConfig.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
						nextExecutor = NewCodexWebsocketsExecutor(nextConfig)
						nextExecutor.store = exec.store
					case "base_url":
						changed.Attributes["base_url"] = otherReceiver.server.URL
					case "proxy_url":
						changed.ProxyURL = otherProxy.URL
					}
					secondOutput, errSecond := runCodexIdentityFallback(t, nextExecutor, ctx, changed, codexIdentityFallbackPayload(t, nil, first.responseID), opts, stream)
					wantFrames := int32(1)
					if change == "token_only" {
						wantFrames = 2
						if errSecond != nil {
							t.Errorf("token rotation must retain the existing handshake and owner: %v", errSecond)
						} else {
							second := <-receiver.frames
							if second.connection != first.connection || second.headers.Get("Session_id") != first.headers.Get("Session_id") || !bytes.Contains(secondOutput, []byte(second.responseID)) {
								t.Errorf("token-only change lost the bound fallback or completed response: %s", secondOutput)
							}
						}
					} else if !core.IsUpstreamWebsocketReplayRequired(errSecond) {
						t.Errorf("changed %s must reject continuation on the old connection: %v", change, errSecond)
					}
					if receiver.handshakes.Load() != 1 || receiver.modelFrames.Load() != wantFrames || receiver.httpRequests.Load() != 0 || otherReceiver.handshakes.Load() != 0 || otherReceiver.modelFrames.Load() != 0 || connects.Load() != 1 || otherConnects.Load() != 0 {
						t.Errorf("changed boundary escaped before rejection: old_handshakes=%d old_frames=%d new_handshakes=%d new_frames=%d old_proxy=%d new_proxy=%d", receiver.handshakes.Load(), receiver.modelFrames.Load(), otherReceiver.handshakes.Load(), otherReceiver.modelFrames.Load(), connects.Load(), otherConnects.Load())
					}
				})
			}
		}
	}
}

func TestCodexIdentityDeviceWebsocketFallbackReconnect(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			receiver := newCodexIdentityInstructionReceiver(t)
			exec := NewCodexWebsocketsExecutor(codexIdentityIntegrationConfig())
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			auth := codexIdentityIntegrationAuth(receiver.server.URL)
			ctx := core.WithDownstreamWebsocket(t.Context())
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
				Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
			if _, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, nil, ""), opts, stream); errFirst != nil {
				t.Fatal(errFirst)
			}
			first := <-receiver.frames
			exec.CloseExecutionSession(t.Name())
			if _, errSecond := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, nil, ""), opts, stream); errSecond != nil {
				t.Fatal(errSecond)
			}
			second := <-receiver.frames
			id, errID := uuid.Parse(second.headers.Get("Session_id"))
			if errID != nil || id.Version() != 4 || second.connection == first.connection || second.headers.Get("Session_id") == first.headers.Get("Session_id") || receiver.handshakes.Load() != 2 || receiver.modelFrames.Load() != 2 {
				t.Errorf("new connection inherited a stale fallback: first=%q second=%q handshakes=%d frames=%d", first.headers.Get("Session_id"), second.headers.Get("Session_id"), receiver.handshakes.Load(), receiver.modelFrames.Load())
			}
		})
	}
}

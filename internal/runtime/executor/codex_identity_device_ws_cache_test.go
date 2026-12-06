package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityDeviceWebsocketFrameCacheIsNotHandshake(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, initial := range []any{nil, codexIdentityOriginalUUID} {
			for _, disableCloaking := range []bool{false, true} {
				t.Run(fmt.Sprintf("stream=%t/initial=%v/cloaking_disabled=%t", stream, initial, disableCloaking), func(t *testing.T) {
					receiver := newCodexIdentityInstructionReceiver(t)
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.DisableCodexCloaking = disableCloaking
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"filter_cache": true}}}}, Params: []string{"prompt_cache_key"}}}
					exec := NewCodexWebsocketsExecutor(cfg)
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := codexIdentityIntegrationAuth(receiver.server.URL)
					ctx := core.WithDownstreamWebsocket(t.Context())
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
						Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					var first codexIdentityInstructionFrame
					previous := ""
					steps := []struct {
						name   string
						cache  any
						remove bool
						filter bool
						want   string
					}{
						{name: "initial", cache: initial},
						{name: "clear_null", cache: nil, want: "null"},
						{name: "new_value", cache: "user-cache-key", want: `"` + codexIdentityDeviceCacheKey + `"`},
						{name: "empty", cache: "", want: `""`},
						{name: "absent", remove: true},
						{name: "filter", cache: codexIdentityOriginalUUID, filter: true},
						{name: "restore_value", cache: codexIdentityOriginalUUID, want: `"` + codexIdentityDeviceMappedUUID + `"`},
					}
					for index, step := range steps {
						doc := ojson.NewDoc(codexIdentityFallbackPayload(t, step.cache, previous))
						if step.remove {
							_ = doc.Delete("prompt_cache_key")
						}
						if step.filter {
							_ = doc.Set("filter_cache", true)
						}
						payload := doc.Bytes()
						original := bytes.Clone(payload)
						output, errExecute := runCodexIdentityFallback(t, exec, ctx, auth, payload, opts, stream)
						if errExecute != nil {
							t.Fatalf("%s: %v", step.name, errExecute)
						}
						frame := <-receiver.frames
						if !bytes.Equal(payload, original) || !bytes.Contains(output, []byte(frame.responseID)) {
							t.Fatalf("%s: caller bytes or terminal changed", step.name)
						}
						if index == 0 {
							first = frame
						} else if frame.connection != first.connection || !reflect.DeepEqual(frame.headers, first.headers) {
							t.Fatalf("%s: frame cache changed actual connection or handshake", step.name)
						}
						cache := ojson.GetBytes(frame.body, "prompt_cache_key")
						switch {
						case step.remove:
							id, errParse := uuid.Parse(cache.String())
							if errParse != nil || id.Version() != 7 || id.Variant() != uuid.RFC4122 {
								t.Fatalf("absent cache must use the current execution source: %s", frame.body)
							}
						case step.filter:
							if cache.Exists() {
								t.Fatalf("final user deletion was restored: %s", frame.body)
							}
						case step.want != "":
							if cache.Raw != step.want {
								t.Fatalf("%s cache=%s want=%s", step.name, cache.Raw, step.want)
							}
						}
						if ojson.GetBytes(frame.body, "audit").Raw != `["once"]` || ojson.GetBytes(frame.body, "client_metadata").Exists() {
							t.Fatalf("%s repeated the final rule or synthesized metadata: %s", step.name, frame.body)
						}
						previous = frame.responseID
					}
					if receiver.handshakes.Load() != 1 || receiver.modelFrames.Load() != int32(len(steps)) || receiver.historyRejections.Load() != 0 || receiver.httpRequests.Load() != 0 {
						t.Fatalf("cache transitions changed routing/history: handshakes=%d frames=%d", receiver.handshakes.Load(), receiver.modelFrames.Load())
					}
				})
			}
		}
	}
}

func TestCodexIdentityDeviceWebsocketCacheCannotHideSourceChange(t *testing.T) {
	for _, field := range []string{"Session-Id", "Session_id", "Thread-Id"} {
		for _, change := range []string{"add", "replace", "delete"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", field, change, stream), func(t *testing.T) {
					receiver := newCodexIdentityInstructionReceiver(t)
					exec := NewCodexWebsocketsExecutor(codexIdentityIntegrationConfig())
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := codexIdentityIntegrationAuth(receiver.server.URL)
					ctx := core.WithDownstreamWebsocket(t.Context())
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
						Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
					// An operator override must not hide a changed original source.
					auth.Attributes["header:"+field] = "operator-connection-binding"
					if change != "add" {
						opts.Headers.Set(field, codexIdentityOriginalUUID)
					}
					if _, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, codexIdentityOriginalUUID, ""), opts, stream); errFirst != nil {
						t.Fatal(errFirst)
					}
					first := <-receiver.frames
					opts.Headers = opts.Headers.Clone()
					if change == "delete" {
						opts.Headers.Del(field)
					} else {
						opts.Headers.Set(field, "different-original-header")
					}
					_, errNext := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, "user-cache-key", first.responseID), opts, stream)
					if !core.IsUpstreamWebsocketReplayRequired(errNext) || receiver.handshakes.Load() != 1 || receiver.modelFrames.Load() != 1 {
						t.Fatalf("changed original identity reached the existing socket: error=%v handshakes=%d frames=%d", errNext, receiver.handshakes.Load(), receiver.modelFrames.Load())
					}
				})
			}
		}
	}
}

func TestCodexIdentityDeviceWebsocketCacheCallerBoundary(t *testing.T) {
	for _, change := range []string{"metadata", "transport_scope", "shadowed_metadata"} {
		t.Run(change, func(t *testing.T) {
			receiver := newCodexIdentityInstructionReceiver(t)
			exec := NewCodexWebsocketsExecutor(codexIdentityIntegrationConfig())
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			auth := codexIdentityIntegrationAuth(receiver.server.URL)
			ctx := core.WithDownstreamWebsocket(t.Context())
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
				Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: "caller-one"}}
			if change != "metadata" {
				caller := "transport-caller-one"
				opts.WebsocketCallerScope = &caller
			}
			if _, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, codexIdentityOriginalUUID, ""), opts, true); errFirst != nil {
				t.Fatal(errFirst)
			}
			first := <-receiver.frames
			if change == "transport_scope" {
				caller := "transport-caller-two"
				opts.WebsocketCallerScope = &caller
			} else {
				opts.Metadata[core.CallerScopeMetadataKey] = "caller-two"
			}
			_, errNext := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, nil, first.responseID), opts, true)
			wantFrames := int32(1)
			if change == "shadowed_metadata" {
				wantFrames = 2
				if errNext != nil {
					t.Fatalf("immutable transport caller should take precedence: %v", errNext)
				}
				second := <-receiver.frames
				if second.connection != first.connection || ojson.GetBytes(second.body, "prompt_cache_key").Raw != "null" {
					t.Fatal("unchanged authenticated caller lost its original connection or cache deletion")
				}
			} else if !core.IsUpstreamWebsocketReplayRequired(errNext) {
				t.Fatalf("changed authenticated caller reused original connection: %v", errNext)
			}
			if receiver.handshakes.Load() != 1 || receiver.modelFrames.Load() != wantFrames {
				t.Fatalf("caller change unexpected wire sends: handshakes=%d frames=%d", receiver.handshakes.Load(), receiver.modelFrames.Load())
			}
		})
	}
}

func TestCodexIdentityDeviceWebsocketCacheCancelThenFreshRoot(t *testing.T) {
	receiver := newCodexIdentityInstructionReceiver(t)
	exec := NewCodexWebsocketsExecutor(codexIdentityIntegrationConfig())
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexIdentityIntegrationAuth(receiver.server.URL)
	ctx := core.WithDownstreamWebsocket(t.Context())
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
		Headers: http.Header{}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
	if _, errFirst := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, codexIdentityOriginalUUID, ""), opts, true); errFirst != nil {
		t.Fatal(errFirst)
	}
	first := <-receiver.frames
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, errCanceled := runCodexIdentityFallback(t, exec, canceled, auth, codexIdentityFallbackPayload(t, nil, first.responseID), opts, true); errCanceled == nil {
		t.Fatal("canceled request unexpectedly completed")
	}
	exec.CloseExecutionSession(t.Name())
	if receiver.modelFrames.Load() != 1 {
		t.Fatalf("canceled frame was sent: %d", receiver.modelFrames.Load())
	}
	if _, errFresh := runCodexIdentityFallback(t, exec, ctx, auth, codexIdentityFallbackPayload(t, nil, ""), opts, true); errFresh != nil {
		t.Fatal(errFresh)
	}
	fresh := <-receiver.frames
	if fresh.connection == first.connection || fresh.headers.Get("Session_id") == first.headers.Get("Session_id") || fresh.headers.Get("Conversation_id") != "" || ojson.GetBytes(fresh.body, "prompt_cache_key").Raw != "null" {
		t.Fatalf("new root inherited retired handshake or restored frame cache: %s", fresh.body)
	}
}

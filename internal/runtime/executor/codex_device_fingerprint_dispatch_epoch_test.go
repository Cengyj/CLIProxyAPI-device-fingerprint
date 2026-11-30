package executor

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Hold a real Manager dispatch at the last boundary before the selected
// executor starts preparation. The local record ID remains enabled throughout
// the subsequent attempt, but now belongs to a different registration.
type heldDeviceDispatch struct {
	coreauth.ProviderExecutor
	before   func(*coreauth.Auth)
	fallback bool
}

func (e *heldDeviceDispatch) Execute(ctx context.Context, auth *coreauth.Auth, req core.Request, opts core.Options) (core.Response, error) {
	e.before(auth)
	return e.ProviderExecutor.Execute(ctx, auth, req, opts)
}

func (e *heldDeviceDispatch) ExecuteStream(ctx context.Context, auth *coreauth.Auth, req core.Request, opts core.Options) (*core.StreamResult, error) {
	if e.fallback {
		return nil, &coreauth.Error{HTTPStatus: 501, Message: "stream unavailable"}
	}
	e.before(auth)
	return e.ProviderExecutor.ExecuteStream(ctx, auth, req, opts)
}

func TestCodexDeviceFingerprintStaleManagerWebsocketDispatch(t *testing.T) {
	for _, route := range []string{"auto", "raw", "verify"} {
		for _, stream := range []bool{false, true} {
			for _, named := range []bool{false, true} {
				if route == "verify" && named {
					continue
				} // VerifyInference supplies its own options.
				t.Run(fmt.Sprintf("%s/stream=%t/named=%t", route, stream, named), func(t *testing.T) {
					peer, frames, connections := newCodexDeviceWSServer(t)
					ctx := t.Context()
					manager := coreauth.NewManager(nil, nil, nil)
					cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
					auto := NewCodexAutoExecutor(cfg)
					auto.wsExec.store = &codexWebsocketSessionStore{}
					exec := &heldDeviceDispatch{ProviderExecutor: auto.wsExec, fallback: route == "verify" && !stream}
					if route == "auto" {
						ctx = core.WithDownstreamWebsocket(ctx)
						exec.ProviderExecutor = auto
					}
					manager.RegisterExecutor(exec)
					record := codexDeviceWSAuth(peer.URL)
					record.ID = t.Name()
					if route == "auto" {
						record.Attributes["websockets"] = "true"
					}
					record.Metadata["access_token"] = "old-synthetic"
					selected, err := manager.Register(ctx, record)
					if err != nil {
						t.Fatal(err)
					}
					models := registry.GetGlobalRegistry()
					publish := func() {
						models.RegisterClient(record.ID, "codex", []*registry.ModelInfo{{ID: "gpt-5.4", Type: "codex"}})
					}
					publish()
					t.Cleanup(func() { models.UnregisterClient(record.ID) })
					t.Cleanup(func() { auto.CloseExecutionSession(coreauth.CloseAllExecutionSessionsID) })
					var nextEpoch uint64
					var once sync.Once
					exec.before = func(active *coreauth.Auth) {
						once.Do(func() {
							if active.RegistrationEpoch != selected.RegistrationEpoch {
								t.Fatal("unexpected selected registration")
							}
							manager.Remove(ctx, record.ID)
							next := codexDeviceWSAuth(peer.URL)
							next.ID = record.ID
							next.Attributes["websockets"] = record.Attributes["websockets"]
							next.Metadata["access_token"] = "new-synthetic"
							added, err := manager.Register(ctx, next)
							if err != nil {
								t.Fatal(err)
							}
							nextEpoch = added.RegistrationEpoch
							publish()
						})
					}
					opts := managedInstructionsOptions(t)
					if !named {
						delete(opts.Metadata, core.ExecutionSessionMetadataKey)
					}
					req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":[]}`)}
					run := func() error {
						if route == "verify" {
							_, err := manager.VerifyInference(ctx, record.ID, req.Model)
							return err
						}
						if !stream {
							_, err := manager.Execute(ctx, []string{"codex"}, req, opts)
							return err
						}
						result, err := manager.ExecuteStream(ctx, []string{"codex"}, req, opts)
						if err != nil {
							return err
						}
						for part := range result.Chunks {
							if part.Err != nil {
								return part.Err
							}
						}
						return nil
					}
					staleErr := run()
					if nextEpoch <= selected.RegistrationEpoch {
						t.Fatal("test did not replace the selected registration", staleErr)
					}
					if staleErr == nil || connections.Load() != 0 || len(frames) != 0 {
						t.Fatalf("old dispatch got err=%v, handshakes=%d frames=%d", staleErr, connections.Load(), len(frames))
					}
					if err := run(); err != nil {
						t.Fatal("new registration:", err)
					}
					if len(frames) != 1 || connections.Load() != 1 {
						t.Fatalf("fresh selection sent %d frames on %d connections", len(frames), connections.Load())
					}
					if got := (<-frames).headers.Get("Authorization"); got != "Bearer new-synthetic" {
						t.Fatalf("unexpected bearer for fresh selection: %q", got)
					}
				})
			}
		}
	}
}

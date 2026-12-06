package auth

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executionregistry"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type indexedImageValidationExecutor struct {
	afterAuthTestExecutor
	cfg          *config.Config
	prepareOff   bool
	prepareCalls atomic.Int32
	plannerCalls atomic.Int32
}

func (e *indexedImageValidationExecutor) UsesCodexConvergence(ctx context.Context, selected *Auth, headers http.Header) bool {
	mode, _ := CodexConvergencePolicy(e.cfg, selected, IsCodexUseSIWCForRequest(ctx, selected, headers))
	return mode == config.CodexConvergenceDevice
}

func (*indexedImageValidationExecutor) ShouldPrepareRequestAuth(*Auth) bool { return true }

func (e *indexedImageValidationExecutor) PrepareRequestAuth(_ context.Context, selected *Auth) (*Auth, error) {
	e.prepareCalls.Add(1)
	prepared := selected.Clone()
	if e.prepareOff {
		prepared.Metadata[config.CodexConvergenceMetadataKey] = "off"
	}
	return prepared, nil
}

func (e *indexedImageValidationExecutor) PlanRequestRoute(_ context.Context, _ *Auth, _ core.Request, opts core.Options, _ bool) (core.Options, error) {
	e.plannerCalls.Add(1)
	return opts, nil
}

func requireIndexedImageRejection(t *testing.T, err error) {
	t.Helper()
	if err == nil || err.Error() != "Invalid request: image is required" || statusCodeFromError(err) != http.StatusBadRequest || !isRequestScopedError(err) || !isRequestStopError(err) || hasUpstreamExecutionAttempt(err) {
		t.Fatalf("error = %v, want the exact local request-scoped image rejection", err)
	}
}

func invokeIndexedImageValidation(t *testing.T, manager *Manager, provider, model string, stream bool, opts core.Options) error {
	t.Helper()
	ctx := codexrequest.WithDeferredImageValidation(t.Context(), "Invalid request: image is required")
	req := core.Request{Model: model, Payload: []byte(`{"prompt":"indexed source"}`)}
	if stream {
		result, errStream := manager.ExecuteStream(ctx, []string{provider}, req, opts)
		if result != nil {
			for chunk := range result.Chunks {
				if errStream == nil {
					errStream = chunk.Err
				}
			}
		}
		return errStream
	}
	_, errExecute := manager.Execute(ctx, []string{provider}, req, opts)
	return errExecute
}

func TestCodexIndexedImageValidationPrecedesPreparation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, branch := range []string{"credential_off", "api_key", "other_provider", "prepared_off"} {
			name := branch + "/http"
			if stream {
				name = branch + "/stream"
			}
			t.Run(name, func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
				provider := "codex"
				if branch == "other_provider" {
					provider = "indexed-other-provider"
				}
				executor := &indexedImageValidationExecutor{afterAuthTestExecutor: afterAuthTestExecutor{id: provider}, cfg: cfg, prepareOff: branch == "prepared_off"}
				manager := NewManager(nil, &FillFirstSelector{}, nil)
				manager.SetConfig(cfg)
				manager.SetRetryConfig(3, 0, 0)
				manager.RegisterExecutor(executor)
				model := t.Name()
				for _, suffix := range []string{"a-selected", "z-device-decoy"} {
					selected := &Auth{ID: t.Name() + "/" + suffix, Provider: provider, Status: StatusActive, Metadata: map[string]any{
						"access_token": "fixture", "account_id": "fixture-owner", config.CodexConvergenceMetadataKey: "device",
						"request_scoped_errors": []config.RequestScopedErrorRule{{Status: 400, Match: []string{"image is required"}, Action: "continue"}},
					}}
					if suffix == "a-selected" {
						switch branch {
						case "credential_off":
							selected.Metadata[config.CodexConvergenceMetadataKey] = "off"
						case "api_key":
							selected.Attributes = map[string]string{"api_key": "fixture-key"}
						}
					}
					if _, errRegister := manager.Register(WithSkipPersist(t.Context()), selected); errRegister != nil {
						t.Fatal(errRegister)
					}
					registry.GetGlobalRegistry().RegisterClient(selected.ID, provider, []*registry.ModelInfo{{ID: model}})
					t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(selected.ID) })
				}
				intercepts := 0
				opts := core.Options{SourceFormat: sdktranslator.FromString("openai-image"), RequestAfterAuthInterceptor: func(context.Context, core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
					intercepts++
					return core.RequestAfterAuthInterceptResponse{Body: []byte(`{"prompt":"plugin repair","image":"replacement"}`)}
				}}
				requireIndexedImageRejection(t, invokeIndexedImageValidation(t, manager, provider, model, stream, opts))
				wantPreparations := int32(0)
				if branch == "prepared_off" {
					wantPreparations = 1
				}
				if executor.prepareCalls.Load() != wantPreparations || executor.plannerCalls.Load() != 0 || len(executor.Calls()) != 0 || intercepts != 0 {
					t.Fatalf("prepares=%d planners=%d executes=%v intercepts=%d", executor.prepareCalls.Load(), executor.plannerCalls.Load(), executor.Calls(), intercepts)
				}
			})
		}
	}
}

func TestCodexIndexedImageValidationPrecedesHomePreparation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "http"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{Home: config.HomeConfig{Enabled: true}}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			provider := "home-retry-contract"
			executor := &indexedImageValidationExecutor{afterAuthTestExecutor: afterAuthTestExecutor{id: provider}, cfg: cfg}
			manager := NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			manager.SetRetryConfig(3, 0, 0)
			manager.RegisterExecutor(executor)
			dispatcher := &retryContractHomeDispatcher{authIDs: []string{"indexed-home-selected", "indexed-home-decoy"}}
			manager.PublishHomeDispatch(dispatcher, executionregistry.New(), 1)
			requireIndexedImageRejection(t, invokeIndexedImageValidation(t, manager, provider, t.Name(), stream, core.Options{SourceFormat: sdktranslator.FromString("openai-image")}))
			if len(dispatcher.Excluded()) != 1 || executor.prepareCalls.Load() != 0 || executor.plannerCalls.Load() != 0 || len(executor.Calls()) != 0 {
				t.Fatalf("dispatches=%v prepares=%d planners=%d executes=%v", dispatcher.Excluded(), executor.prepareCalls.Load(), executor.plannerCalls.Load(), executor.Calls())
			}
		})
	}
}

func TestCodexIndexedImageValidationAfterAuthInterceptor(t *testing.T) {
	for _, actualSIWC := range []bool{false, true} {
		name := "device_body_and_content_type"
		if actualSIWC {
			name = "actual_siwc_after_header_change"
		}
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			executor := &indexedImageValidationExecutor{afterAuthTestExecutor: afterAuthTestExecutor{id: "codex"}, cfg: cfg}
			selected := &Auth{Provider: "codex", Metadata: map[string]any{"access_token": "outer", "use_siwc": true, "siwc": map[string]any{"access_token": "nested"}}}
			ctx := codexrequest.WithDeferredImageValidation(WithCodexClientRequest(t.Context(), false), "Invalid request: image is required")
			headers := http.Header{"User-Agent": {"codex_cli_rs/0.210.0"}, "Content-Type": {"multipart/form-data; boundary=prepared"}}
			replacement := []byte(`{"prompt":"plugin authoritative","image":"replacement"}`)
			intercepts := 0
			opts := core.Options{Headers: headers, RequestAfterAuthInterceptor: func(context.Context, core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
				intercepts++
				updates := http.Header{"Content-Type": {"application/json"}}
				if actualSIWC {
					updates.Set("User-Agent", "ordinary-client")
				}
				return core.RequestAfterAuthInterceptResponse{Headers: updates, Body: replacement}
			}}
			req, prepared, errPrepare := prepareRequestAfterAuth(ctx, executor, selected, "codex", core.Request{Model: "gpt-image-2", Payload: []byte("prepared multipart")}, opts, "gpt-image-2")
			if actualSIWC {
				// This component exercises the common actual-auth guard. Public
				// Images requests intentionally pin the outer OAuth context.
				requireIndexedImageRejection(t, errPrepare)
			} else if errPrepare != nil {
				t.Fatal(errPrepare)
			}
			if executor.plannerCalls.Load() != 1 || intercepts != 1 || string(req.Payload) != string(replacement) || string(prepared.OriginalRequest) != string(replacement) || prepared.Headers.Get("Content-Type") != "application/json" || headers.Get("Content-Type") != "multipart/form-data; boundary=prepared" {
				t.Fatalf("plugin request changed: req=%+v options=%+v planner=%d intercepts=%d", req, prepared, executor.plannerCalls.Load(), intercepts)
			}
		})
	}
}

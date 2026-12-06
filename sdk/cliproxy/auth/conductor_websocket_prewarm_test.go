package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type prewarmBoundaryExecutor struct {
	provider    string
	streamCalls int
	payload     []byte
}

func (e *prewarmBoundaryExecutor) Identifier() string { return e.provider }

func (*prewarmBoundaryExecutor) Execute(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, errors.New("unexpected non-stream execution")
}

func (e *prewarmBoundaryExecutor) ExecuteStream(_ context.Context, _ *Auth, req cliproxyexecutor.Request, _ cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	e.streamCalls++
	e.payload = append([]byte(nil), req.Payload...)
	chunks := make(chan cliproxyexecutor.StreamChunk, 1)
	chunks <- cliproxyexecutor.StreamChunk{Payload: []byte(`data: {"type":"response.completed","response":{"id":"resp-boundary","status":"completed","output":[]}}` + "\n\n")}
	close(chunks)
	return &cliproxyexecutor.StreamResult{Chunks: chunks}, nil
}

func (*prewarmBoundaryExecutor) Refresh(_ context.Context, selected *Auth) (*Auth, error) {
	return selected, nil
}

func (*prewarmBoundaryExecutor) CountTokens(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, errors.New("unexpected token count")
}

func (*prewarmBoundaryExecutor) HttpRequest(context.Context, *Auth, *http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected HTTP request")
}

type prewarmValidatingBoundaryExecutor struct {
	prewarmBoundaryExecutor
	validate func(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) error
}

func (e *prewarmValidatingBoundaryExecutor) ValidateWebsocketPrewarmContinuation(ctx context.Context, selected *Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) error {
	return e.validate(ctx, selected, req, opts)
}

func TestWebsocketPrewarmManagerBoundaryRejectsUnsupportedExecutor(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			executor := &prewarmBoundaryExecutor{provider: provider}
			selected := &Auth{ID: "prewarm-boundary-" + provider, Provider: provider, Status: StatusActive}
			manager := NewManager(nil, nil, nil)
			wantErr := &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true, NotSent: true}
			checks := 0
			ctx := cliproxyexecutor.WithWebsocketPrewarmContinuation(context.Background(), func(binding string) error {
				checks++
				if binding != "" {
					t.Errorf("unsupported executor binding = %q, want empty", binding)
				}
				return wantErr
			})
			intercepts, attempts := 0, 0
			opts := cliproxyexecutor.Options{RequestAfterAuthInterceptor: func(_ context.Context, _ cliproxyexecutor.RequestAfterAuthInterceptRequest) cliproxyexecutor.RequestAfterAuthInterceptResponse {
				intercepts++
				return cliproxyexecutor.RequestAfterAuthInterceptResponse{}
			}}
			result, err := manager.executeStreamWithModelPoolAndAttemptHook(ctx, executor, selected, provider,
				cliproxyexecutor.Request{Model: "prewarm-boundary-model", Payload: []byte(`{"input":[]}`)}, opts,
				"prewarm-boundary-model", "", []string{"prewarm-boundary-model"}, false, OAuthModelAliasResult{}, nil, false, true,
				func(*Auth) { attempts++ })
			if !errors.Is(err, wantErr) || result != nil {
				t.Fatalf("result = %#v, error = %v, want local replay-required rejection", result, err)
			}
			if checks != 1 || executor.streamCalls != 0 || intercepts != 0 || attempts != 0 {
				t.Fatalf("checks/streams/interceptors/attempts = %d/%d/%d/%d, want 1/0/0/0", checks, executor.streamCalls, intercepts, attempts)
			}
			if hasUpstreamExecutionAttempt(err) {
				t.Fatal("local binding rejection was marked as an upstream attempt")
			}
		})
	}
}

func TestWebsocketPrewarmManagerBoundaryWithoutPendingContext(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			executor := &prewarmBoundaryExecutor{provider: provider}
			selected := &Auth{ID: "prewarm-baseline-" + provider, Provider: provider, Status: StatusActive}
			manager := NewManager(nil, nil, nil)
			payload := []byte(`{"model":"prewarm-boundary-model","input":[{"role":"user","content":"unchanged"}]}`)
			result, err := manager.executeStreamWithModelPool(context.Background(), executor, selected, provider,
				cliproxyexecutor.Request{Model: "prewarm-boundary-model", Payload: payload}, cliproxyexecutor.Options{},
				"prewarm-boundary-model", "", []string{"prewarm-boundary-model"}, false, OAuthModelAliasResult{}, nil, false, true)
			if err != nil || result == nil {
				t.Fatalf("result = %#v, error = %v, want normal stream", result, err)
			}
			chunks := 0
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					t.Fatalf("stream error = %v", chunk.Err)
				}
				if len(chunk.Payload) > 0 {
					chunks++
				}
			}
			if executor.streamCalls != 1 || chunks != 1 || string(executor.payload) != string(payload) {
				t.Fatalf("calls/chunks/payload = %d/%d/%s, want one unchanged execution", executor.streamCalls, chunks, executor.payload)
			}
		})
	}
}

func TestWebsocketPrewarmManagerBoundaryUsesSelectedAuth(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "no_pending"
		if pending {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			selected := &Auth{ID: "selected-auth", Provider: "codex", Status: StatusActive, Metadata: map[string]any{"account_id": "actual-account"}}
			payload := []byte(`{"model":"prewarm-boundary-model","input":[]}`)
			opts := cliproxyexecutor.Options{OriginalRequest: payload, Headers: http.Header{"Session-Id": {"original-session"}}}
			validations, checks := 0, 0
			executor := &prewarmValidatingBoundaryExecutor{prewarmBoundaryExecutor: prewarmBoundaryExecutor{provider: "codex"}}
			executor.validate = func(ctx context.Context, actual *Auth, req cliproxyexecutor.Request, actualOpts cliproxyexecutor.Options) error {
				validations++
				if actual != selected || actual.Metadata["account_id"] != "actual-account" {
					t.Fatalf("validator received a different selected Auth: %#v", actual)
				}
				if req.Model != "prewarm-boundary-model" || string(req.Payload) != string(payload) || actualOpts.Headers.Get("Session-Id") != "original-session" || string(actualOpts.OriginalRequest) != string(payload) {
					t.Fatal("validator did not receive the selected request and original options")
				}
				return cliproxyexecutor.CheckWebsocketPrewarmContinuation(ctx, "device:actual-owner")
			}
			ctx := context.Background()
			if pending {
				ctx = cliproxyexecutor.WithWebsocketPrewarmContinuation(ctx, func(binding string) error {
					checks++
					if binding != "device:actual-owner" {
						t.Fatalf("binding = %q, want selected validator output", binding)
					}
					return nil
				})
			}
			manager := NewManager(nil, nil, nil)
			result, err := manager.executeStreamWithModelPool(ctx, executor, selected, "codex",
				cliproxyexecutor.Request{Model: "prewarm-boundary-model", Payload: payload}, opts,
				"prewarm-boundary-model", "", []string{"prewarm-boundary-model"}, false, OAuthModelAliasResult{}, nil, false, true)
			if err != nil || result == nil {
				t.Fatalf("result = %#v, error = %v, want normal stream", result, err)
			}
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					t.Fatalf("stream error = %v", chunk.Err)
				}
			}
			wantChecks := 0
			if pending {
				wantChecks = 1
			}
			if validations != wantChecks || checks != wantChecks || executor.streamCalls != 1 {
				t.Fatalf("validations/checks/streams = %d/%d/%d, want %d/%d/1", validations, checks, executor.streamCalls, wantChecks, wantChecks)
			}
		})
	}
}

package auth

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// The mutation happens inside the selected executor. This must go through the
// Manager's complete result path, not just RefreshAfterUnauthorized.
type codexFileResultExecutor struct {
	unauthorizedRefreshExecutor
	mutate      func()
	status      int
	streamChunk bool
}

func (e *codexFileResultExecutor) result() error {
	if e.mutate != nil {
		e.mutate()
	}
	if e.status != 0 {
		return &Error{HTTPStatus: e.status, Message: "selected attempt failed"}
	}
	return nil
}

func (e *codexFileResultExecutor) Execute(_ context.Context, _ *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	e.executeCalls = append(e.executeCalls, "sent")
	return cliproxyexecutor.Response{Payload: []byte(`{"id":"r","object":"response","status":"completed","output":[]}`)}, e.result()
}

func (e *codexFileResultExecutor) ExecuteStream(_ context.Context, _ *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	e.executeCalls = append(e.executeCalls, "sent")
	err := e.result()
	if e.streamChunk {
		chunks := make(chan cliproxyexecutor.StreamChunk, 2)
		chunks <- cliproxyexecutor.StreamChunk{Payload: []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"started\"}\n\n")}
		if err != nil {
			chunks <- cliproxyexecutor.StreamChunk{Err: err}
		} else {
			chunks <- cliproxyexecutor.StreamChunk{Payload: []byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n")}
		}
		close(chunks)
		return &cliproxyexecutor.StreamResult{Chunks: chunks}, nil
	}
	if err != nil {
		return nil, err
	}
	chunks := make(chan cliproxyexecutor.StreamChunk, 1)
	chunks <- cliproxyexecutor.StreamChunk{Payload: []byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n")}
	close(chunks)
	return &cliproxyexecutor.StreamResult{Chunks: chunks}, nil
}

func TestCodexFileCredentialLateExecutionResult(t *testing.T) {
	for _, transport := range []string{"execute", "stream", "stream-after-output"} {
		for _, change := range []string{"same-bearer-member", "different-bearer-member", "mode", "disable", "reregister"} {
			for _, status := range []int{0, http.StatusUnauthorized, http.StatusTooManyRequests} {
				t.Run(fmt.Sprintf("%s/%s/%d", transport, change, status), func(t *testing.T) {
					m := NewManager(nil, nil, nil)
					exec := &codexFileResultExecutor{unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"}, status: status, streamChunk: transport == "stream-after-output"}
					m.RegisterExecutor(exec)
					a := codexFileObservation()
					a.ID = t.Name()
					a.Metadata["chatgpt_user_id"] = "original"
					a, err := m.Register(t.Context(), a)
					if err != nil {
						t.Fatal(err)
					}
					const model = "gpt-6-luna"
					reg := registry.GetGlobalRegistry()
					reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: model}})
					t.Cleanup(func() { reg.UnregisterClient(a.ID) })
					m.RefreshSchedulerEntry(a.ID)
					var afterMutation *Auth
					exec.mutate = func() {
						exec.mutate = nil
						if change == "reregister" {
							m.Remove(t.Context(), a.ID)
							next := codexFileObservation()
							next.ID = a.ID
							afterMutation, err = m.Register(t.Context(), next)
						} else {
							afterMutation, _, err = m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
								switch change {
								case "same-bearer-member":
									current.Metadata["chatgpt_user_id"] = "replacement"
								case "different-bearer-member":
									current.Metadata["chatgpt_user_id"], current.Metadata["access_token"] = "replacement", "new-bearer"
								case "mode":
									current.Metadata["codex_device_fingerprint"] = "full"
								case "disable":
									current.Disabled, current.Status = true, StatusDisabled
								}
								return nil
							})
						}
						if err != nil {
							t.Fatal(err)
						}
					}
					req := cliproxyexecutor.Request{Model: model}
					if transport == "execute" {
						_, err = m.Execute(t.Context(), []string{"codex"}, req, cliproxyexecutor.Options{})
					} else {
						var stream *cliproxyexecutor.StreamResult
						stream, err = m.ExecuteStream(t.Context(), []string{"codex"}, req, cliproxyexecutor.Options{})
						if stream != nil {
							for chunk := range stream.Chunks {
								if chunk.Err != nil {
									err = chunk.Err
								}
							}
						}
					}
					if (err != nil) != (status != 0) || len(exec.executeCalls) != 1 {
						t.Fatalf("changed result or duplicate dispatch: status=%d err=%v sends=%d", status, err, len(exec.executeCalls))
					}
					after, _ := m.GetByID(a.ID)
					if afterMutation == nil || !reflect.DeepEqual(afterMutation, after) {
						t.Fatalf("late result mutated replacement: failed=%d success=%d rejected=%q unavailable=%t", after.Failed, after.Success, after.RejectedAccessToken, after.Unavailable)
					}
				})
			}
		}
	}
}

func TestCodexFileCredentialResultScopeAndPolicy(t *testing.T) {
	for _, source := range []string{"file", "memory", "config", "api-key", "claude"} {
		t.Run(source, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			a := codexFileObservation()
			a.ID = t.Name()
			switch source {
			case "memory":
				a.Attributes = map[string]string{"runtime_only": "true"}
			case "config":
				a.Attributes = map[string]string{"source": "config:codex[0]"}
			case "api-key":
				a.Metadata["api_key"] = "key"
			case "claude":
				a.Provider, a.Metadata["type"] = "claude", "claude"
			}
			a, err := m.Register(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			exec := &codexFileResultExecutor{unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: a.Provider}, status: http.StatusUnauthorized}
			m.RegisterExecutor(exec)
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(a.ID, a.Provider, []*registry.ModelInfo{{ID: "model"}})
			t.Cleanup(func() { reg.UnregisterClient(a.ID) })
			m.RefreshSchedulerEntry(a.ID)
			policyCalls := 0
			m.SetResultPolicy(ResultPolicyFunc(func(_ context.Context, result Result) Result {
				policyCalls++
				// External policies cannot copy an unexported field into their
				// replacement literal. That must not erase selected ownership.
				return Result{AuthID: result.AuthID, Provider: result.Provider, Model: result.Model, Error: result.Error,
					AccessToken: result.AccessToken, CredentialVersion: result.CredentialVersion, RegistrationEpoch: result.RegistrationEpoch}
			}))
			exec.mutate = func() {
				exec.mutate = nil
				_, _, err := m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
					current.Metadata["chatgpt_user_id"] = "replacement"
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			_, err = m.Execute(t.Context(), []string{a.Provider}, cliproxyexecutor.Request{Model: "model"}, cliproxyexecutor.Options{})
			if err == nil || policyCalls != 1 || len(exec.executeCalls) != 1 {
				t.Fatalf("result flow changed: err=%v policy=%d sends=%d", err, policyCalls, len(exec.executeCalls))
			}
			after, _ := m.GetByID(a.ID)
			if source == "file" {
				if after.RejectedAccessToken != "" || after.Failed != 0 {
					t.Fatal("policy erased file result ownership")
				}
			} else if after.RejectedAccessToken != authAccessToken(a) || after.Failed != 1 {
				t.Fatalf("changed legacy result bookkeeping for %s: failed=%d rejected=%q", source, after.Failed, after.RejectedAccessToken)
			}
		})
	}
}

func TestCodexFileCredentialVerifyRotationRetiresAttempt(t *testing.T) {
	m := NewManager(nil, nil, nil)
	a := codexFileObservation()
	a.Metadata["refresh_token"] = "old-refresh"
	a, err := m.Register(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	m.RegisterExecutor(&codexPartialRefreshExecutor{
		unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"},
		refresh: func(selected *Auth) (*Auth, error) {
			_, _, err := m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
				current.Metadata["codex_device_fingerprint"] = "full"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			selected.Metadata["access_token"], selected.Metadata["refresh_token"] = "rotated-access", "rotated-refresh"
			return selected, nil
		},
	})
	_, retry, err := m.tryRefreshVerifyAuthAfterUnauthorized(t.Context(), a, &Error{HTTPStatus: http.StatusUnauthorized}, false, nil, a.CredentialVersion, a.RegistrationEpoch)
	after, _ := m.GetByID(a.ID)
	if retry || err == nil || after.Metadata["access_token"] != "rotated-access" || after.Metadata["refresh_token"] != "rotated-refresh" {
		t.Fatalf("verification retried retired lifetime or lost rotation: retry=%t err=%v access=%v", retry, err, after.Metadata["access_token"])
	}
}

func TestCodexFileCredentialVerifySuccessRequiresCurrentLifetime(t *testing.T) {
	m := NewManager(nil, nil, nil)
	a := codexFileObservation()
	a.InferenceVerified = true
	a, err := m.Register(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = m.Modify(t.Context(), a.ID, a.RegistrationEpoch, func(current *Auth) error {
		current.Metadata["chatgpt_user_id"] = "replacement"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.completeVerifyInferenceSuccess(t.Context(), a, "codex", "model", "model", cliproxyexecutor.Options{}, authAccessToken(a), a.CredentialVersion, a.RegistrationEpoch, 0)
	if err == nil {
		t.Fatal("old verification reported success for an already verified replacement")
	}
}

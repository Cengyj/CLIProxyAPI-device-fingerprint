package convergence_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	sdkexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type dispatchRefresh struct {
	auth.ProviderExecutor
	refresh func(*auth.Auth) (*auth.Auth, error)
}

func (e dispatchRefresh) Refresh(_ context.Context, a *auth.Auth) (*auth.Auth, error) {
	return e.refresh(a)
}

func TestCodexOAuthDispatchRefresh(t *testing.T) {
	for _, phase := range []string{"before", "refresh", "same"} {
		for _, outcome := range []string{"success", "failure", "cancel"} {
			t.Run(phase+"/"+outcome, func(t *testing.T) {
				ctx := auth.WithSkipPersist(t.Context())
				cfg := &config.Config{}
				cfg.Codex.IdentityConvergence.Mode = "device"
				m := auth.NewManager(nil, nil, nil)
				m.SetConfig(cfg)
				var arrivals, refreshes atomic.Int32
				var before atomic.Pointer[auth.Auth]
				publish := func() {
					current, ok := m.GetByID(t.Name())
					if !ok {
						t.Error("missing dispatch")
						return
					}
					current.Metadata["chatgpt_user_id"] = "next"
					next, errUpdate := m.Update(ctx, current)
					if errUpdate != nil {
						t.Error("update failed")
						return
					}
					before.Store(next)
				}
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if arrivals.Add(1) == 1 {
						if phase == "before" {
							publish()
						}
						w.WriteHeader(401)
						_, _ = fmt.Fprint(w, `{"error":{"message":"expired"}}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintln(w, `data: {"type":"response.completed","response":{"id":"resp_retry","object":"response","status":"completed","output":[]}}`)
				}))
				defer up.Close()
				m.RegisterExecutor(dispatchRefresh{executor.NewCodexAutoExecutor(cfg), func(a *auth.Auth) (*auth.Auth, error) {
					refreshes.Add(1)
					if phase == "refresh" {
						publish()
					}
					switch outcome {
					case "failure":
						return nil, errors.New("synthetic failure")
					case "cancel":
						return nil, context.Canceled
					}
					a.Metadata["access_token"] = "rotated"
					a.RejectedAccessToken = ""
					return a, nil
				}})
				a, err := m.Register(ctx, &auth.Auth{ID: t.Name(), Provider: "codex", Status: auth.StatusActive,
					Attributes: map[string]string{"base_url": up.URL},
					Metadata:   map[string]any{"type": "codex", "access_token": "fixture", "refresh_token": "synthetic", "account_id": "org", "chatgpt_user_id": "first"}})
				if err != nil {
					t.Fatal(err)
				}
				reg := registry.GetGlobalRegistry()
				reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: "gpt-5.5"}})
				defer reg.UnregisterClient(a.ID)
				_, errExec := m.Execute(ctx, []string{"codex"}, sdkexecutor.Request{Model: "gpt-5.5", Payload: []byte(`{"model":"gpt-5.5","input":"test"}`)}, sdkexecutor.Options{SourceFormat: translator.FormatOpenAIResponse})
				got, ok := m.GetByID(a.ID)
				if !ok {
					t.Fatal("lost credential")
				}
				if phase == "same" {
					success := outcome == "success"
					if (errExec == nil) != success || refreshes.Load() != 1 || arrivals.Load() != 1+int32(got.Success) || success && (got.Success != 1 || got.Metadata["access_token"] != "rotated") || !success && arrivals.Load() != 1 {
						t.Fatalf("refresh control: success=%t arrived=%d refreshed=%d", errExec == nil, arrivals.Load(), refreshes.Load())
					}
					return
				}
				b := before.Load()
				if b == nil || got.Generation != b.Generation || got.Metadata["access_token"] != b.Metadata["access_token"] || got.RejectedAccessToken != b.RejectedAccessToken || !got.NextRefreshAfter.Equal(b.NextRefreshAfter) || got.RefreshFailures != b.RefreshFailures || got.Success != b.Success || got.Failed != b.Failed {
					t.Error("stale refresh changed the new owner")
				}
				if errExec == nil || arrivals.Load() != 1 || phase == "before" && refreshes.Load() != 0 || phase == "refresh" && refreshes.Load() != 1 {
					t.Fatalf("stale retry: success=%t arrived=%d refreshed=%d", errExec == nil, arrivals.Load(), refreshes.Load())
				}
			})
		}
	}
}

func TestCodexOAuthDispatchResult(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, status := range []int{200, 401, 422, 429} {
			for _, change := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/change=%t", mode, status, change), func(t *testing.T) {
					ctx := auth.WithSkipPersist(t.Context())
					cfg := &config.Config{}
					cfg.Codex.IdentityConvergence.Mode = mode
					manager := auth.NewManager(nil, nil, nil)
					manager.SetConfig(cfg)
					manager.RegisterExecutor(executor.NewCodexAutoExecutor(cfg))
					var sent atomic.Int32
					arrived := make(chan struct{}, 1)
					proceed := make(chan struct{})
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if sent.Add(1) == 1 {
							arrived <- struct{}{}
							<-proceed
						}
						if status != 200 {
							w.WriteHeader(status)
							_, _ = fmt.Fprint(w, `{"error":{"message":"synthetic failure"}}`)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintln(w, `data: {"type":"response.completed","response":{"id":"resp_dispatch","object":"response","status":"completed","output":[]}}`)
					}))
					defer up.Close()
					a, err := manager.Register(ctx, &auth.Auth{ID: t.Name(), Provider: "codex", Status: auth.StatusActive,
						Attributes: map[string]string{"base_url": up.URL},
						Metadata:   map[string]any{"type": "codex", "access_token": "fixture", "account_id": "org", "chatgpt_user_id": "first"}})
					if err != nil {
						t.Fatal(err)
					}
					reg := registry.GetGlobalRegistry()
					reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: "gpt-5.5"}})
					defer reg.UnregisterClient(a.ID)
					done := make(chan error, 1)
					go func() {
						opts := sdkexecutor.Options{SourceFormat: translator.FormatOpenAIResponse}
						if status == 422 {
							opts.Alt = "responses/compact"
						}
						_, errExec := manager.Execute(ctx, []string{"codex"}, sdkexecutor.Request{Model: "gpt-5.5", Payload: []byte(`{"model":"gpt-5.5","input":"test"}`)}, opts)
						done <- errExec
					}()
					select {
					case <-arrived:
					case <-done:
						t.Fatal("no upstream arrival")
					}
					next := a.Clone()
					next.Label = "updated"
					if change {
						next.Metadata["chatgpt_user_id"] = "second"
					}
					before, errUpdate := manager.Update(ctx, next)
					close(proceed)
					errExec := <-done
					if errUpdate != nil || sent.Load() != 1 || (errExec == nil) != (status == 200) {
						t.Fatalf("unexpected publication or delivery: arrivals=%d update=%t success=%t", sent.Load(), errUpdate == nil, errExec == nil)
					}
					got, ok := manager.GetByID(a.ID)
					if !ok || got.Metadata["chatgpt_user_id"] != next.Metadata["chatgpt_user_id"] {
						t.Fatal("replacement lost")
					}
					if change {
						if got.Success != before.Success || got.Failed != before.Failed || got.RejectedAccessToken != before.RejectedAccessToken || got.Generation != before.Generation || got.Status != before.Status || !got.NextRetryAfter.Equal(before.NextRetryAfter) || !reflect.DeepEqual(got.ModelStates, before.ModelStates) {
							t.Fatal("sync callback changed a replacement owner")
						}
					} else if got.Success+got.Failed != before.Success+before.Failed+1 || (got.Success > before.Success) != (status == 200) {
						t.Fatal("same-owner callback lost")
					}
				})
			}
		}
	}
}

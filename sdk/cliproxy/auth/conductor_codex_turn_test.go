package auth

import (
	"context"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Non-Codex executors still receive the selected interceptor's output and use
// their own request lifecycle even when the ingress carries Codex header names.
func TestNonCodexTurnInterception(t *testing.T) {
	const model = "non-codex-session-interceptor"
	m := NewManager(nil, nil, nil)
	e := &continuityTestExecutor{provider: "claude", execFn: func(ctx context.Context, a *Auth, req core.Request, opts core.Options) (core.Response, error) {
		if CodexTurnSourceFromContext(ctx) != nil || string(req.Payload) != `{"pass":true}` || string(opts.OriginalRequest) != string(req.Payload) || opts.Headers.Get("Session-Id") != "replaced" {
			t.Fatal("non-Codex executor received stale input or a Codex turn source")
		}
		return core.Response{Payload: req.Payload}, nil
	}}
	m.RegisterExecutor(e)
	a := &Auth{ID: t.Name(), Provider: "claude", Status: StatusActive}
	if _, err := m.Register(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(a.ID, "claude", []*registry.ModelInfo{{ID: model, Type: "claude", Object: "model"}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(a.ID) })
	req := core.Request{Model: model, Payload: []byte(`{"input":"before"}`)}
	opts := core.Options{Headers: http.Header{"Session-Id": {"original"}}, RequestAfterAuthInterceptor: func(context.Context, core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
		return core.RequestAfterAuthInterceptResponse{Headers: http.Header{"Session-Id": {"replaced"}}, Body: []byte(`{"pass":true}`)}
	}}
	resp, err := m.Execute(t.Context(), []string{"claude"}, req, opts)
	if err != nil || string(resp.Payload) != `{"pass":true}` {
		t.Fatal("execution result", resp, err)
	}
}

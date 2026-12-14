package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexOAuthLivePublication(t *testing.T) {
	m := NewManager(nil, nil, nil)
	initial := &config.Config{}
	m.SetConfig(initial)
	next := *initial
	next.Codex.IdentityConvergence.Mode = "device"
	a := &Auth{ID: "local", Provider: "codex", Metadata: map[string]any{"access_token": "synthetic"}}
	lookups := 0
	ctx := m.WithCodexWebsocketLookup(t.Context(), func(id string) (*Auth, bool) {
		lookups++
		m.SetConfig(&next)
		return a, true
	})
	got, current, ok := CodexWebsocketLookup(ctx, a.ID)
	if !ok || got != a || lookups != 1 || current == nil || current.Codex.IdentityConvergence.Mode != "device" {
		t.Fatal("lookup returned the config from before the completed publication")
	}
}

func TestCodexOAuthMixedCaseLateResult(t *testing.T) {
	m := NewManager(nil, nil, nil)
	m.SetConfig(&config.Config{})
	ctx := WithSkipPersist(t.Context())
	base, err := m.Register(ctx, &Auth{ID: "local", Provider: "CoDeX", Status: StatusActive, Metadata: map[string]any{"access_token": "local", "account_id": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	next := base.Clone()
	next.Metadata["account_id"] = "b"
	live, errUpdate := m.Update(ctx, next)
	if errUpdate != nil || live == nil || live.Metadata["account_id"] != "b" {
		t.Fatal("replacement not published")
	}
	r := Result{Provider: "codex", AuthID: base.ID, Model: "gpt-5.5", Success: true}
	m.recordExecutionResult(ctx, r, base, false)
	if got, _ := m.GetByID(base.ID); got.Success != live.Success || got.Generation != live.Generation {
		t.Fatal("late result counted against replacement")
	}
	m.recordExecutionResult(ctx, r, live, false)
	if got, _ := m.GetByID(base.ID); got.Success != live.Success+1 {
		t.Fatal("lost current result")
	}
}

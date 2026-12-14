package openai

import (
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexIdentityFallbackToolHistory(t *testing.T) {
	key := t.Name()
	retainResponsesWebsocketToolCaches(key)
	defer releaseResponsesWebsocketToolCaches(key)
	var h codexFallbackHistory
	defer h.close()
	out := []byte(`{"input":[{"type":"function_call_output","call_id":"call-1","output":"answer"}]}`)
	call := []byte(`{"input":[{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]}`)
	legacy, turn := prepareResponsesWebsocketFallbackTurn(key, out)
	ctx := h.context(t.Context(), out, out, legacy, turn, false)
	prepare := coreauth.CodexHistoryFromContext(ctx).Prepare
	if _, ok := prepare("A", true, legacy); !ok {
		t.Fatal("first attempt")
	}
	if _, ok := prepare("B", true, legacy); !ok {
		t.Fatal("second attempt")
	}
	h.commit(turn, legacy)
	for _, owner := range []string{"A", "B", ""} {
		saved, attempt := prepareResponsesWebsocketFallbackTurn(key, call)
		prepare = coreauth.CodexHistoryFromContext(h.context(t.Context(), call, call, saved, attempt, false)).Prepare
		body, ok := prepare(owner, owner != "", saved)
		if !ok || (ojson.GetBytes(body, "input.1.output").String() == "answer") != (owner == "B") {
			t.Error("tool history escaped the successful credential")
		}
		prepare = coreauth.CodexHistoryFromContext(h.context(t.Context(), call, call, saved, attempt, true)).Prepare
		if _, ok = prepare(owner, owner != "", saved); ok != (owner == "B") {
			t.Error("incorrect history continuity")
		}
	}
}

func TestCodexIdentityFallbackOwnerAndRelease(t *testing.T) {
	testCodexFallbackOwnerAndRelease(t, config.CodexConvergenceDevice)
}

func TestCodexOAuthOffFallbackOwnerAndRelease(t *testing.T) {
	testCodexFallbackOwnerAndRelease(t, config.CodexConvergenceOff)
}

func testCodexFallbackOwnerAndRelease(t *testing.T, mode config.CodexConvergenceMode) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: mode, InstallationID: "fixed"}
	type source struct{ caller, auth, account, execution string }
	a := source{"A", "first", "same", "private"}
	b := source{"B", "first", "same", "private"}
	anonymous := source{"", "first", "same", "private"}
	var common string
	key := t.Name()
	attempt := func(t *testing.T, who source, output string) string {
		t.Helper()
		auth := &coreauth.Auth{ID: who.auth, Provider: "codex", Metadata: map[string]any{"access_token": "synthetic", "account_id": who.account}}
		opts := coreexecutor.Options{SourceFormat: "openai-response", Headers: http.Header{"Session-Id": {"shared"}}, Metadata: map[string]any{
			coreexecutor.CallerScopeMetadataKey: who.caller, coreexecutor.ExecutionSessionMetadataKey: who.execution,
		}}
		doc := ojson.NewDocString(`{"input":[{"type":"function_call","call_id":"same","name":"lookup","arguments":"{}"}]}`)
		if output != "" {
			_ = doc.SetRaw("input.0", `{"type":"function_call_output","call_id":"same"}`)
			_ = doc.Set("input.0.output", output)
		}
		var h codexFallbackHistory
		raw := doc.Bytes()
		legacy, turn := h.prepare(key, raw)
		ctx := h.context(t.Context(), raw, raw, legacy, turn, false)
		req := coreexecutor.Request{Model: "synthetic", Payload: legacy}
		ctx, err := helps.WithCodexIdentity(ctx, cfg, auth, false, &req, &opts, false)
		if err != nil {
			t.Fatal(err)
		}
		cache := helps.CodexIdentity(ctx).CacheHeaders().Get("Session_id")
		if mode == config.CodexConvergenceOff {
			if helps.CodexIdentity(ctx) != nil || cache != "" {
				t.Fatal("off enabled a projection")
			}
		} else if who.account == "same" {
			if common == "" {
				common = cache
			}
			if cache == "" || cache != common {
				t.Fatal("expected the same header-derived wire key")
			}
		}
		if output != "" {
			h.commit(turn, req.Payload)
			t.Cleanup(h.close)
		}
		return ojson.GetBytes(req.Payload, "input.1.output").String()
	}
	t.Run("live", func(t *testing.T) {
		// All writes use the same call ID, client session and installation.
		attempt(t, a, "one")
		attempt(t, b, "two")
		attempt(t, anonymous, "private")
		for who, want := range map[source]string{
			a: "one", b: "two", anonymous: "private",
			{"A", "second", "same", "private"}: "",
			{"A", "first", "other", "private"}: "",
			{"", "first", "same", "another"}:   "",
			{"", "first", "same", ""}:          "",
		} {
			if attempt(t, who, "") != want {
				t.Error("tool result crossed owners or was lost")
			}
		}
	})
	if attempt(t, a, "") != "" || attempt(t, b, "") != "" || attempt(t, anonymous, "") != "" {
		t.Error("released history survived the last connection")
	}
}

func TestCodexIdentityFallbackWithoutSession(t *testing.T) {
	var h codexFallbackHistory
	raw := []byte(`{"input":[]}`)
	for i := range 2 {
		request, turn := h.prepare("", raw)
		prepare := coreauth.CodexHistoryFromContext(h.context(t.Context(), raw, raw, request, turn, i != 0)).Prepare
		if _, ok := prepare("A", true, request); !ok {
			t.Fatal("lost owner without session headers")
		}
		h.commit(turn, request)
		if h.session != "" || h.owner != "A" {
			t.Fatal("unexpected shared key or owner")
		}
	}
}

func TestCodexIdentityFallbackPreservesInputKey(t *testing.T) {
	var h codexFallbackHistory
	original := []byte(`{"INP\u0055T":[{"role":"user","content":"current"}]}`)
	legacy := []byte(`{"INPUT":[{"role":"user","content":"other"}]}`)
	turn := &responsesWebsocketToolCacheTurn{sessionKey: t.Name()}
	prepare := coreauth.CodexHistoryFromContext(h.context(t.Context(), original, original, legacy, turn, false)).Prepare
	got, ok := prepare("owner", true, []byte(`{"INPUT":[{"role":"user","content":"other"}],"extra":9007199254740993}`))
	if !ok || ojson.GetBytes(got, "INPUT.0.content").String() != "current" || ojson.GetBytes(got, "input").Exists() || ojson.GetBytes(got, "extra").Raw != "9007199254740993" {
		t.Error("scoped repair changed the input spelling or another field")
	}
	if _, ok = prepare("owner", true, []byte(`{"INPUT":[]}`)); ok {
		t.Error("conflicting interceptor edit accepted")
	}
}

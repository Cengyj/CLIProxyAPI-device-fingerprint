package openai

import (
	"testing"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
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

package helps

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func turnStateScopeFixture(t *testing.T, caller, account, user, seed string) (context.Context, *cliproxyauth.Auth, codexTurnStateScope) {
	t.Helper()
	ctx := WithCodexFingerprintSnapshot(usage.WithAPIKey(t.Context(), caller), &CodexFingerprintSnapshot{Mode: config.CodexFingerprintFull})
	auth := &cliproxyauth.Auth{ID: "credential", Provider: "codex", Metadata: map[string]any{
		"access_token": "synthetic-oauth", "account_id": account, "chatgpt_user_id": user,
		"codex_fingerprint": map[string]any{"seed": seed, "algorithm_version": 1},
	}}
	scope, ok := codexFingerprintTurnStateScope(ctx, auth)
	if !ok {
		t.Fatal("enabled OAuth scope was rejected")
	}
	return ctx, auth, scope
}

func TestCodexFingerprintTurnStateScopeAndDefaultCaller(t *testing.T) {
	const seed = "00112233-4455-4677-8899-aabbccddeeff"
	_, _, a := turnStateScopeFixture(t, "caller", "account-a", "", seed)
	_, _, b := turnStateScopeFixture(t, "caller", "account-b", "", seed)
	_, _, c := turnStateScopeFixture(t, "caller-b", "account-a", "", seed)
	_, _, same := turnStateScopeFixture(t, "caller", "account-a", "", "11112233-4455-4677-8899-aabbccddeeff")
	_, _, userOnly := turnStateScopeFixture(t, "caller", "", "user-a", seed)
	_, _, anotherUser := turnStateScopeFixture(t, "caller", "", "user-b", seed)
	ctx, fallbackAuth, fallback := turnStateScopeFixture(t, "caller", "", "", seed)
	fallbackAuth.ID = "renamed-credential"
	rename, _ := codexFingerprintTurnStateScope(ctx, fallbackAuth)
	_, _, otherSeed := turnStateScopeFixture(t, "caller", "", "", "11112233-4455-4677-8899-aabbccddeeff")
	if a.owner == b.owner || a.caller == c.caller || a.owner != same.owner || userOnly.owner == anotherUser.owner || fallback.owner != rename.owner || fallback.owner == otherSeed.owner {
		t.Fatal("account/user/seed/caller ownership domains differ from their declared boundary")
	}
	_, _, anonymousA := turnStateScopeFixture(t, "", "account-a", "", seed)
	_, _, anonymousB := turnStateScopeFixture(t, "", "account-b", "", seed)
	origins := newCodexTurnStateOrigins(4, time.Minute, time.Now)
	origins.note(anonymousA, "anonymous-issued")
	if !origins.foreign(anonymousB, "anonymous-issued") || origins.foreign(c, "anonymous-issued") {
		t.Fatal("the SDK default caller scope leaked into an authenticated scope")
	}
	if !origins.foreign(anonymousB, " \tanonymous-issued\t ") || origins.foreign(anonymousB, "\u00a0anonymous-issued") {
		t.Fatal("blob comparison must ignore only HTTP optional whitespace")
	}
}

func TestCodexFingerprintTurnStateCapacityExpiryAndConcurrency(t *testing.T) {
	now := time.Unix(1000, 0)
	origins := newCodexTurnStateOrigins(2, time.Minute, func() time.Time { return now })
	a := codexTurnStateScope{owner: codexIdentityDigest("a")}
	b := codexTurnStateScope{owner: codexIdentityDigest("b")}
	origins.note(a, "one")
	origins.note(a, "two")
	origins.note(a, "three")
	if origins.entries.Len() != 2 || origins.foreign(b, "one") || !origins.foreign(b, "two") {
		t.Fatal("capacity eviction did not turn evicted values back into unknowns")
	}
	now = now.Add(time.Minute)
	if origins.foreign(b, "two") || origins.foreign(b, "three") {
		t.Fatal("expired state retained a claimed owner")
	}
	var workers sync.WaitGroup
	for i := 0; i < 16; i++ {
		workers.Add(1)
		go func() { defer workers.Done(); origins.note(a, "concurrent"); _ = origins.foreign(b, "concurrent") }()
	}
	workers.Wait()
	if !origins.foreign(b, "concurrent") || origins.entries.Len() > 2 {
		t.Fatal("concurrent observation lost the owner or exceeded capacity")
	}
}

func TestCodexFingerprintTurnStateObservationAndHeaderValues(t *testing.T) {
	prior := codexFingerprintTurnStates.Swap(nil)
	t.Cleanup(func() { codexFingerprintTurnStates.Store(prior) })
	ctx, a, _ := turnStateScopeFixture(t, "caller", "account-a", "", "seed-a")
	b := a.Clone()
	b.Metadata["account_id"] = "account-b"
	ObserveCodexFingerprintTurnState(ctx, a, &http.Response{StatusCode: 200, Header: http.Header{"X-Codex-Turn-State": {"issued-a"}}})
	ObserveCodexFingerprintTurnState(ctx, b, &http.Response{StatusCode: 401, Header: http.Header{"X-Codex-Turn-State": {"issued-a"}}})
	ObserveCodexFingerprintTurnState(ctx, b, &http.Response{StatusCode: 200, Header: http.Header{"X-Codex-Turn-State": {"issued-b"}}})
	headers := http.Header{"X-Codex-Turn-State": {"unknown", "issued-a", "issued-b", ""}, "x-codex-turn-state": {"issued-a"}, "Other": {"unchanged"}}
	GuardCodexFingerprintTurnState(ctx, b, headers)
	want := http.Header{"X-Codex-Turn-State": {"unknown", "issued-b", ""}, "Other": {"unchanged"}}
	if !reflect.DeepEqual(headers, want) {
		t.Fatalf("all known-foreign occurrences must be removed without changing other values: %v", headers)
	}
	ObserveCodexFingerprintTurnState(ctx, b, &http.Response{StatusCode: 101, Header: http.Header{"X-Codex-Turn-State": {"issued-a"}}})
	shared := http.Header{"X-Codex-Turn-State": {"issued-a"}}
	GuardCodexFingerprintTurnState(ctx, b, shared)
	if shared.Get("X-Codex-Turn-State") != "issued-a" {
		t.Fatal("ambiguous multi-issuer state was stripped")
	}
}

func TestCodexFingerprintTurnStateDisabledGatesDoNotAllocate(t *testing.T) {
	prior := codexFingerprintTurnStates.Swap(nil)
	t.Cleanup(func() { codexFingerprintTurnStates.Store(prior) })
	ctx, auth, _ := turnStateScopeFixture(t, "caller", "account-a", "", "seed-a")
	apiKey := auth.Clone()
	apiKey.Attributes = map[string]string{"api_key": "synthetic-key"}
	other := auth.Clone()
	other.Provider = "claude"
	off := WithCodexFingerprintSnapshot(ctx, nil)
	for _, candidate := range []struct {
		ctx  context.Context
		auth *cliproxyauth.Auth
	}{
		{off, auth}, {WithCodexFingerprintSnapshot(ctx, &CodexFingerprintSnapshot{Mode: config.CodexFingerprintOff}), auth}, {ctx, apiKey}, {ctx, other},
	} {
		headers := http.Header{"X-Codex-Turn-State": {"opaque"}}
		ObserveCodexFingerprintTurnState(candidate.ctx, candidate.auth, &http.Response{StatusCode: 200, Header: headers})
		GuardCodexFingerprintTurnState(candidate.ctx, candidate.auth, headers)
		if codexFingerprintTurnStates.Load() != nil || headers.Get("X-Codex-Turn-State") != "opaque" {
			t.Fatal("an off, API-key or foreign-provider call created or used provenance")
		}
	}
}

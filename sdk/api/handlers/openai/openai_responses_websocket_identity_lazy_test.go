package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func assertNoIdentityHistoryKey(t *testing.T, key string) {
	t.Helper()
	defaultWebsocketToolSessionRefs.mu.Lock()
	refs := defaultWebsocketToolSessionRefs.counts[key]
	defaultWebsocketToolSessionRefs.mu.Unlock()
	if refs != 0 {
		t.Fatalf("closed owner retained %d cache references", refs)
	}
	for _, cache := range []*websocketToolOutputCache{defaultWebsocketToolCallCache, defaultWebsocketToolOutputCache} {
		cache.mu.Lock()
		_, exists := cache.sessions[key]
		cache.mu.Unlock()
		if exists {
			t.Fatal("closed owner recreated a cache session")
		}
	}
}

func TestCodexIdentityWebsocketHistoryLazyOutsideScope(t *testing.T) {
	for _, branch := range []string{"off", "unconfigured", "credential_off", "api_key", "actual_siwc"} {
		t.Run(branch, func(t *testing.T) {
			session := t.Name()
			identityHistoryRetain(t, session)
			identityHistorySeed(session, "LEGACY_OUTPUT")
			original := identityHistoryPayload("")
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
			var slot websocketIdentityHistorySlot
			defer slot.close()
			prepare, handle := slot.preparation(session, original, legacy, legacyTurn)
			if prepare == nil || handle != legacyTurn || slot.history != nil || handle.redirect.Load() != nil {
				t.Fatal("registration allocated an identity holder or activated history")
			}
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			auth := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account", "access_token": "outer-token"}}
			switch branch {
			case "off":
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			case "unconfigured":
				cfg.Codex.IdentityConvergence.Mode = ""
			case "credential_off":
				auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
			case "api_key":
				auth.Attributes = map[string]string{"api_key": "synthetic-key"}
			case "actual_siwc":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-token", "account_id": "siwc-account"}
			}
			ctx := core.WithWebsocketHistoryPreparation(t.Context(), prepare, handle.resetIdentityHistory)
			_, prepared, _, err := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, auth, core.Request{Payload: legacy}, core.Options{})
			if err != nil || !bytes.Equal(prepared.Payload, legacy) || slot.history != nil || handle.redirect.Load() != nil || handle.identityInput != nil {
				t.Fatal("outside-scope preparation changed legacy payload or activated identity state")
			}
			handle.recordResponse([]byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"new-call","name":"lookup","arguments":"{}"}}`))
			handle.commit()
			if _, exists := defaultWebsocketToolCallCache.get(session, "new-call"); !exists {
				t.Fatal("outside-scope response no longer committed into original legacy cache")
			}
		})
	}
	t.Run("empty_session", func(t *testing.T) {
		var slot websocketIdentityHistorySlot
		prepare, handle := slot.preparation("", nil, nil, nil)
		if prepare != nil || handle != nil || slot.history != nil {
			t.Fatal("empty session created a history callback or holder")
		}
		slot.close()
		if slot.history != nil {
			t.Fatal("close activated unused history")
		}
	})
}

func TestCodexIdentityWebsocketHistoryLazyRetryToOff(t *testing.T) {
	for _, branch := range []string{"global_off", "credential_off", "api_key", "actual_siwc"} {
		t.Run(branch, func(t *testing.T) {
			session := t.Name()
			identityHistoryRetain(t, session)
			identityHistorySeed(session, "LEGACY_OUTPUT")
			original := identityHistoryPayload("")
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
			var slot websocketIdentityHistorySlot
			defer slot.close()
			prepare, handle := slot.preparation(session, original, legacy, legacyTurn)
			ctx := core.WithWebsocketHistoryPreparation(t.Context(), prepare, handle.resetIdentityHistory)
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			auth := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account", "access_token": "outer-token"}}
			req := core.Request{Payload: legacy}
			_, on, _, err := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, auth, req, core.Options{})
			if err != nil || handle.redirect.Load() == nil || slot.history == nil || bytes.Contains(on.Payload, []byte("LEGACY_OUTPUT")) {
				t.Fatalf("enabled attempt did not establish an isolated owner: %v", err)
			}
			previousOwner := handle.redirect.Load()
			previousKey := previousOwner.sessionKey
			nextAuth := auth.Clone()
			switch branch {
			case "global_off":
				cfg = &config.Config{}
			case "credential_off":
				nextAuth.Metadata[config.CodexConvergenceMetadataKey] = "off"
			case "api_key":
				nextAuth.Attributes = map[string]string{"api_key": "synthetic-key"}
			case "actual_siwc":
				nextAuth.Metadata["use_siwc"] = true
				nextAuth.Metadata["siwc"] = map[string]any{"access_token": "siwc-token", "account_id": "siwc-account"}
			}
			// Bootstrap dispatch retains the original request and preparation context.
			_, off, _, err := helps.PrepareCodexIdentityWebsocketHistory(ctx, cfg, nextAuth, req, core.Options{})
			if err != nil || !bytes.Equal(off.Payload, legacy) || handle.redirect.Load() != nil || handle != legacyTurn {
				t.Fatal("outside-scope retry retained the prior owner or rebuilt its legacy input")
			}
			handle.recordResponse([]byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"off-retry-call","name":"lookup","arguments":"{}"}}`))
			handle.commit()
			if _, exists := defaultWebsocketToolCallCache.get(session, "off-retry-call"); !exists {
				t.Fatal("off retry did not commit to its original legacy scope")
			}
			if _, exists := defaultWebsocketToolCallCache.get(previousKey, "off-retry-call"); exists {
				t.Fatal("off retry committed into the abandoned on owner's cache")
			}
			if _, exists := defaultWebsocketToolCallCache.get(previousKey, "shared-call"); exists {
				t.Fatal("failed enabled attempt committed unaccepted input")
			}
		})
	}
}

func TestCodexIdentityWebsocketHistoryLazyCloseFence(t *testing.T) {
	for _, point := range []string{"before_activation", "before_preparation", "before_commit"} {
		t.Run(point, func(t *testing.T) {
			session := t.Name()
			identityHistoryRetain(t, session)
			original := identityHistoryPayload("OUTPUT")
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
			var slot websocketIdentityHistorySlot
			prepare, handle := slot.preparation(session, original, legacy, legacyTurn)
			key := "codex-owner:owner:" + session
			if point == "before_preparation" {
				slot.activate()
			}
			if point == "before_commit" {
				if _, err := prepare("owner", legacy, false); err != nil {
					t.Fatal(err)
				}
			}
			slot.close()
			if result, err := prepare("owner", legacy, false); !errors.Is(err, context.Canceled) || result != nil {
				t.Fatalf("late preparation did not stop after close: %s, %v", result, err)
			}
			if point == "before_activation" && slot.history != nil {
				t.Fatal("late preparation initialized a closed slot")
			}
			if point == "before_commit" {
				handle.recordResponse([]byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"late-call","name":"lookup","arguments":"{}"}}`))
				handle.commit()
			}
			if slot.history != nil && slot.history.retain(key) {
				t.Fatal("closed history allowed another retain")
			}
			assertNoIdentityHistoryKey(t, key)
		})
	}
}

func TestCodexIdentityWebsocketHistoryLazyCloseRace(t *testing.T) {
	for i := 0; i < 128; i++ {
		session := fmt.Sprintf("%s/%d", t.Name(), i)
		original := identityHistoryPayload("OUTPUT")
		legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
		var slot websocketIdentityHistorySlot
		prepare, handle := slot.preparation(session, original, legacy, legacyTurn)
		start := make(chan struct{})
		var group sync.WaitGroup
		group.Add(2)
		go func() {
			defer group.Done()
			<-start
			if _, err := prepare("owner", legacy, false); err != nil {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("unexpected preparation error: %v", err)
				}
				return
			}
			handle.recordResponse([]byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"race-call","name":"lookup","arguments":"{}"}}`))
			handle.commit()
		}()
		go func() {
			defer group.Done()
			<-start
			slot.close()
		}()
		close(start)
		group.Wait()
		assertNoIdentityHistoryKey(t, "codex-owner:owner:"+session)
	}
}

func TestCodexIdentityWebsocketHistoryLazyCredentialOverride(t *testing.T) {
	for _, actualOAuth := range []bool{false, true} {
		t.Run(fmt.Sprintf("ordinary_oauth_%t", actualOAuth), func(t *testing.T) {
			session := t.Name()
			original := identityHistoryPayload("OUTPUT")
			legacy, legacyTurn := prepareResponsesWebsocketFallbackTurn(session, original)
			var slot websocketIdentityHistorySlot
			defer slot.close()
			prepare, handle := slot.preparation(session, original, legacy, legacyTurn)
			auth := &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{
				"account_id": "account", "access_token": "outer-token", "use_siwc": true,
				"siwc":                             map[string]any{"access_token": "siwc-token", "account_id": "siwc-account"},
				config.CodexConvergenceMetadataKey: "device",
			}}
			opts := core.Options{Headers: make(http.Header)}
			if actualOAuth {
				opts.Headers.Set("User-Agent", "codex_cli_rs/0.77.0")
			}
			ctx := core.WithWebsocketHistoryPreparation(t.Context(), prepare, handle.resetIdentityHistory)
			if _, _, _, err := helps.PrepareCodexIdentityWebsocketHistory(ctx, &config.Config{}, auth, core.Request{Payload: legacy}, opts); err != nil {
				t.Fatal(err)
			}
			if (slot.history != nil) != actualOAuth || (handle.redirect.Load() != nil) != actualOAuth {
				t.Fatal("credential override did not follow the actual authentication branch")
			}
		})
	}
}

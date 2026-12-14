package executor

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexFingerprintSocketIsNotALogicalSource(t *testing.T) {
	const owner = "gateway-generated-transport"
	for _, tc := range []struct {
		name, optionsID, requestID, sourceHeader, claudeScope, want string
	}{
		{name: "owner-only", optionsID: owner, requestID: owner},
		{name: "explicit-options", optionsID: "explicit", requestID: owner, want: "explicit"},
		{name: "explicit-request", optionsID: owner, requestID: "independent", want: "independent"},
		{name: "original-header", optionsID: owner, requestID: owner, sourceHeader: "original", want: "original"},
		{name: "claude-scope", optionsID: owner, requestID: owner, claudeScope: "known", want: "claude:known:agent:main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := core.WithDownstreamWebsocketSession(t.Context(), owner)
			req := core.Request{Payload: []byte(`{"input":[]}`), Metadata: map[string]any{core.ExecutionSessionMetadataKey: tc.requestID}}
			opts := core.Options{Metadata: map[string]any{core.ExecutionSessionMetadataKey: tc.optionsID}, Headers: http.Header{}}
			opts.Headers.Set("Session-Id", tc.sourceHeader)
			opts.Headers.Set(helps.ClaudeCodeSessionHeader, tc.claudeScope)
			prepared, err := helps.PrepareCodexFingerprint(ctx, fingerprintWebsocketConfig(config.CodexFingerprintSession), fingerprintExecutorAuth("http://localhost"), req, opts)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := helps.CodexFingerprintFromContext(prepared)
			if snapshot.Source.Session != tc.want || (snapshot.Thread == snapshot.Session) != (tc.want == "") {
				t.Fatalf("session source %q, T=S %t, want %q", snapshot.Source.Session, snapshot.Thread == snapshot.Session, tc.want)
			}
			if core.DownstreamWebsocketSessionID(prepared) != owner || req.Metadata[core.ExecutionSessionMetadataKey] != tc.requestID {
				t.Fatal("capturing identity modified the transport owner")
			}
		})
	}
}

func TestCodexFingerprintHTTPCallerCacheFallback(t *testing.T) {
	const caller = "synthetic-caller"
	ctx := usage.WithAPIKey(t.Context(), caller)
	captures := make(chan fingerprintRequestCapture, 1)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	auth := fingerprintExecutorAuth(server.URL)
	req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"messages":[{"role":"user","content":"test"}]}`), Metadata: map[string]any{core.ParentSessionIDMetadataKey: "parent"}}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAI}
	if _, err := NewCodexExecutor(cfg).Execute(ctx, auth, req, opts); err != nil {
		t.Fatal(err)
	}
	wire := <-captures
	want := uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api:codex:prompt-cache:"+caller)).String()
	if got := ojson.GetBytes(wire.body, "prompt_cache_key").String(); got != want {
		t.Errorf("caller-scoped HTTP cache = %q, want %q", got, want)
	}
	prepared, err := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(ctx, auth, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	if ojson.GetBytes(prepared.clientBody, "prompt_cache_key").Exists() || prepared.wsHeaders.Get("Conversation_id") != "" {
		t.Fatal("WS injected the HTTP-only caller cache fallback")
	}
}

func TestCodexFingerprintCacheConstructionOrigin(t *testing.T) {
	const logical = "actual-logical-operation"
	for _, parent := range []bool{false, true} {
		for _, explicit := range []bool{false, true} {
			t.Run(fmt.Sprintf("parent=%t/caller_supplied=%t", parent, explicit), func(t *testing.T) {
				meta := map[string]any{core.ExecutionSessionMetadataKey: logical}
				if parent {
					meta[core.ParentSessionIDMetadataKey] = "parent-context"
				}
				doc := ojson.NewDocString(`{"input":[]}`)
				// Use the exact same literal to rule out equality as provenance.
				explicitValue := helps.ProviderSessionUUID("codex", meta)
				if explicit {
					if err := doc.Set("prompt_cache_key", explicitValue); err != nil {
						t.Fatal(err)
					}
				}
				source := "gateway-session-default"
				if explicit {
					source = "client-explicit-or-inherited"
				}
				checkCodexFingerprintCacheOrigin(t, t.Context(), meta, doc.Bytes(), explicitValue, explicit, source)
			})
		}
	}
}

func TestCodexFingerprintSocketCacheOwnership(t *testing.T) {
	const owner = "generated-socket-execution-id"
	ctx := core.WithDownstreamWebsocketSession(t.Context(), owner)
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		id       string
		parent   bool
		preserve bool
	}{
		{"socket", ctx, owner, false, true},
		{"socket_parent", ctx, owner, true, true},
		{"socket_rewrapped", core.WithDownstreamWebsocket(ctx), owner, false, true},
		{"logical_child", ctx, "independent-logical-child", true, false},
		{"detached_operation", core.WithoutWebsocketTransport(ctx), "new-logical-session", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := map[string]any{core.ExecutionSessionMetadataKey: tc.id}
			if tc.parent {
				meta[core.ParentSessionIDMetadataKey] = "parent-context"
			}
			source := "gateway-session-default"
			if tc.preserve {
				source = "gateway-socket-default"
			}
			checkCodexFingerprintCacheOrigin(t, tc.ctx, meta, []byte(`{"input":[]}`), helps.ProviderSessionUUID("codex", meta), tc.preserve, source)
		})
	}
}

func checkCodexFingerprintCacheOrigin(t *testing.T, ctx context.Context, meta map[string]any, payload []byte, existing string, preserve bool, source string) {
	t.Helper()
	captures := make(chan fingerprintRequestCapture, 1)
	server := fingerprintCaptureServer(t, captures)
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	auth := fingerprintExecutorAuth(server.URL)
	req := core.Request{Model: "gpt-6-astra", Payload: payload, Metadata: meta}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Metadata: meta, Headers: http.Header{"Session-Id": {"origin-s"}}}
	if _, err := NewCodexExecutor(cfg).Execute(ctx, auth, req, opts); err != nil {
		t.Fatal(err)
	}
	wire := <-captures
	prepared, err := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(ctx, auth, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.fingerprint.Source.CacheSource != source {
		t.Errorf("recorded source %q, want %q", prepared.fingerprint.Source.CacheSource, source)
	}
	want := prepared.fingerprint.Session
	if preserve {
		want = existing
	}
	for path, body := range map[string][]byte{"HTTP": wire.body, "WS": prepared.clientBody} {
		if got := ojson.GetBytes(body, "prompt_cache_key").String(); got != want {
			t.Errorf("%s cache = %q, want %q (reported source %s)", path, got, want, prepared.fingerprint.Source.CacheSource)
		}
	}
	if got := prepared.wsHeaders.Get("Conversation_id"); got != existing {
		t.Errorf("WS handshake correlation = %q, want original %q", got, existing)
	}
}

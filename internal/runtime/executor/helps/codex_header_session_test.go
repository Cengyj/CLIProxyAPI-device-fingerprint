package helps

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func resolveCodexTestCache(t *testing.T, ctx context.Context, req core.Request, opts core.Options, doc *ojson.Doc) CodexPromptCacheBinding {
	t.Helper()
	binding, err := ResolveCodexPromptCache(ctx, req, opts, doc)
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

func TestCodexHeaderSessionValidation(t *testing.T) {
	maxASCII := strings.Repeat("x", 256)
	maxUTF8 := strings.Repeat("界", 85) + "a"
	for _, tc := range []struct {
		name    string
		headers http.Header
		want    string
	}{
		{"id", http.Header{"X-Session-ID": {"  S1  "}}, "header:S1"},
		{"affinity", http.Header{"x-SeSsIoN-AfFiNiTy": {" S1 "}}, "affinity:S1"},
		{"id wins", http.Header{"X-Session-Id": {"S1"}, "X-Session-Affinity": {"other"}}, "header:S1"},
		{"equal values", http.Header{"x-session-id": {"S1", " S1 "}, "X-Session-Id": {"S1"}}, "header:S1"},
		{"conflict", http.Header{"X-Session-Id": {"S1", "S2"}}, ""},
		{"split case conflict", http.Header{"X-Session-Affinity": {"S1"}, "x-session-affinity": {"S2"}}, ""},
		{"conflict with alternative", http.Header{"X-Session-ID": {"S1", "S2"}, "X-Session-Affinity": {"other"}}, ""},
		{"empty value list", http.Header{"X-Session-Id": nil}, ""},
		{"blank", http.Header{"X-Session-Id": {"   "}}, ""},
		{"empty duplicate", http.Header{"X-Session-Id": {"S1", ""}}, ""},
		{"control before trim", http.Header{"X-Session-Id": {"\tS1"}}, ""},
		{"control", http.Header{"X-Session-Affinity": {"one\r\ntwo"}}, ""},
		{"C1 control", http.Header{"X-Session-ID": {"one\u0085two"}}, ""},
		{"invalid utf8", http.Header{"X-Session-Id": {"bad\xff"}}, ""},
		{"256 bytes", http.Header{"X-Session-Id": {" " + maxASCII + " "}}, "header:" + maxASCII},
		{"257 bytes", http.Header{"X-Session-Id": {maxASCII + "b"}}, ""},
		{"utf8 256 bytes", http.Header{"X-Session-Affinity": {maxUTF8}}, "affinity:" + maxUTF8},
		{"utf8 257 bytes", http.Header{"X-Session-Affinity": {maxUTF8 + "b"}}, ""},
		{"native", http.Header{"X-Session-ID": {"S1"}, "Session-Id": {"native"}}, ""},
		{"native underscore", http.Header{"X-Session-Affinity": {"S1"}, "session_id": {"native"}}, ""},
		{"oversize native", http.Header{"X-Session-ID": {"S1"}, "Session-Id": {maxASCII + "b"}}, ""},
		{"ambiguous agent", http.Header{"X-Session-ID": {"S1"}, "x-agent-id": {"A"}, "X-Agent-ID": {"B"}}, ""},
		{"ambiguous parent", http.Header{"X-Session-Affinity": {"S1"}, "x-parent-session-affinity": {"P1", "P2"}}, ""},
		{"ambiguous parent agent", http.Header{"X-Session-ID": {"S1"}, "X-Agent-Id": {"A"}, "X-Parent-Agent-ID": {"P1"}, "x-parent-agent-id": {"P2"}}, ""},
		{"invalid agent", http.Header{"X-Session-ID": {"S1"}, "X-Agent-Id": {"a\nb"}}, ""},
		{"Claude Code", http.Header{"X-Session-ID": {"S1"}, ClaudeCodeSessionHeader: {"claude"}}, ""},
		{"http session", http.Header{"X-Session-ID": {"S1"}, "X-Http-Session-Id": {"http"}}, ""},
		{"client request only", http.Header{"X-Client-Request-Id": {"S1"}}, ""},
		{"lower priority request id", http.Header{"X-Client-Request-Id": {"R1"}, "X-Session-Id": {"S1"}}, "header:S1"},
		{"reserved segment", http.Header{"X-Session-ID": {"alpha:agent:beta"}}, "header:alpha:agent~;beta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := core.Options{Headers: tc.headers, SourceFormat: translator.FormatOpenAIResponse,
				Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}}
			original := opts.Headers.Clone()
			got := resolveCodexTestCache(t, t.Context(), core.Request{}, opts, nil)
			want := ""
			if tc.want != "" {
				want = stableProviderSessionUUID("codex", "header-session-v1", "scope\x00"+session.BoundSessionIdentity(tc.want))
			}
			if got.ID != want || got.fromHeader != (want != "") {
				t.Fatalf("binding = %+v, want header key %q", got, want)
			}
			if !reflect.DeepEqual(original, opts.Headers) {
				t.Fatal("modified caller headers")
			}
		})
	}
}

func TestCodexHeaderSessionCallerScope(t *testing.T) {
	ws, empty := "  frontend  ", "  "
	for _, tc := range []struct {
		name                   string
		captured               *string
		opt, req, apiKey, want string
	}{
		{"captured", &ws, "opt", "req", "api-key", "frontend"},
		{"captured empty", &empty, "opt", "req", "api-key", ""},
		{"options", nil, " opt ", "req", "api-key", "opt"},
		{"request", nil, " ", " req ", "api-key", "req"},
		{"context", nil, "", "", "api-key", session.CallerScope("api-key")},
		{"none", nil, "", "", "", ""},
		{"invalid separator", nil, "bad\x00scope", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := usage.WithCapturedIdentity(t.Context(), tc.apiKey, "test")
			req := core.Request{Metadata: map[string]any{core.CallerScopeMetadataKey: tc.req}}
			opts := core.Options{SourceFormat: translator.FormatClaude, Headers: http.Header{"X-Session-Id": {"S1"}},
				Metadata: map[string]any{core.CallerScopeMetadataKey: tc.opt}, WebsocketCallerScope: tc.captured}
			expected := ""
			if tc.want != "" {
				expected = stableProviderSessionUUID("codex", "header-session-v1", tc.want+"\x00header:S1")
			}
			if got := resolveCodexTestCache(t, ctx, req, opts, nil); got.ID != expected {
				t.Fatalf("key = %q, want %q", got.ID, expected)
			}
			if tc.captured != nil {
				usage.SetCapturedAPIKey(ctx, "home-usage-key")
				opts.Metadata[core.CallerScopeMetadataKey] = session.CallerScope("forwarded")
				if got := resolveCodexTestCache(t, ctx, req, opts, nil); got.ID != expected {
					t.Fatalf("Home changed the captured caller binding to %q", got.ID)
				}
			}
		})
	}
}

func TestCodexHeaderSessionPriority(t *testing.T) {
	const (
		source = translator.FormatOpenAIResponse
		chat   = translator.FormatOpenAI
		claude = translator.FormatClaude
	)
	execution := map[string]any{core.ExecutionSessionMetadataKey: "execution"}
	derived := map[string]any{core.DerivedSessionIDMetadataKey: "derived"}
	execID, derivedID := ProviderSessionUUID("codex", execution), ProviderSessionUUID("codex", derived)
	ctx := usage.WithAPIKey(t.Context(), "test-client")
	headers := http.Header{"X-Session-Id": {"thread"}}
	claudeHeaders := headers.Clone()
	claudeHeaders.Set(ClaudeCodeSessionHeader, "abc")
	claudeHeaders.Set(ClaudeCodeAgentHeader, "child")
	code, _, err := ClaudeCodePromptCache(t.Context(), "gpt-5.5", nil, claudeHeaders)
	if err != nil || code.ID == "" {
		t.Fatalf("Claude Code reference = %v, %v", code, err)
	}
	root, _, errRoot := ClaudeCodePromptCache(t.Context(), "gpt-5.5", nil, http.Header{ClaudeCodeSessionHeader: {"abc"}})
	if errRoot != nil || root.ID == "" || root.ID == code.ID {
		t.Fatalf("Claude root reference = %v, %v", root, errRoot)
	}
	legacy := uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api:codex:prompt-cache:test-client")).String()
	header := stableProviderSessionUUID("codex", "header-session-v1", session.CallerScope("test-client")+"\x00header:thread")
	for _, tc := range []struct {
		name              string
		format            translator.Format
		headers           http.Header
		reqMeta, optsMeta map[string]any
		payload, want     string
	}{
		{"claude header", claude, claudeHeaders, execution, derived, `{}`, code.ID},
		{"claude metadata", claude, headers, nil, execution, `{"metadata":{"user_id":"{\"session_id\":\"abc\"}"}}`, root.ID},
		{"claude legacy id", claude, headers, derived, nil, `{"metadata":{"user_id":"user_device_session_abc"}}`, root.ID},
		{"bare user", claude, nil, nil, nil, `{"metadata":{"user_id":"not-a-session"}}`, ""},
		{"bare user with session", claude, headers, nil, nil, `{"metadata":{"user_id":"not-a-session"}}`, header},
		{"client chat", chat, headers, nil, execution, `{"prompt_cache_key":"  client  "}`, "client"},
		{"client responses", source, headers, execution, derived, `{"prompt_cache_key":"client"}`, "client"},
		{"empty key", source, headers, nil, nil, `{"prompt_cache_key":" "}`, header},
		{"non string key", chat, headers, nil, nil, `{"prompt_cache_key":42}`, header},
		{"request execution", chat, headers, execution, derived, `{}`, execID},
		{"options execution", source, headers, nil, execution, `{}`, execID},
		{"options execution beats derived", source, headers, derived, execution, `{}`, execID},
		{"request derived", source, headers, derived, nil, `{}`, derivedID},
		{"options derived", claude, headers, nil, derived, `{}`, derivedID},
		{"canonical only", source, nil, map[string]any{core.CanonicalSessionIDMetadataKey: "header:stale"}, nil, `{}`, ""},
		{"LCP only", source, nil, nil, map[string]any{core.LCPAffinitySessionIDMetadataKey: "lcp:v1:1"}, `{}`, ""},
		{"legacy chat", chat, nil, nil, nil, `{}`, legacy},
		{"invalid header chat", chat, http.Header{"X-Session-ID": {"bad\nvalue"}}, nil, nil, `{}`, legacy},
		{"header beats legacy chat", chat, headers, nil, nil, `{}`, header},
		{"case insensitive", translator.FromString(" OpenAI-Response "), headers, nil, nil, `{}`, header},
		{"native codex", translator.FormatCodex, headers, nil, execution, `{}`, ""},
		{"native execution", translator.FormatCodex, headers, execution, nil, `{}`, execID},
		{"lite metadata", source, headers, nil, nil, `{"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":true}}`, ""},
		{"image", translator.FromString("openai-image"), headers, nil, nil, `{}`, ""},
		{"other", translator.FormatGemini, headers, nil, nil, `{}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := core.Request{Model: "alias", Payload: []byte(tc.payload), Metadata: tc.reqMeta}
			opts := core.Options{SourceFormat: tc.format, Headers: tc.headers, Metadata: tc.optsMeta}
			got := resolveCodexTestCache(t, ctx, req, opts, ojson.NewDocString(`{"model":"gpt-5.5"}`))
			if got.ID != tc.want || got.fromHeader != (tc.want == header) {
				t.Fatalf("binding = %+v, want %q", got, tc.want)
			}
		})
	}
	for _, format := range []translator.Format{claude, chat, source} {
		doc := ojson.NewDocString(`{"prompt_cache_key":"translated"}`)
		got := resolveCodexTestCache(t, ctx, core.Request{}, core.Options{SourceFormat: format, Headers: headers}, doc)
		if got.Apply(doc) || got.SessionHeader(doc) != "" || doc.Get("prompt_cache_key").Str != "translated" {
			t.Errorf("%s replaced an existing translated key or created a transport binding", format)
		}
	}
}

func TestCodexSubagentSessionHierarchy(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		headers                            http.Header
		original, sessionID, parent, agent string
	}{
		{"agent only", http.Header{"X-Agent-Id": {"worker"}}, "", "header:S:agent:worker", "header:S", "worker"},
		{"explicit parent", http.Header{"X-Agent-Id": {"worker"}, "X-Parent-Session-Id": {"P"}}, "", "header:S", "header:P", "worker"},
		{"identical aliases", http.Header{"X-Agent-Id": {"worker"}, "x-agent-id": {" worker "}, "X-Parent-Session-Id": {"P", " P "}}, "", "header:S", "header:P", "worker"},
		{"parent only", http.Header{"X-Parent-Session-Id": {"P"}}, "", "header:S", "header:P", "subagent"},
		{"nested agent", http.Header{"X-Parent-Agent-Id": {"boss"}, "X-Agent-Id": {"worker"}}, "", "header:S:agent:worker", "header:S:agent:boss", "worker"},
		{"original body", http.Header{"X-Agent-Id": {"ignored"}}, `{"metadata":{"agent_id":"body","parent_session_id":"P"}}`, "header:S:agent:body", "header:P", "body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.headers.Set("X-Session-ID", "S")
			req := core.Request{Payload: []byte(`{"input":"turn"}`)}
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: tc.headers,
				Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}, OriginalRequest: []byte(tc.original)}
			canonical := EnsureCodexSessionContext(t.Context(), opts, req.Payload)
			if got := util.SessionIDFromContext(canonical); got != tc.sessionID || len(opts.Metadata) != 1 {
				t.Fatalf("context identity=%q, caller metadata=%v", got, opts.Metadata)
			}
			req, opts = session.Enrich(req, opts)
			got := resolveCodexTestCache(t, canonical, req, opts, nil)
			want := stableProviderSessionUUID("codex", "header-subagent-v1", strings.Join([]string{"scope", tc.sessionID, tc.parent, tc.agent}, "\x00"))
			if !got.fromHeader || got.ID != want {
				t.Fatalf("binding = %+v, want %q", got, want)
			}
		})
	}
}
func TestCodexHeaderSessionOriginalAndCurrentPayload(t *testing.T) {
	claude, _, err := ClaudeCodePromptCache(t.Context(), "gpt-5.5", nil, http.Header{ClaudeCodeSessionHeader: {"abc"}})
	if err != nil || claude.ID == "" {
		t.Fatalf("Claude Code reference = %v, %v", claude, err)
	}
	const code = `{"metadata":{"user_id":"user_device_session_abc"}}`
	const explicit = `{"prompt_cache_key":"client"}`
	const lite = `{"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":true}}`
	for _, tc := range []struct {
		name                    string
		format                  translator.Format
		original, current, want string
	}{
		{"current Lite dialect", translator.FormatOpenAIResponse, `{}`, lite, ""},
		{"original Chat key", translator.FormatOpenAI, explicit, `{}`, "client"},
		{"original Responses key", translator.FormatOpenAIResponse, explicit, `{}`, "client"},
		{"current Responses key", translator.FormatOpenAIResponse, `{}`, explicit, "client"},
		{"original Claude Code", translator.FormatClaude, code, `{}`, claude.ID},
		{"current Claude Code", translator.FormatClaude, `{}`, code, claude.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := core.Request{Model: "gpt-5.5", Payload: []byte(tc.current)}
			opts := core.Options{SourceFormat: tc.format, OriginalRequest: []byte(tc.original),
				Headers: http.Header{"X-Session-Id": {"thread"}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}}
			if got := resolveCodexTestCache(t, t.Context(), req, opts, nil); got.ID != tc.want || got.fromHeader {
				t.Fatalf("binding = %+v, want %q without generic fallback", got, tc.want)
			}
		})
	}
}

func TestCodexHeaderSessionLegacyBindings(t *testing.T) {
	ctx := usage.WithAPIKey(t.Context(), "test-client")
	empty := ""
	opts := core.Options{Headers: http.Header{"X-Session-Id": {"thread"}}, SourceFormat: translator.FormatOpenAI, WebsocketCallerScope: &empty}
	legacy := uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api:codex:prompt-cache:test-client")).String()
	if got := resolveCodexTestCache(t, ctx, core.Request{}, opts, nil); got.ID != legacy || got.fromHeader {
		t.Fatalf("unknown captured caller changed legacy Chat fallback: %+v", got)
	}
	for _, tc := range []struct{ key, want string }{
		{"client-key", "client-key"}, {"line\r\nInjected: bad", ""}, {"a\x00b", ""},
	} {
		doc := ojson.NewDocString(`{}`)
		binding := CodexPromptCacheBinding{ID: tc.key}
		if !binding.Apply(doc) || doc.Get("prompt_cache_key").Str != tc.key {
			t.Fatal("client key was not preserved in the body")
		}
		if err := doc.Delete("prompt_cache_key"); err != nil {
			t.Fatal(err)
		}
		h := binding.WebsocketHeaders(doc)
		if got := binding.SessionHeader(doc); got != tc.want || h.Get("Conversation_id") != tc.want || strings.Join(h["session_id"], "") != tc.want {
			t.Fatalf("legacy transport identity after filtering: HTTP=%q WS=%v, want %q", got, h, tc.want)
		}
	}
}

package executor

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexResponsesConversationHeaderProjection(t *testing.T) {
	peer, received := fingerprintHTTPServer(t, false)
	send := func(mode, caller, member, original string) (http.Header, ojson.Result) {
		t.Helper()
		auth := fingerprintHTTPAuth(peer.URL)
		auth.Metadata["plan_type"] = "team"
		auth.Metadata["chatgpt_user_id"] = member
		auth.Metadata["codex_installation_id"] = fingerprintOperatorID
		exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
		h := http.Header{"Session-Id": {"from-header", "another"}, "Session_id": {"spoof", "again"}, "Conversation_id": {"spoof"}, "Thread-Id": {"thread", "second"}, "X-Client-Request-Id": {"request", "repeat"}, "X-Codex-Window-Id": {"window"}}
		origH := h.Clone()
		opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: h, OriginalRequest: []byte(original), Metadata: map[string]any{core.CallerScopeMetadataKey: caller}}
		req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"hi","prompt_cache_key":"x","client_metadata":{"session_id":"x"}}`)}
		fingerprintRunHTTP(t, t.Context(), exec, auth, req, opts, mode == "session")
		if !reflect.DeepEqual(origH, h) {
			t.Fatal("modified ingress headers")
		}
		wire := <-received
		return wire.headers, ojson.ParseBytes(wire.body)
	}
	const raw = `{"prompt_cache_key":"x","client_metadata":{"session_id":"x"}}`
	var c string
	for _, mode := range []string{"device", "session", "full"} {
		h, b := send(mode, "caller-A", "member-A", raw)
		conv := h.Values("conversation_id")
		if len(conv) != 1 || conv[0] == "" || conv[0] == "x" || conv[0] == "spoof" {
			t.Errorf("%s expected one derived conversation, got %q", mode, conv)
			continue
		}
		if c == "" {
			c = conv[0]
		} else if c != conv[0] {
			t.Error("mode changed conversation")
		}
		s := b.Get("client_metadata.session_id").Str
		if mode == "device" {
			if !reflect.DeepEqual(h.Values("session_id"), conv) || len(h.Values("session-id"))+len(h.Values("thread-id"))+len(h.Values("X-Client-Request-Id")) != 0 || h.Get("X-Codex-Window-Id") != "window" {
				t.Error("device projection", h)
			}
		} else if s == c || !reflect.DeepEqual(h.Values("session_id"), []string{s}) || !reflect.DeepEqual(h.Values("session-id"), []string{s}) || h.Get("X-Client-Request-Id") != h.Get("thread-id") || b.Get("prompt_cache_key").Str != s {
			t.Error("session projection", mode, h)
		}
	}
	for _, tc := range []struct {
		caller, member, raw string
		relation            string
	}{
		{"caller-A", "member-A", `{"prompt_cache_key":" x "}`, "same"},
		{"caller-B", "member-A", raw, "other"}, {"caller-A", "member-B", raw, "other"},
		{"caller-A", "member-A", `{"prompt_cache_key":"y"}`, "other"},
		{"", "member-A", raw, "none"}, {"caller-A", "", raw, "none"},
		{"caller-A", "member-A", `{"client_metadata":{"session_id":"x"}}`, "none"},
		{"caller-A", "member-A", `{"prompt_cache_key":"x","prompt\u005fcache_key":"x"}`, "none"},
	} {
		h, _ := send("device", tc.caller, tc.member, tc.raw)
		got := h.Get("conversation_id")
		if got != h.Get("session_id") || (tc.relation == "none") != (got == "") || tc.relation == "same" && got != c || tc.relation == "other" && got == c {
			t.Errorf("source %q relation %s", tc.raw, tc.relation)
		}
	}
}

func TestCodexResponsesConversationUsesSelectedOuterGrant(t *testing.T) {
	peer, records := fingerprintHTTPServer(t, false)
	auth := fingerprintHTTPAuth(peer.URL)
	delete(auth.Metadata, "account_id")
	auth.Metadata["id_token"] = makeTestCodexRefreshJWT("plus", "outer-account")
	auth.Metadata["use_siwc"] = false
	auth.Metadata["siwc"] = map[string]any{"access_token": "unselected-token", "id_token": makeTestCodexRefreshJWT("plus", "unselected-account")}
	opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Metadata: map[string]any{core.CallerScopeMetadataKey: "caller"}}
	req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"hi","prompt_cache_key":"cache"}`)}
	var conversation string
	for _, mode := range []string{"session", "full", "device"} {
		exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
		fingerprintRunHTTP(t, t.Context(), exec, auth, req, opts, false)
		h := (<-records).headers
		if h.Get("Authorization") != "Bearer oauth-token" {
			t.Fatal("did not select outer grant")
		}
		c := h.Get("Conversation_id")
		if c == "" || conversation != "" && c != conversation {
			t.Errorf("%s did not derive the conversation from the selected outer grant", mode)
		}
		conversation = c
	}
}

func TestCodexResponsesDeviceOperatorHeaders(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name                                                string
			hasCache                                            bool
			credential, model                                   map[string]string
			wantHyphen, wantUnderscore, wantRequest, wantThread string
		}{
			{name: "dynamic alias and omitted fields", hasCache: true,
				credential: map[string]string{"Session-Id": "$X-Client-Request-Id", "Thread-Id": "operator-thread", "X-Client-Request-Id": "$Thread-Id"},
				wantHyphen: "source-request", wantThread: "operator-thread", wantRequest: "source-thread"},
			{name: "unresolved alias retains conversation", hasCache: true,
				credential: map[string]string{"Session-Id": "$Missing-Source"}, wantUnderscore: "(conversation)"},
			{name: "model replaces credential alias", hasCache: true,
				credential: map[string]string{"Session_id": "$X-Client-Request-Id", "X-Client-Request-Id": "lower-precedence"},
				model:      map[string]string{"Session-Id": "model-session", "X-Client-Request-Id": "model-request"}, wantHyphen: "model-session", wantRequest: "model-request"},
			{name: "Mac model with absent cache", model: map[string]string{"User-Agent": "Test Mac OS"}},
			{name: "Mac model with empty explicit alias", hasCache: true,
				model: map[string]string{"User-Agent": "Test Mac OS", "Session-Id": ""}, wantHyphen: "(empty)"},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				peer, records := fingerprintHTTPServer(t, false)
				auth := fingerprintHTTPAuth(peer.URL)
				auth.Metadata["plan_type"] = "plus"
				for k, v := range tc.credential {
					auth.Attributes["header:"+k] = v
				}
				model := "device-operator-test"
				if tc.model != nil {
					registry.GetGlobalRegistry().RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Type: "codex", Config: &registry.ModelConfig{OverrideHeader: tc.model}}})
					t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(t.Name()) })
				}
				src := http.Header{"Session-Id": {"original"}, "Session_id": {"underscore"}, "X-Client-Request-Id": {"source-request"}, "Thread-Id": {"source-thread"}}
				saved := src.Clone()
				opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: src, Metadata: map[string]any{core.CallerScopeMetadataKey: "caller"}}
				raw := []byte(`{"input":"hi"}`)
				if tc.hasCache {
					raw = []byte(`{"input":"hi","prompt_cache_key":"my-cache"}`)
				}
				exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
				fingerprintRunHTTP(t, t.Context(), exec, auth, core.Request{Model: model, Payload: raw}, opts, stream)
				h := (<-records).headers
				c := h.Get("conversation_id")
				if (c != "") != tc.hasCache || c == "my-cache" || !reflect.DeepEqual(saved, src) {
					t.Fatal("wrong original cache/caller projection")
				}
				wantHeader := func(name, want string) {
					t.Helper()
					var values []string
					switch want {
					case "(conversation)":
						values = []string{c}
					case "(empty)":
						values = []string{""}
					case "":
					default:
						values = []string{want}
					}
					if got := h.Values(name); !reflect.DeepEqual(got, values) {
						t.Fatalf("%s = %q, want %q", name, got, values)
					}
				}
				wantHeader("Session-Id", tc.wantHyphen)
				wantHeader("Session_id", tc.wantUnderscore)
				wantHeader("X-Client-Request-Id", tc.wantRequest)
				wantHeader("Thread-Id", tc.wantThread)
			})
		}
	}
}

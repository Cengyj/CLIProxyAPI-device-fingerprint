package executor

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"golang.org/x/net/http/httpguts"
)

func TestCodexHeaderCachePayloadBarrier(t *testing.T) {
	// Fixed UUIDv5 vector for caller "scope" and the SDK identity "header:thread".
	const inferred = "b15305da-f6e1-56a0-af9d-2b34f3635193"
	const quoted = `"` + inferred + `"`
	const payload = `{"model":"gpt-6.3-astra","input":"test"}`
	for _, tc := range []struct {
		name, final string
	}{
		{"keep", quoted},
		{"filter", ""},
		{"same", quoted},
		{"override", `"different"`},
		{"shared", `"public-cache"`},
		{"surrounding spaces", `" ` + inferred + ` "`},
		{"empty", `""`},
		{"null", `null`},
		{"number", `123`},
		{"object", `{"key":"test"}`},
		{"invalid field", `"line\r\nInjected: value"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, handshakes, requests := newCodexCacheUpstream(t, false)
			cfg := &config.Config{}
			models := []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"prompt_cache_key": inferred}}}}
			// The condition requires the inferred key to exist before user rules.
			cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once"}}}
			if tc.final == "" {
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"prompt_cache_key"}}}
			} else if tc.name != "keep" {
				cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: models, Params: map[string]any{"prompt_cache_key": tc.final}}}
			}
			exec := NewCodexAutoExecutor(cfg)
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"X-Session-Id": {"thread"}},
				Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}}
			for _, ws := range []bool{false, true} {
				auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = strconv.FormatBool(ws)
				for _, stream := range []bool{false, true} {
					opts.Stream = stream
					before := helps.PayloadConfigEvaluationCount()
					got := runCodexCacheTurn(t, t.Context(), exec, auth, opts, payload, requests)
					body := ojson.ParseBytes(got.body)
					key := body.Get("prompt_cache_key")
					if count := helps.PayloadConfigEvaluationCount() - before; count != 1 || body.Get("audit").Raw != `["once"]` || key.Raw != tc.final {
						t.Fatalf("ws=%t stream=%t: evaluations=%d audit=%s key=%s want %s", ws, stream, count, body.Get("audit").Raw, key.Raw, tc.final)
					}
					h := got.headers
					if (len(handshakes) == 1) != ws || h.Get("Injected") != "" {
						t.Fatalf("ws=%t: unexpected upgrade or injected header", ws)
					}
					if ws {
						<-handshakes
					}
					transportID := codexSessionHeaderValue(h)
					conversation := h.Get("Conversation_id")
					if !httpguts.ValidHeaderFieldValue(transportID) || !httpguts.ValidHeaderFieldValue(conversation) {
						t.Fatal("invalid cache header")
					}
					if tc.final == quoted {
						if transportID != inferred || (ws && conversation != inferred) || (!ws && conversation != "") {
							t.Fatalf("kept binding: ws=%t session=%q conversation=%q", ws, transportID, conversation)
						}
					} else if transportID == inferred || conversation != "" || (!ws && transportID != "") || (ws && uuid.Validate(transportID) != nil) {
						t.Fatalf("stale binding or lost native fallback: ws=%t session=%q conversation=%q", ws, transportID, conversation)
					}
					if key.Str != "" && tc.final != quoted && transportID == key.Str {
						t.Fatal("replacement cache key became a shared transport session")
					}
				}
			}
		})
	}
}

func TestCodexHeaderCacheSIWCAndNativeSession(t *testing.T) {
	for _, tc := range []struct {
		name           string
		siwc           bool
		session, agent string
	}{
		{"SIWC", true, "b15305da-f6e1-56a0-af9d-2b34f3635193", codexSIWCUserAgent(nil)},
		{"native session", false, "native-id", "outer-ua"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, handshakes, requests := newCodexCacheUpstream(t, false)
			cfg := &config.Config{CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: "outer-ua"}}
			exec := NewCodexAutoExecutor(cfg)
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"X-Session-Id": {"thread"}},
				Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}}
			if tc.siwc {
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-token"}
			} else {
				opts.Headers.Set("Session-Id", tc.session)
			}
			for _, ws := range []bool{false, true} {
				auth.Attributes[cliproxyauth.AttributeHTTPToWebsockets] = strconv.FormatBool(ws)
				got := runCodexCacheTurn(t, t.Context(), exec, auth, opts, `{"model":"gpt-6.3-astra","input":"test"}`, requests)
				h := got.headers
				if (len(handshakes) == 1) != ws || h.Get("User-Agent") != tc.agent || codexSessionHeaderValue(h) != tc.session || h.Get("Conversation_id") != "" {
					t.Fatalf("ws=%t: unexpected user-agent=%q session=%q conversation=%q", ws, h.Get("User-Agent"), codexSessionHeaderValue(h), h.Get("Conversation_id"))
				}
				key := ojson.GetBytesNoCopy(got.body, "prompt_cache_key")
				if tc.siwc {
					if key.Str != tc.session || h.Get("Session_id") != tc.session || h.Get("X-Client-Request-Id") != tc.session || h.Get("Authorization") != "Bearer siwc-token" || h.Get("Originator") != "" {
						t.Error("SIWC session binding or credential selection changed")
					}
				} else if key.Exists() {
					t.Errorf("generic header overrode native session: key=%s", key.Raw)
				}
			}
		})
	}
}

func TestCodexHeaderCacheCompatibilityHelpers(t *testing.T) {
	const input = `{"model":"gpt-6.3-astra","input":"hello"}`
	const originalKey = "b15305da-f6e1-56a0-af9d-2b34f3635193"
	exec := NewCodexExecutor(nil)
	req := core.Request{Model: "gpt-6.3-astra", Payload: []byte(input), Metadata: map[string]any{core.CallerScopeMetadataKey: "scope"}}
	headers := http.Header{"X-Session-Id": {"thread"}}
	for _, ws := range []bool{false, true} {
		count := 0
		ctx := helps.WithPayloadFinalizer(t.Context(), func(body []byte) []byte {
			count++
			doc := ojson.NewDoc(body)
			if got := doc.Get("prompt_cache_key").Str; got != originalKey {
				t.Errorf("before filtering: key=%q, want %q", got, originalKey)
			}
			if err := doc.Delete("prompt_cache_key"); err != nil {
				t.Fatal(err)
			}
			return doc.Bytes()
		})
		var body []byte
		var h http.Header
		if ws {
			var err error
			body, h, err = applyCodexPromptCacheHeadersWithContext(ctx, translator.FormatOpenAIResponse, req, req.Payload, headers)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			r, raw, err := exec.cacheHelper(ctx, translator.FormatOpenAIResponse, "http://localhost/responses", req, req.Payload, nil, headers)
			if err != nil {
				t.Fatal(err)
			}
			if errClose := r.Body.Close(); errClose != nil {
				t.Error(errClose)
			}
			body, h = raw, r.Header
		}
		if count != 1 || ojson.GetBytesNoCopy(body, "prompt_cache_key").Exists() || codexSessionHeaderValue(h) != "" || h.Get("Conversation_id") != "" || string(req.Payload) != input {
			t.Fatalf("ws=%t: evaluations=%d, headers=%v, body=%s", ws, count, h, body)
		}
	}
}

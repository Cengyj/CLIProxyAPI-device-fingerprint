package executor

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// These complete preparation paths must derive each original carrier once.
// Exact expected values are independent Python hashlib/uuid vectors; in
// particular, projecting an already projected value is not idempotent.
func TestCodexIdentityRelationsPreparationSources(t *testing.T) {
	for _, websocket := range []bool{false, true} {
		for _, finalRules := range []bool{false, true} {
			for _, subject := range []struct{ account, id, grant, mapped, installation string }{
				{"account-A", "credential-A", "grant-A", "header-source-1dba61379f224d8b", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
				{"account-A", "other-credential", "updated-grant", "header-source-1dba61379f224d8b", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
				{"account-B", "credential-B", "grant-B", "header-source-541797d6583169bf", "57348c0e-1b2e-4a63-9b0a-c8d7367fe80e"},
			} {
				for _, escaped := range []bool{false, true} {
					t.Run(fmt.Sprintf("ws_%t/final_%t/%s/escaped_%t", websocket, finalRules, subject.id, escaped), func(t *testing.T) {
						cfg := codexIdentityIntegrationConfig()
						if finalRules {
							cfg.Payload = config.PayloadConfig{
								Override: []config.PayloadRule{
									{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"prompt_cache_key": subject.mapped, "client_metadata.session_id": subject.mapped}}}}, Params: map[string]any{"projected_sources_observed": true}},
									{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"prompt_cache_key": "operator-cache", "client_metadata.session_id": "operator-session", "audit_marks.-1": "once"}},
								},
								Filter: []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata.thread_id"}}},
							}
						}
						auth := codexIdentityIntegrationAuth("http://example.invalid")
						auth.ID = subject.id
						auth.Metadata["account_id"] = subject.account
						auth.Metadata["access_token"] = subject.grant
						doc := ojson.NewDocString(`{"model":"gpt-5.4","input":"unchanged business","prompt_cache_key":"header-source","client_metadata":{"x-codex-installation-id":"caller-installation","session_id":"header-source","thread_id":"header-source","x-codex-window-id":"header-source","conversation_id":"business-conversation","x-client-request-id":"business-request"}}`)
						const originalTurn = `{"installation_id":"caller-installation","session_id":"header-source","thread_id":"header-source","window_id":"header-source","turn_id":"business-turn","turn_started_at_unix_ms":9007199254740993,"extension":{"parent_id":"ordinary-parent","value":1e1000}}`
						if errSet := doc.Set("client_metadata.x-codex-turn-metadata", originalTurn); errSet != nil {
							t.Fatal(errSet)
						}
						raw := doc.Bytes()
						if escaped {
							raw = []byte(strings.Replace(string(raw), `"client_metadata"`, `"client_\u006detadata"`, 1))
							raw = []byte(strings.Replace(string(raw), `"unchanged business"`, `"different unrelated business"`, 1))
						}
						original := bytes.Clone(raw)
						req := core.Request{Model: "gpt-5.4", Payload: raw}
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{
							"Session-Id": {"header-source"}, "Thread-Id": {"header-source"}, "X-Codex-Window-Id": {"header-source"}, "X-Client-Request-Id": {"header-source"},
						}}
						beforeHeaders := opts.Headers.Clone()
						var firstBody []byte
						for attempt := 0; attempt < 2; attempt++ {
							var body []byte
							var headers http.Header
							if websocket {
								prepared, errPrepare := NewCodexWebsocketsExecutor(cfg).prepareCodexWebsocketStream(t.Context(), auth, req, opts)
								if errPrepare != nil {
									t.Fatal(errPrepare)
								}
								body, headers = prepared.clientBody, prepared.wsHeaders
							} else {
								ctx := helps.WithPayloadRules(t.Context(), cfg, "codex", req.Model, "codex", "", raw, req, opts, auth)
								request, prepared, errPrepare := NewCodexExecutor(cfg).cacheHelperDocWithOptions(ctx, opts.SourceFormat, "http://example.invalid/responses", req, ojson.NewDoc(raw), auth, opts)
								if errPrepare != nil {
									t.Fatal(errPrepare)
								}
								applyCodexHeaders(request, auth, subject.grant, true, cfg, opts.Headers)
								helps.ApplyCodexIdentityHeaders(request, auth, opts.Headers, req.Model, prepared)
								firstHeaders := request.Header.Clone()
								helps.ApplyCodexIdentityHeaders(request, auth, opts.Headers, req.Model, prepared)
								if !reflect.DeepEqual(firstHeaders, request.Header) {
									t.Fatal("transport retry reapplied identity projection")
								}
								body, headers = prepared, request.Header
							}
							for _, name := range []string{"Session-Id", "Thread-Id", "X-Codex-Window-Id", "X-Client-Request-Id"} {
								if got := headers.Get(name); got != subject.mapped {
									t.Fatalf("%s = %q, want once-derived original %q", name, got, subject.mapped)
								}
							}
							// WS preserves the lowercase session_id spelling. Both
							// transports must retain the aliases from explicit cache.
							for _, name := range []string{"Session_id", "Conversation_id"} {
								var values []string
								for key, entries := range headers {
									if strings.EqualFold(key, name) {
										values = append(values, entries...)
									}
								}
								if len(values) != 1 || values[0] != subject.mapped {
									t.Fatalf("explicit-cache alias %s = %q, want one %q", name, values, subject.mapped)
								}
							}
							actual := ojson.ParseBytes(body)
							wantCache, wantSession := subject.mapped, subject.mapped
							if finalRules {
								wantCache, wantSession = "operator-cache", "operator-session"
								if !actual.Get("projected_sources_observed").Bool() || actual.Get("audit_marks").Raw != `["once"]` || actual.Get("client_metadata.thread_id").Exists() {
									t.Fatalf("final rule ordering, deletion or single append changed: %s", body)
								}
							} else if actual.Get("client_metadata.thread_id").String() != subject.mapped {
								t.Fatalf("thread was derived twice or lost: %s", body)
							}
							if actual.Get("prompt_cache_key").String() != wantCache || actual.Get("client_metadata.session_id").String() != wantSession || actual.Get("client_metadata.x-codex-window-id").String() != subject.mapped || actual.Get("client_metadata.x-codex-installation-id").String() != subject.installation {
								t.Fatalf("body identity or final values changed: %s", body)
							}
							turn := ojson.Parse(actual.Get("client_metadata.x-codex-turn-metadata").String())
							for _, name := range []string{"session_id", "thread_id", "window_id"} {
								if turn.Get(name).String() != subject.mapped {
									t.Fatalf("embedded %s was not derived once: %s", name, turn.Raw)
								}
							}
							if turn.Get("installation_id").String() != subject.installation || turn.Get("turn_id").String() != "business-turn" || turn.Get("turn_started_at_unix_ms").Raw != "9007199254740993" || turn.Get("extension").Raw != `{"parent_id":"ordinary-parent","value":1e1000}` {
								t.Fatalf("embedded business values changed: %s", turn.Raw)
							}
							if actual.Get("client_metadata.conversation_id").String() != "business-conversation" || actual.Get("client_metadata.x-client-request-id").String() != "business-request" {
								t.Fatal("identity-named extensions were rewritten")
							}
							if attempt == 0 {
								firstBody = bytes.Clone(body)
							} else if !bytes.Equal(body, firstBody) {
								t.Fatal("fresh preparation from original input drifted")
							}
							if !bytes.Equal(raw, original) || !reflect.DeepEqual(opts.Headers, beforeHeaders) {
								t.Fatal("preparation changed caller-owned seed data")
							}
						}
					})
				}
			}
		}
	}
}

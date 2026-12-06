package executor

import (
	"context"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityReferenceMissingCacheSessionHeader(t *testing.T) {
	for _, source := range []sdktranslator.Format{sdktranslator.FormatOpenAIResponse, sdktranslator.FormatClaude} {
		for _, raw := range []string{`{"model":"gpt-5.4","prompt_cache_key":null}`, `{"model":"gpt-5.4","prompt_cache_key":""}`, `{"model":"gpt-5.4"}`} {
			for _, clientSession := range []bool{false, true} {
				for _, cloakingOff := range []bool{false, true} {
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.DisableCodexCloaking = cloakingOff
					headers := http.Header{}
					if clientSession {
						headers.Set("Session-Id", codexIdentityOriginalUUID)
					}
					auth := codexIdentityIntegrationAuth("http://example.invalid")
					exec := NewCodexExecutor(cfg)
					seen := map[string]bool{}
					for i := 0; i < 5; i++ {
						request, body, err := exec.cacheHelperDocWithOptions(t.Context(), source, "http://example.invalid/responses", core.Request{Model: "gpt-5.4", Payload: []byte(raw)}, ojson.NewDocString(raw), auth, core.Options{Headers: headers})
						if err != nil {
							t.Fatal(err)
						}
						applyCodexHeaders(request, auth, "synthetic-token", true, cfg, headers)
						helps.ApplyCodexIdentityHeaders(request, auth, headers, "gpt-5.4", body)
						id := request.Header.Get("Session_id")
						parsed, errParse := uuid.Parse(id)
						if clientSession {
							if id != codexIdentityDeviceMappedUUID {
								t.Fatalf("client session must override fallback header: %s", id)
							}
						} else if errParse != nil || parsed.Version() != 4 || seen[id] {
							t.Fatalf("missing cache/session must create a fresh v4 header: %s", id)
						}
						seen[id] = true
						// Claude never falls back from absent metadata.user_id; Responses
						// with a session header but no explicit key has a synthetic cache.
						wantCache := source == sdktranslator.FormatOpenAIResponse && clientSession && !ojson.Get(raw, "prompt_cache_key").Exists()
						if !wantCache && ojson.GetBytes(body, "prompt_cache_key").Raw != ojson.Get(raw, "prompt_cache_key").Raw {
							t.Fatalf("header fallback changed business cache: %s", body)
						}
					}
				}
			}
		}
	}
}

func TestCodexIdentityReferenceCacheFinalBarrier(t *testing.T) {
	for _, remove := range []bool{false, true} {
		cfg := codexIdentityIntegrationConfig()
		cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"prompt_cache_key": "operator-cache", "audit.-1": "once"}}}
		if remove {
			cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"prompt_cache_key"}}}
		}
		raw := []byte(`{"model":"gpt-5.4","input":"hello","prompt_cache_key":null}`)
		req := core.Request{Model: "gpt-5.4", Payload: raw}
		opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
		auth := codexIdentityIntegrationAuth("http://example.invalid")
		ctx := helps.WithPayloadFinalizer(context.Background(), helps.NewPayloadFinalizer(cfg, "codex", req.Model, "codex", "", raw, req, opts, auth))
		request, body, err := NewCodexExecutor(cfg).cacheHelperDocWithOptions(ctx, opts.SourceFormat, "http://example.invalid/responses", req, ojson.NewDoc(raw), auth, opts)
		if err != nil {
			t.Fatal(err)
		}
		applyCodexHeaders(request, auth, "synthetic-token", true, cfg)
		helps.ApplyCodexIdentityHeaders(request, auth, nil, req.Model, body)
		cache := ojson.GetBytes(body, "prompt_cache_key")
		if remove && cache.Exists() || !remove && cache.String() != "operator-cache" || ojson.GetBytes(body, "audit").Raw != `["once"]` {
			t.Fatalf("finalizer value or exactly-once append changed: %s", body)
		}
	}
}

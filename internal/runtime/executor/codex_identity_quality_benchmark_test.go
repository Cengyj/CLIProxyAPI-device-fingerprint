package executor

import (
	"context"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func BenchmarkCodexIdentityRequestPreparation(b *testing.B) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		b.Run(string(mode), func(b *testing.B) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = mode
			executor := NewCodexExecutor(cfg)
			auth := &cliproxyauth.Auth{
				ID: "quality-fixture", Provider: "codex",
				Attributes: map[string]string{cliproxyauth.AttributeAuthKind: cliproxyauth.AuthKindOAuth},
				Metadata:   map[string]any{"account_id": "account-A", "chatgpt_user_id": "user-A", "access_token": "fixture"},
			}
			raw := []byte(`{"model":"gpt-5.4","input":"hello","prompt_cache_key":"explicit-cache","client_metadata":{"session_id":"019b2000-1234-7abc-8def-0123456789ab","thread_id":"019b2000-1234-7abc-8def-0123456789ab"}}`)
			req := core.Request{Model: "gpt-5.4", Payload: raw}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"019b2000-1234-7abc-8def-0123456789ab"}}}
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				prepared, body, err := executor.cacheHelperDocWithOptions(ctx, opts.SourceFormat, "http://localhost.invalid/responses", req, ojson.NewDoc(raw), auth, opts)
				if err != nil || prepared == nil || len(body) == 0 {
					b.Fatalf("prepare request: %v", err)
				}
			}
		})
	}
}

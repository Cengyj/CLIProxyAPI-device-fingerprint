package executor

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Use the compatibility entry points so the same benchmark can run on v8.1.31.
func BenchmarkCodexHeaderCache(b *testing.B) {
	const input = `{"model":"gpt-5.5","input":[{"role":"user","content":"hello"}]}`
	const explicit = `{"model":"gpt-5.5","input":"hello","prompt_cache_key":"explicit"}`
	headers := http.Header{"X-Session-Id": {"thread"}, "User-Agent": {"benchmark"}}
	child := headers.Clone()
	child.Set("X-Parent-Session-ID", "parent")
	child.Set("X-Agent-Id", "agent")
	scope := session.CallerScope("benchmark-caller")
	ctx := usage.WithAPIKey(b.Context(), "benchmark-caller")
	exec := NewCodexExecutor(nil)
	for _, tc := range []struct {
		name, payload string
		headers       http.Header
		format        sdktranslator.Format
	}{
		{"NoSession", input, nil, sdktranslator.FormatOpenAIResponse},
		{"OrdinaryHeaders", input, http.Header{"User-Agent": {"benchmark"}}, sdktranslator.FormatOpenAIResponse},
		{"ClientKey", explicit, headers, sdktranslator.FormatOpenAIResponse},
		{"Execution", input, headers, sdktranslator.FormatOpenAIResponse},
		{"ChatLegacy", `{"model":"gpt-5.5","messages":[{"role":"user","content":"hello"}]}`, nil, sdktranslator.FormatOpenAI},
		{"Session", input, headers, sdktranslator.FormatOpenAIResponse},
		{"Subagent", input, child, sdktranslator.FormatOpenAIResponse},
		{"Session64KiB", strings.Replace(input, "hello", strings.Repeat("x", 64<<10), 1), headers, sdktranslator.FormatOpenAIResponse},
	} {
		req := cliproxyexecutor.Request{Model: "gpt-5.5", Payload: []byte(tc.payload), Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: scope}}
		if tc.name == "Execution" {
			req.Metadata[cliproxyexecutor.ExecutionSessionMetadataKey] = "execution"
		}
		b.Run("Resolve/"+tc.name, func(b *testing.B) {
			doc := ojson.NewDoc(req.Payload)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := codexPromptCacheID(ctx, tc.format, req, doc, tc.headers); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("HTTP/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				r, _, err := exec.cacheHelper(ctx, tc.format, "http://localhost/responses", req, req.Payload, nil, tc.headers)
				if err != nil {
					b.Fatal(err)
				}
				if errClose := r.Body.Close(); errClose != nil {
					b.Fatal(errClose)
				}
			}
		})
	}
}

package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Home credential options can select local summary for an OAuth model. This
// component test uses the actual option parser, executor and loopback HTTP;
// it does not represent a public Home dispatch deployment.
func TestCodexIdentityDeviceOAuthLocalSummaryAndCapsuleReplay(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			for _, delegateWS := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/ws_delegate=%t", mode, stream, delegateWS), func(t *testing.T) {
					captures := make(chan codexIdentityIntegrationCapture, 8)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						raw, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						captures <- codexIdentityIntegrationCapture{body: raw, headers: r.Header.Clone(), path: r.URL.Path}
						marker := "private-summary-A"
						if bytes.Contains(raw, []byte("private-summary-B")) {
							marker = "private-summary-B"
							if bytes.Contains(raw, []byte("private-summary-A")) {
								t.Error("another conversation summary reached the receiver")
							}
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_%s\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"%s\"}]}],\"usage\":{\"input_tokens\":11,\"output_tokens\":7,\"total_tokens\":18}}}\n\n", marker, marker)
					}))
					defer server.Close()
					cfg := codexIdentityIntegrationConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.Home.Enabled = true
					cfg.Payload = config.PayloadConfig{
						Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}},
						Filter:   []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"prompt_cache_key", "client_metadata.thread_id"}}},
					}
					auth := codexIdentityIntegrationAuth(server.URL)
					auth.Metadata["credential_options"] = map[string]any{"models": []any{map[string]any{"name": "gpt-5.4", "is-compat": true}}}
					if auth.AuthKind() != coreauth.AuthKindOAuth {
						t.Fatal("fixture must use ordinary OAuth")
					}
					var executor coreauth.ProviderExecutor = NewCodexExecutor(cfg)
					if delegateWS {
						executor = NewCodexWebsocketsExecutor(cfg)
					}
					var capsules []ojson.Result
					for _, marker := range []string{"private-summary-A", "private-summary-B"} {
						doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
						_ = doc.SetRaw("input", `[{"role":"user","content":"`+marker+`"},{"type":"compaction_trigger"}]`)
						_ = doc.SetRaw("tools", `[{"type":"web_search"}]`)
						body := doc.Bytes()
						opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Headers: codexIdentityIntegrationHeaders()}
						before := helps.PayloadConfigEvaluationCount()
						out := codexIdentityIntegrationRun(t, executor, context.Background(), auth, core.Request{Model: "gpt-5.4", Payload: body}, opts, stream)
						if helps.PayloadConfigEvaluationCount()-before != 1 {
							t.Fatal("summary must apply payload rules exactly once despite executor recursion")
						}
						response := ojson.ParseBytes(out)
						if stream {
							response = claudeCompactionCompletedResponse(t, string(out)).Get("response")
						}
						item := response.Get("output.0")
						if item.Get("type").String() != "compaction" || !strings.HasPrefix(item.Get("encrypted_content").String(), "cpa-ag-compact-v1:") || response.Get("usage.total_tokens").Int() != 18 {
							t.Fatalf("missing local capsule or usage: %s", out)
						}
						capsules = append(capsules, item)
						captured := <-captures
						if captured.path != "/responses" || bytes.Contains(captured.body, []byte("compaction_trigger")) || ojson.GetBytes(captured.body, "tools").Exists() || !bytes.Contains(captured.body, []byte("concise and comprehensive summary")) {
							t.Fatalf("local summary preparation did not reach its actual HTTP endpoint: %s", captured.body)
						}
						if ojson.GetBytes(captured.body, "audit").Raw != `["once"]` || ojson.GetBytes(captured.body, "prompt_cache_key").Exists() || ojson.GetBytes(captured.body, "client_metadata.thread_id").Exists() {
							t.Fatalf("summary violated final payload barrier: %s", captured.body)
						}
						want := codexIdentityOriginalUUID
						if mode == config.CodexConvergenceDevice {
							want = codexIdentityDeviceMappedUUID
						}
						if ojson.GetBytes(captured.body, "client_metadata.session_id").String() != want || captured.headers.Get("Session-Id") != want {
							t.Fatal("summary lost its original identity source or double-mapped the session")
						}
					}
					// Replay explicit client-owned capsules; no shared implicit history is used.
					for i, capsule := range capsules {
						doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
						_ = doc.SetRaw("input", `[`+capsule.Raw+`,{"role":"user","content":"continue"}]`)
						body := doc.Bytes()
						before := helps.PayloadConfigEvaluationCount()
						codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), context.Background(), auth, core.Request{Model: "gpt-5.4", Payload: body}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Headers: codexIdentityIntegrationHeaders()}, stream)
						captured := <-captures
						want, other := "private-summary-A", "private-summary-B"
						if i == 1 {
							want, other = other, want
						}
						if !bytes.Contains(captured.body, []byte(want)) || bytes.Contains(captured.body, []byte(other)) || bytes.Contains(captured.body, []byte("cpa-ag-compact-v1:")) {
							t.Fatalf("capsule expansion mixed histories or forwarded opaque local data: %s", captured.body)
						}
						if helps.PayloadConfigEvaluationCount()-before != 1 || ojson.GetBytes(captured.body, "audit").Raw != `["once"]` || ojson.GetBytes(captured.body, "prompt_cache_key").Exists() {
							t.Fatal("capsule replay violated the final payload barrier")
						}
					}
				})
			}
		}
	}
}

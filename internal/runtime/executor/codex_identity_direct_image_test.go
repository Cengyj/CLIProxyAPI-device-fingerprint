package executor

import (
	"bytes"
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

func TestCodexIdentityDirectImageMetadata(t *testing.T) {
	// Independent SHA-256 vectors preserve source spelling, v7 time and UUID bits.
	bodyIDs := []string{codexIdentityOriginalUUID, "019b2000-2345-7abc-8def-0123456789ab"}
	bodyMapped := []string{codexIdentityDeviceMappedUUID, "019b2000-2345-7478-9f5f-f9d04e0b8654"}
	headerIDs := []string{"AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE", "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"}
	headerMapped := []string{"c6e19303-b0b1-40a5-9bba-9005f6a0898e", "40676afc-13a0-49d9-91bf-90c3b022ba46"}
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			for _, withHeaders := range []bool{false, true} {
				for _, rules := range []string{"none", "override", "delete"} {
					t.Run(fmt.Sprintf("%s/stream=%t/headers=%t/rules=%s", mode, stream, withHeaders, rules), func(t *testing.T) {
						captures := make(chan codexIdentityIntegrationCapture, 2)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							body, errRead := io.ReadAll(r.Body)
							if errRead != nil {
								t.Error(errRead)
								return
							}
							captures <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
							if stream {
								w.Header().Set("Content-Type", "text/event-stream")
								_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\",\"usage\":{\"total_tokens\":3}}\n\n")
							} else {
								w.Header().Set("Content-Type", "application/json")
								_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}],"usage":{"total_tokens":3}}`)
							}
						}))
						defer server.Close()
						for client := range bodyIDs {
							cfg := codexIdentityIntegrationConfig()
							cfg.Codex.IdentityConvergence.Mode = mode
							wantID, wantInstallation := bodyIDs[client], fmt.Sprintf("client-install-%d", client)
							if mode == config.CodexConvergenceDevice {
								wantID, wantInstallation = bodyMapped[client], codexIdentityDeviceInstallation
								if withHeaders {
									wantID = headerMapped[client]
								}
							}
							if rules != "none" {
								cfg.Payload.Override = []config.PayloadRule{
									{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"client_metadata.session_id": wantID}}}}, Params: map[string]any{"projection_observed": true}},
									{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once", "client_metadata.session_id": "operator-session"}},
								}
								cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"client_metadata.x-codex-installation-id", "client_metadata.x-codex-turn-metadata"}}}
								if rules == "delete" {
									cfg.Payload.Filter[0].Params = append(cfg.Payload.Filter[0].Params, "client_metadata")
								}
							}
							doc := ojson.NewDocString(`{"model":"gpt-image-2","prompt":"edit","images":[{"file_id":"file-source"}],"mask":{"file_id":"file-mask"},"prompt_cache_key":"original-cache","client_metadata":{"installation_id":"ordinary-alias","window_id":"ordinary-window"}}`)
							for field, value := range map[string]string{
								"x-codex-installation-id": fmt.Sprintf("client-install-%d", client), "session_id": bodyIDs[client],
								"thread_id": bodyIDs[client], "x-codex-window-id": bodyIDs[client] + ":0007",
								"x-codex-turn-metadata": fmt.Sprintf(`{"installation_id":"client-install-%d","session_id":%q,"thread_id":%q,"window_id":%q,"turn_id":"original-turn","turn_started_at_unix_ms":1796160000123,"extension":{"raw":9007199254740993}}`, client, bodyIDs[client], bodyIDs[client], bodyIDs[client]+":0007"),
							} {
								if errSet := doc.Set("client_metadata."+field, value); errSet != nil {
									t.Fatal(errSet)
								}
							}
							opts := codexOpenAIImageTestOptions(codexImagesEditsPath, stream)
							opts.Headers = http.Header{"Content-Type": {"application/json"}}
							if withHeaders {
								for _, name := range []string{"Session-Id", "Thread-Id"} {
									opts.Headers.Set(name, headerIDs[client])
								}
								opts.Headers.Set("X-Codex-Window-Id", headerIDs[client]+":0007")
								opts.Headers.Set("X-Codex-Installation-Id", "header-install")
							}
							req := core.Request{Model: "gpt-image-2", Payload: doc.Bytes()}
							original := bytes.Clone(req.Payload)
							before := helps.PayloadConfigEvaluationCount()
							output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), t.Context(), codexIdentityIntegrationAuth(server.URL+"/prefix"), req, opts, stream)
							if got := helps.PayloadConfigEvaluationCount() - before; got != 1 {
								t.Fatalf("payload evaluations=%d, want one", got)
							}
							if !bytes.Equal(req.Payload, original) || !strings.Contains(string(output), "AA==") || stream && !strings.Contains(string(output), `"image_edit.completed"`) {
								t.Fatalf("input changed or image completion missing: %s", output)
							}
							wire := <-captures
							if wire.path != "/prefix/images/edits" {
								t.Fatalf("direct route changed: %s", wire.path)
							}
							actual := ojson.ParseBytes(wire.body)
							if actual.Get("images.0.file_id").String() != "file-source" || actual.Get("mask.file_id").String() != "file-mask" || actual.Get("prompt_cache_key").String() != "original-cache" {
								t.Fatalf("media/cache semantics changed: %s", wire.body)
							}
							if rules != "none" && (actual.Get("audit").Raw != `["once"]` || !actual.Get("projection_observed").Bool()) {
								t.Fatalf("user rules did not observe the prepared identity exactly once: %s", wire.body)
							}
							if rules == "delete" {
								if actual.Get("client_metadata").Exists() {
									t.Fatalf("deleted metadata restored: %s", wire.body)
								}
								continue
							}
							metadata := actual.Get("client_metadata")
							for field, want := range map[string]string{"thread_id": wantID, "x-codex-window-id": wantID + ":0007", "installation_id": "ordinary-alias", "window_id": "ordinary-window"} {
								if got := metadata.Get(field).String(); got != want {
									t.Errorf("client %d %s=%q, want %q", client, field, got, want)
								}
							}
							if rules == "override" {
								if metadata.Get("session_id").String() != "operator-session" || metadata.Get("x-codex-installation-id").Exists() || metadata.Get("x-codex-turn-metadata").Exists() {
									t.Fatalf("final operator identity was overwritten: %s", wire.body)
								}
								continue
							}
							if metadata.Get("session_id").String() != wantID || metadata.Get("x-codex-installation-id").String() != wantInstallation {
								t.Fatalf("direct metadata was not projected: %s", wire.body)
							}
							turn := ojson.Parse(metadata.Get("x-codex-turn-metadata").String())
							for field, want := range map[string]string{"installation_id": wantInstallation, "session_id": wantID, "thread_id": wantID, "window_id": wantID + ":0007", "turn_id": "original-turn"} {
								if got := turn.Get(field).String(); got != want {
									t.Errorf("turn %s=%q, want %q", field, got, want)
								}
							}
							if turn.Get("turn_started_at_unix_ms").Raw != "1796160000123" || turn.Get("extension.raw").Raw != "9007199254740993" {
								t.Fatalf("turn/time or ordinary extension changed: %s", turn.Raw)
							}
						}
					})
				}
			}
		}
	}
}

func TestCodexIdentityDirectImageAuthScope(t *testing.T) {
	for _, branch := range []string{"api_key", "siwc_credential_original_oauth"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", branch, stream), func(t *testing.T) {
				captures := make(chan codexIdentityIntegrationCapture, 1)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						return
					}
					captures <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\"}\n\n")
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"data":[{"b64_json":"AA=="}]}`)
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				auth := codexIdentityIntegrationAuth(server.URL)
				wantSession, wantToken := codexIdentityOriginalUUID, "api-key-fixture"
				if branch == "api_key" {
					auth.Attributes["api_key"] = wantToken
				} else {
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-fixture", "client_id": "oaiapp_fixture"}
					wantSession, wantToken = codexIdentityDeviceMappedUUID, "oauth-fixture-A"
				}
				raw := []byte(`{"model":"gpt-image-2","prompt":"edit","images":[{"file_id":"file-source"}],"client_metadata":{"session_id":"` + codexIdentityOriginalUUID + `"}}`)
				opts := codexOpenAIImageTestOptions(codexImagesEditsPath, stream)
				opts.Headers = http.Header{"Content-Type": {"application/json"}}
				before := helps.PayloadConfigEvaluationCount()
				output := codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), t.Context(), auth, core.Request{Model: "gpt-image-2", Payload: raw}, opts, stream)
				wire := <-captures
				if got := helps.PayloadConfigEvaluationCount() - before; got != 1 || ojson.GetBytes(wire.body, "audit").Raw != `["once"]` {
					t.Fatalf("payload rules did not run once: %d %s", got, wire.body)
				}
				if wire.path != "/images/edits" || wire.headers.Get("Authorization") != "Bearer "+wantToken || ojson.GetBytes(wire.body, "client_metadata.session_id").String() != wantSession {
					t.Fatalf("wrong direct image authentication/identity branch: %s %s %s", wire.path, wire.headers.Get("Authorization"), wire.body)
				}
				if !strings.Contains(string(output), "AA==") || stream && !strings.Contains(string(output), `"image_edit.completed"`) {
					t.Fatalf("image terminal missing: %s", output)
				}
			})
		}
	}
}

func TestCodexIdentityDirectBodyBuilderActualSIWCGuard(t *testing.T) {
	// Images intentionally select outer OAuth before reaching this builder.
	// Exercise actual SIWC at the shared builder boundary without claiming that
	// an Images execution can select nested SIWC credentials in production.
	cfg := codexIdentityIntegrationConfig()
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
	auth := codexIdentityIntegrationAuth("http://unused.invalid")
	auth.Metadata["use_siwc"] = true
	auth.Metadata["siwc"] = map[string]any{"access_token": "siwc-fixture", "client_id": "oaiapp_fixture"}
	ctx := coreauth.WithCodexClientRequest(t.Context(), false)
	raw := []byte(`{"client_metadata":{"session_id":"` + codexIdentityOriginalUUID + `"}}`)
	req := core.Request{Model: "gpt-image-2", Payload: raw}
	opts := core.Options{SourceFormat: sdktranslator.FromString(codexOpenAIImageSourceFormat)}
	if !coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers) {
		t.Fatal("fixture did not select actual SIWC")
	}
	ctx = helps.WithPayloadFinalizer(ctx, helps.NewPayloadFinalizer(cfg, "codex", req.Model, "openai", "", raw, req, opts))
	before := helps.PayloadConfigEvaluationCount()
	request, body, errPrepare := NewCodexExecutor(cfg).cacheHelperDocWithIdentityProjection(ctx, opts.SourceFormat, "http://unused.invalid/images/edits", req, ojson.NewDoc(raw), auth, opts, true)
	if errPrepare != nil {
		t.Fatal(errPrepare)
	}
	if helps.CodexIdentityFromContext(request.Context()) != nil || ojson.GetBytes(body, "client_metadata.session_id").String() != codexIdentityOriginalUUID || helps.PayloadConfigEvaluationCount()-before != 1 || ojson.GetBytes(body, "audit").Raw != `["once"]` {
		t.Fatalf("direct-image marker bypassed actual SIWC guard: %s", body)
	}
}

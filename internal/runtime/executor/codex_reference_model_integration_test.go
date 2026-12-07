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
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// These expectations follow the reference's ensureTranslatedCodexModel,
// nonstream WS base-model assignment and streaming WS raw-body path, except
// recognized local thinking suffixes are consumed by the canonical pipeline.
// Invalid types exercise the executor boundary, not public model admission.
func TestCodexReferenceModelActualSends(t *testing.T) {
	const base = "gpt-5.6-sol"
	for _, route := range []string{"http", "sse", "compact", "ws", "ws_stream"} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, sample := range []struct{ name, raw string }{
				{"absent", ""}, {"null", "null"}, {"empty", `""`}, {"space", `"  "`},
				{"suffix", `"gpt-5.6-sol(high)"`}, {"different", `"caller-model"`},
				{"number", "42"}, {"false", "false"}, {"array", `[]`}, {"object", `{}`},
			} {
				for _, rule := range []string{"none", "override", "filter"} {
					t.Run(fmt.Sprintf("%s/%s/%s/%s", route, mode, sample.name, rule), func(t *testing.T) {
						doc := ojson.NewDocString(`{"input":[{"role":"user","content":"hello"}]}`)
						if sample.raw != "" {
							if err := doc.SetRaw("model", sample.raw); err != nil {
								t.Fatal(err)
							}
						}
						want := `"` + base + `"`
						if mode == config.CodexConvergenceDevice {
							if route == "ws_stream" {
								want = sample.raw
							} else if route != "ws" && sample.name != "absent" && sample.name != "null" && sample.name != "empty" && sample.name != "space" {
								want = sample.raw
							}
						}
						if sample.name == "suffix" {
							want = `"` + base + `"`
						}
						if rule == "override" {
							want = `"operator-model"`
						} else if rule == "filter" {
							want = ""
						}
						wire := captureCodexReferenceModel(t, route, mode, sdktranslator.FormatOpenAIResponse, base+"(high)", doc.Bytes(), rule)
						if got := wire.Get("model"); got.Raw != want || got.Exists() != (want != "") {
							t.Fatalf("model=%s want=%s wire=%s", got.Raw, want, wire.Raw)
						}
					})
				}
			}
		}
	}
}

func TestCodexReferenceTranslatedModelActualSends(t *testing.T) {
	for _, format := range []sdktranslator.Format{sdktranslator.FormatOpenAI, sdktranslator.FormatClaude} {
		for _, route := range []string{"http", "sse", "compact", "ws"} {
			for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
				t.Run(fmt.Sprintf("%s/%s/%s", format, route, mode), func(t *testing.T) {
					wire := captureCodexReferenceModel(t, route, mode, format, "gpt-5.6-sol(high)", []byte(`{"model":"caller-model(high)","messages":[{"role":"user","content":"hello"}],"max_tokens":512}`), "none")
					want := `"gpt-5.6-sol"`
					if mode == config.CodexConvergenceDevice && route == "compact" {
						// Neither project registers Chat/Claude to Responses here.
						// This is an executor fallback, not a public compact format.
						want = `"caller-model(high)"`
						if wire.Get("reasoning.summary").Exists() {
							t.Fatalf("untranslated compact synthesized summary: %s", wire.Raw)
						}
					}
					if wire.Get("model").Raw != want {
						t.Fatalf("translated model=%s want=%s wire=%s", wire.Get("model").Raw, want, wire.Raw)
					}
				})
			}
		}
	}
}

func newCodexReferenceModelReceiver(t *testing.T, route string) (*httptest.Server, <-chan []byte) {
	t.Helper()
	ws := strings.HasPrefix(route, "ws")
	captured := make(chan []byte, 4)
	const terminal = `{"type":"response.completed","response":{"id":"model-vector","status":"completed","output":[]}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ws {
			conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if errUpgrade != nil {
				t.Error(errUpgrade)
				return
			}
			defer func() { _ = conn.Close() }()
			_, raw, errRead := conn.ReadMessage()
			if errRead != nil {
				t.Error(errRead)
				return
			}
			captured <- raw
			_ = conn.WriteMessage(websocket.TextMessage, []byte(terminal))
			return
		}
		raw, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Error(errRead)
			return
		}
		captured <- raw
		if route == "compact" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"model-vector","object":"response.compaction","output":[]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+terminal+"\n\n")
	}))
	t.Cleanup(server.Close)
	return server, captured
}

func captureCodexReferenceModel(t *testing.T, route string, mode config.CodexConvergenceMode, format sdktranslator.Format, model string, payload []byte, rule string) ojson.Result {
	t.Helper()
	server, captured := newCodexReferenceModelReceiver(t, route)
	cfg, auth := codexIdentityIntegrationConfig(), codexIdentityIntegrationAuth(server.URL)
	cfg.Codex.IdentityConvergence.Mode = mode
	cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
	if rule == "override" {
		cfg.Payload.Override[0].Params["model"] = "operator-model"
	} else if rule == "filter" {
		cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"model"}}}
	}
	opts := core.Options{SourceFormat: format}
	if route == "compact" {
		opts.Alt = "responses/compact"
	}
	var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
	if strings.HasPrefix(route, "ws") {
		executor = NewCodexWebsocketsExecutor(cfg)
	}
	codexIdentityIntegrationRun(t, executor, t.Context(), auth, core.Request{Model: model, Payload: payload}, opts, route == "sse" || route == "ws_stream")
	select {
	case raw := <-captured:
		wire := ojson.ParseBytes(raw)
		if wire.Get("audit").Raw != `["once"]` {
			t.Fatalf("final rules did not run exactly once: %s", wire.Raw)
		}
		return wire
	default:
		t.Fatal("no model send captured")
		return ojson.Result{}
	}
}

func TestCodexRoutedResponsesAliasOnWire(t *testing.T) {
	const alias, target = "client-sol", "gpt-6.2-sol"
	for _, tc := range []struct {
		name, route, alias, target, wantModel string
		suffix, pluginModel, finalModel       string
		filter, off, forceMapping             bool
		testImageIntent, wantImageTool        bool
	}{
		{name: "responses", route: "http", alias: alias, target: target, wantModel: target},
		{name: "suffix_and_force_mapping", route: "sse", alias: alias, target: target, suffix: "(high)", forceMapping: true, wantModel: target},
		{name: "compact", route: "compact", alias: alias, target: target, wantModel: target},
		{name: "websocket_first_create", route: "ws_stream", alias: alias, target: target, wantModel: target},
		{name: "signature_family_alias", route: "http", alias: "gpt-6.2-astra", target: "private-deployment", wantModel: "private-deployment"},
		{name: "chat_signature_family_alias", route: "chat", alias: "gpt-6.2-astra", target: "private-deployment", wantModel: "private-deployment"},
		{name: "direct_image_model_control", route: "http", alias: "gpt-image-2", target: "gpt-image-2", wantModel: "gpt-5.5", testImageIntent: true, wantImageTool: true},
		{name: "text_alias_for_image_target", route: "http", alias: "client-image", target: "gpt-image-2", wantModel: "gpt-5.5", testImageIntent: true, wantImageTool: true},
		{name: "image_alias_for_text_target", route: "http", alias: "gpt-image-custom-text", target: target, wantModel: target, testImageIntent: true},
		{name: "after_auth_model", route: "http", alias: alias, target: target, pluginModel: "plugin-model", wantModel: "plugin-model"},
		{name: "final_override", route: "http", alias: alias, target: target, finalModel: "configured-model", wantModel: "configured-model"},
		{name: "final_filter", route: "compact", alias: alias, target: target, filter: true},
		{name: "off", route: "http", alias: alias, target: target, off: true, wantModel: target},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, captured := newCodexReferenceModelReceiver(t, tc.route)
			cfg := codexIdentityIntegrationConfig()
			if tc.off {
				cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
			}
			if tc.testImageIntent {
				cfg.GPTImage2BaseModel = "gpt-5.5"
				cfg.DisableImageGeneration = config.DisableImageGenerationOff
			}
			applicable := []config.PayloadModelRule{{Name: tc.alias}}
			params := map[string]any{"audit.-1": "once"}
			if tc.finalModel != "" {
				params["model"] = tc.finalModel
			}
			cfg.Payload.Override = []config.PayloadRule{{Models: applicable, Params: params}}
			cfg.Payload.Default = []config.PayloadRule{{Models: applicable, Params: map[string]any{"source_guard": "default"}}}
			if tc.filter {
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: applicable, Params: []string{"model"}}}
			}

			manager := cliproxyauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			models := []*registry.ModelInfo{{ID: tc.target}}
			if tc.alias != tc.target {
				manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{
					"codex": {{Name: tc.target, Alias: tc.alias, ForceMapping: tc.forceMapping}},
				})
				models = append(models, &registry.ModelInfo{ID: tc.alias})
			}
			var executor cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
			if tc.route == "ws_stream" {
				executor = NewCodexWebsocketsExecutor(cfg)
			}
			manager.RegisterExecutor(executor)
			auth := codexIdentityIntegrationAuth(server.URL)
			auth.ID = t.Name()
			auth.Status = cliproxyauth.StatusActive
			if _, err := manager.Register(t.Context(), auth); err != nil {
				t.Fatal(err)
			}
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(auth.ID, "codex", models)
			t.Cleanup(func() { reg.UnregisterClient(auth.ID) })
			manager.RefreshSchedulerEntry(auth.ID)

			// The separate original supplies field presence for default rules. Only
			// the active payload supplies the upstream input and instructions.
			doc := ojson.NewDocString(`{"input":[{"role":"user","content":"active input"}],"instructions":"active instructions"}`)
			if tc.route == "chat" {
				doc = ojson.NewDocString(`{"messages":[{"role":"user","content":"active input"}]}`)
			}
			if tc.testImageIntent {
				// A text request with reasoning does not get an implicit image tool.
				if err := doc.Set("reasoning.effort", "high"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.wantImageTool {
				if err := doc.Set("size", "1024x1024"); err != nil {
					t.Fatal(err)
				}
			}
			requested := tc.alias + tc.suffix
			if err := doc.Set("model", requested); err != nil {
				t.Fatal(err)
			}
			req := core.Request{Model: requested, Payload: doc.Bytes()}
			opts := core.Options{
				SourceFormat:    sdktranslator.FormatOpenAIResponse,
				OriginalRequest: []byte(`{"model":"independent-original","input":[],"instructions":"original instructions","source_guard":true}`),
				Stream:          tc.route == "sse" || tc.route == "ws_stream",
			}
			if tc.route == "compact" {
				opts.Alt = "responses/compact"
			} else if tc.route == "chat" {
				opts.SourceFormat = sdktranslator.FormatOpenAI
			}
			if tc.pluginModel != "" {
				opts.RequestAfterAuthInterceptor = func(_ context.Context, r core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
					if r.Model != tc.target || r.RequestedModel != requested {
						t.Fatalf("interceptor got model %q, requested %q", r.Model, r.RequestedModel)
					}
					changed := ojson.NewDoc(bytes.Clone(r.Body))
					if err := changed.Set("model", tc.pluginModel); err != nil {
						t.Fatal(err)
					}
					return core.RequestAfterAuthInterceptResponse{Body: changed.Bytes()}
				}
			}
			bodyBefore, originalBefore := bytes.Clone(req.Payload), bytes.Clone(opts.OriginalRequest)
			var client []byte
			if opts.Stream {
				result, err := manager.ExecuteStream(t.Context(), []string{"codex"}, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					client = append(client, chunk.Payload...)
				}
			} else {
				result, err := manager.Execute(t.Context(), []string{"codex"}, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				client = result.Payload
			}
			if len(captured) != 1 || !bytes.Contains(client, []byte("model-vector")) {
				t.Fatalf("got %d sends and client response %s", len(captured), client)
			}
			wire := ojson.ParseBytes(<-captured)
			if got := wire.Get("model"); got.Exists() != !tc.filter || got.String() != tc.wantModel {
				t.Errorf("upstream model = %s, want %q (filtered=%t)", got.Raw, tc.wantModel, tc.filter)
			}
			if tc.suffix == "(high)" && wire.Get("reasoning.effort").String() != "high" {
				t.Errorf("suffix lost its reasoning effort: %s", wire.Raw)
			}
			if tc.testImageIntent {
				tool := wire.Get(`tools.#(type=="image_generation")`)
				if tool.Exists() != tc.wantImageTool || (wire.Get("tool_choice.type").String() == "image_generation") != tc.wantImageTool {
					t.Errorf("wrong image tool or choice: %s", wire.Raw)
				}
				if tc.wantImageTool && (tool.Get("model").String() != tc.target || tool.Get("size").Exists() || wire.Get("size").Exists() ||
					wire.Get("input.0.content").String() != "active input\n\nPreferred image size: 1024x1024.") {
					t.Errorf("wrong image model or normalized size hint: %s", wire.Raw)
				}
			}
			if !strings.Contains(wire.Get("input").Raw, "active input") || wire.Get("audit").Raw != `["once"]` {
				t.Errorf("wrong input or final rule count: %s", wire.Raw)
			}
			if tc.route != "chat" && (!strings.HasPrefix(wire.Get("instructions").String(), "active instructions") || wire.Get("source_guard").Exists() != (tc.pluginModel != "")) {
				t.Errorf("wrong source or final payload rules: %s", wire.Raw)
			}
			if !bytes.Equal(req.Payload, bodyBefore) || !bytes.Equal(opts.OriginalRequest, originalBefore) {
				t.Error("shared active or original request bytes changed")
			}
		})
	}
}

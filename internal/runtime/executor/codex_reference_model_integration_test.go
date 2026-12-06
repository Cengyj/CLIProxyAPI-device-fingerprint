package executor

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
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

func captureCodexReferenceModel(t *testing.T, route string, mode config.CodexConvergenceMode, format sdktranslator.Format, model string, payload []byte, rule string) ojson.Result {
	t.Helper()
	ws := strings.HasPrefix(route, "ws")
	captured := make(chan []byte, 1)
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
	defer server.Close()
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
	if ws {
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

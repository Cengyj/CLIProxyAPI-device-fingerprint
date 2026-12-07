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
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const codexReferenceGeminiToolHistory = `{"contents":[
	{"role":"user","parts":[{"text":"lookup both"}]},
	{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"one"}}},{"functionCall":{"name":"lookup","args":{"q":"two"}}},{"functionCall":{"name":"lookup","id":"call_explicit","args":{"q":"explicit"}}}]},
	{"role":"user","parts":[{"functionResponse":{"name":"lookup","id":"call_explicit","response":{"result":"explicit"}}},{"functionResponse":{"name":"lookup","response":{"result":"one"}}},{"functionResponse":{"name":"lookup","response":{"result":"two"}}}]},
	{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"next"}}}]},
	{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"result":"next"}}}]}
]}`

// These captures exercise the real HTTP and WS sender. Gemini over WS is an
// executor-level capability; the public native WS endpoint accepts Responses.
func TestCodexReferenceGeminiActualSends(t *testing.T) {
	for _, route := range []string{"http", "sse", "ws", "ws_stream"} {
		for _, scope := range []string{"default", "off", "device", "credential_on", "credential_off", "api_key", "siwc", "siwc_oauth"} {
			for _, rule := range []string{"builtin", "override", "filter"} {
				t.Run(fmt.Sprintf("%s/%s/%s", route, scope, rule), func(t *testing.T) {
					captured := make(chan []byte, 1)
					ws := strings.HasPrefix(route, "ws")
					const terminal = `{"type":"response.completed","response":{"id":"gemini-vector","status":"completed","output":[]}}`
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
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: "+terminal+"\n\n")
					}))
					defer server.Close()
					cfg, auth := codexIdentityIntegrationConfig(), codexIdentityIntegrationAuth(server.URL)
					cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
					switch scope {
					case "default":
						cfg.Codex.IdentityConvergence.Mode = ""
					case "off":
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					case "credential_on":
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
						auth.Metadata[config.CodexConvergenceMetadataKey] = "device"
					case "credential_off":
						auth.Metadata[config.CodexConvergenceMetadataKey] = "off"
					case "api_key":
						auth.Attributes["api_key"] = "synthetic-key"
					case "siwc", "siwc_oauth":
						auth.Metadata["use_siwc"] = true
						auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc", "client_id": "oaiapp_fixture"}
					}
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					if rule == "override" {
						cfg.Payload.Override[0].Params["reasoning.summary"] = "detailed"
					}
					if rule == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"reasoning.summary"}}}
					}
					opts := core.Options{SourceFormat: sdktranslator.FormatGemini, Headers: make(http.Header)}
					if scope == "siwc_oauth" {
						opts.Headers.Set("User-Agent", "codex_cli_rs/0.155.0")
					}
					var exec cliproxyauth.ProviderExecutor = NewCodexExecutor(cfg)
					if ws {
						exec = NewCodexWebsocketsExecutor(cfg)
					}
					// An inherited enabled context must be reset on all excluded paths.
					ctx := translatorcommon.WithCodexRequestPath(t.Context(), translatorcommon.CodexReferenceHTTP)
					codexIdentityIntegrationRun(t, exec, ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(codexReferenceGeminiToolHistory)}, opts, route == "sse" || route == "ws_stream")
					wire := <-captured
					enabled := scope == "device" || scope == "credential_on" || scope == "siwc_oauth"
					wantSummary := ""
					if enabled {
						wantSummary = `"auto"`
					}
					if rule == "override" {
						wantSummary = `"detailed"`
					} else if rule == "filter" {
						wantSummary = ""
					}
					if got := ojson.GetBytes(wire, "reasoning.summary"); got.Raw != wantSummary || got.Exists() != (wantSummary != "") {
						t.Errorf("summary=%s, want %s; wire=%s", got.Raw, wantSummary, wire)
					}
					if got := ojson.GetBytes(wire, "audit").Raw; got != `["once"]` {
						t.Errorf("final rule did not run exactly once: %s", wire)
					}
					assertCodexReferenceGeminiToolPairs(t, wire, enabled)
				})
			}
		}
	}
}

func assertCodexReferenceGeminiToolPairs(t *testing.T, wire []byte, enabled bool) []string {
	t.Helper()
	items := ojson.GetBytes(wire, "input").Array()
	if len(items) != 9 {
		t.Fatalf("tool history was lost: %s", wire)
	}
	var ids []string
	seen := map[string]bool{}
	for index, pair := range [][2]int{{1, 5}, {2, 6}, {7, 8}, {3, 4}} {
		id := items[pair[0]].Get("call_id").String()
		if seen[id] || items[pair[1]].Get("call_id").String() != id {
			t.Fatalf("parallel tool ID collision or unpaired result: %s", wire)
		}
		seen[id] = true
		ids = append(ids, id)
		if index == 3 {
			if id != "call_explicit" {
				t.Fatalf("explicit tool ID changed: %s", wire)
			}
		} else if enabled {
			if !strings.HasPrefix(id, "call_") || len(id) != 29 || strings.Trim(id[5:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
				t.Fatalf("incorrect random tool ID standard: %q", id)
			}
		} else if want := fmt.Sprintf("call_gemini_%016d", index+1); id != want {
			t.Fatalf("off/excluded generator changed: got=%q want=%q", id, want)
		}
	}
	for _, vector := range []struct {
		index      int
		path, want string
	}{
		{1, "arguments", `{"q":"one"}`}, {2, "arguments", `{"q":"two"}`}, {7, "arguments", `{"q":"next"}`},
		{4, "output", "explicit"}, {5, "output", "one"}, {6, "output", "two"}, {8, "output", "next"},
	} {
		if got := items[vector.index].Get(vector.path).String(); got != vector.want {
			t.Fatalf("tool payload or ordering changed: %s", wire)
		}
	}
	return ids
}

func TestCodexReferenceGeminiRetryAndPreparedResend(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			cfg.Codex.UpstreamRequestCompression = true
			cfg.Codex.UpstreamRequestCompressionMinBytes = 1
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
			auth := codexIdentityIntegrationAuth("https://chatgpt.com/backend-api/codex")
			var sends [][]byte
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				body := readCodexCompressionBody(t, req.Body)
				if req.Header.Get("Content-Encoding") == "zstd" {
					decoder, errNew := zstd.NewReader(nil)
					if errNew != nil {
						t.Fatal(errNew)
					}
					defer decoder.Close()
					var errDecode error
					body, errDecode = decoder.DecodeAll(body, nil)
					if errDecode != nil {
						t.Fatal(errDecode)
					}
				}
				sends = append(sends, body)
				if len(sends)%2 == 1 {
					return &http.Response{StatusCode: http.StatusUnsupportedMediaType, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("compressed body rejected"))}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"gemini-retry\",\"status\":\"completed\",\"output\":[]}}\n\n"))}, nil
			})
			ctx := context.WithValue(t.Context(), "cliproxy.roundtripper", transport)
			exec := NewCodexExecutor(cfg)
			req := core.Request{Model: "gpt-5.4", Payload: []byte(codexReferenceGeminiToolHistory)}
			opts := core.Options{SourceFormat: sdktranslator.FormatGemini, Headers: make(http.Header)}
			before := helps.PayloadConfigEvaluationCount()
			for attempt := 0; attempt < 2; attempt++ {
				codexIdentityIntegrationRun(t, exec, ctx, auth, req, opts, stream)
			}
			if len(sends) != 4 || helps.PayloadConfigEvaluationCount()-before != 2 {
				t.Fatalf("two business preparations must produce four network sends and two finalizer runs: sends=%d rules=%d", len(sends), helps.PayloadConfigEvaluationCount()-before)
			}
			var first []string
			for index, wire := range sends {
				ids := assertCodexReferenceGeminiToolPairs(t, wire, true)
				if index%2 == 1 && !bytes.Equal(wire, sends[index-1]) {
					t.Fatal("encoding resend rebuilt IDs or reapplied final payload")
				}
				if index == 0 {
					first = ids
				} else if index == 2 && (ids[0] == first[0] || ids[1] == first[1] || ids[2] == first[2] || ids[3] != first[3]) {
					t.Fatal("new business preparation must regenerate missing IDs and preserve explicit history IDs")
				}
				if ojson.GetBytes(wire, "audit").Raw != `["once"]` {
					t.Fatalf("non-idempotent rule accumulated on retry: %s", wire)
				}
			}
		})
	}
}

func TestCodexReferenceGeminiDistinctSourceUsesFinalRuleInput(t *testing.T) {
	ctx := translatorcommon.WithCodexRequestPath(t.Context(), translatorcommon.CodexReferenceHTTP)
	source := []byte(codexReferenceGeminiToolHistory)
	working := []byte(strings.Replace(codexReferenceGeminiToolHistory, `"q":"one"`, `"q":"working"`, 1))
	workingReq := core.Request{Model: "gpt-5.4", Payload: working}
	workingOpts := core.Options{SourceFormat: sdktranslator.FormatGemini, OriginalRequest: source}
	original, body, _, err := helps.TranslateCodexRequestPair(ctx, workingReq, workingOpts, sdktranslator.FormatCodex, workingReq.Model, false, false)
	if err != nil {
		t.Fatal(err)
	}
	workingID := ojson.GetBytes(body, "input.1.call_id").String()
	if workingID == ojson.GetBytes(original, "input.1.call_id").String() {
		t.Fatal("independent semantic preparations unexpectedly shared a generated ID")
	}
	cfg := codexIdentityIntegrationConfig()
	cfg.Payload.Default = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"input.1.call_id": "default_must_not_replace"}}}
	cfg.Payload.Override = []config.PayloadRule{
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"input.1.call_id": workingID}}}}, Params: map[string]any{"matched_working_id": true}},
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"input.1.call_id": ojson.GetBytes(original, "input.1.call_id").String()}}}}, Params: map[string]any{"matched_original_id": true}},
	}
	doc := ojson.NewDoc(body)
	finalizer := helps.NewPayloadFinalizer(cfg, "codex", "gpt-5.4", "codex", "", original, core.Request{Model: "gpt-5.4", Payload: working}, core.Options{SourceFormat: sdktranslator.FormatGemini})
	finalizer.FinalizeDoc(doc)
	if !doc.Get("matched_working_id").Bool() || doc.Get("matched_original_id").Exists() || doc.Get("input.1.call_id").String() != workingID || doc.Get("input.5.call_id").String() != workingID {
		t.Fatalf("source snapshot leaked into final rule matching or pairing: %s", doc.String())
	}
	if scope := codexReasoningReplayScopeFromRequestDoc(ctx, sdktranslator.FormatGemini, core.Request{Model: "gpt-5.4"}, core.Options{}, doc); scope.valid() {
		t.Fatal("Gemini must not acquire a Claude-only replay cache identity")
	}
}

func TestCodexReferenceGeminiImageToolActualSends(t *testing.T) {
	const history = `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"capture","id":"call_capture","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"capture","id":"call_capture","response":{"content":[{"type":"text","text":"screenshot"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGVsbG8=","detail":"low"}}]}}}]}]}`
	for _, stream := range []bool{false, true} {
		for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
			for _, rule := range []string{"builtin", "override", "filter"} {
				t.Run(fmt.Sprintf("stream=%t/%s/%s", stream, mode, rule), func(t *testing.T) {
					captured := make(chan []byte, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, errRead := io.ReadAll(r.Body)
						if errRead != nil {
							t.Error(errRead)
							return
						}
						captured <- body
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"gemini-image\",\"status\":\"completed\",\"output\":[]}}\n\n")
					}))
					defer server.Close()
					cfg, auth := codexIdentityIntegrationConfig(), codexIdentityIntegrationAuth(server.URL)
					cfg.Codex.IdentityConvergence.Mode = mode
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
					if rule == "override" {
						cfg.Payload.Override[0].Params["input.1.output"] = "user tool output"
					} else if rule == "filter" {
						cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"input.1.output"}}}
					}
					codexIdentityIntegrationRun(t, NewCodexExecutor(cfg), t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: []byte(history)}, core.Options{SourceFormat: sdktranslator.FormatGemini}, stream)
					wire := ojson.ParseBytes(<-captured)
					output := wire.Get("input.1.output")
					switch rule {
					case "override":
						if output.String() != "user tool output" {
							t.Fatalf("tool output override was overwritten: %s", wire.Raw)
						}
					case "filter":
						if output.Exists() {
							t.Fatalf("tool output deletion was restored: %s", wire.Raw)
						}
					default:
						if mode == config.CodexConvergenceDevice {
							if !output.IsArray() || output.Get("0.text").String() != "screenshot" || output.Get("1.image_url").String() != "data:image/png;base64,aGVsbG8=" || output.Get("1.detail").String() != "low" {
								t.Fatalf("reference image output missing at receiver: %s", wire.Raw)
							}
						} else if output.Type != ojson.String || !strings.Contains(output.String(), `"content"`) {
							t.Fatalf("off tool rendering changed: %s", wire.Raw)
						}
					}
					if wire.Get("audit").Raw != `["once"]` || wire.Get("input.0.call_id").String() != "call_capture" || wire.Get("input.1.call_id").String() != "call_capture" {
						t.Fatalf("final barrier or pairing failed: %s", wire.Raw)
					}
				})
			}
		}
	}
}

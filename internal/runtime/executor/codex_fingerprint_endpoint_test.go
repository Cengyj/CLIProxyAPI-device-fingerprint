package executor

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexFingerprintToolIntent(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintOff, config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, tc := range []struct {
			name, options string
			images        int
		}{
			{"default", "", 1},
			{"empty", `,"tools":[]`, 0},
			{"none", `,"tool_choice":"none"`, 0},
			{"function", `,"tools":[{"name":"lookup","type":"function","parameters":{"type":"object"}}],"parallel_tool_calls":false`, 0},
			{"image", `,"tools":[{"type":"image_generation","output_format":"webp"}]`, 1},
			{"forced", `,"tool_choice":{"type":"image_generation"}`, 1},
			{"auto", `,"tool_choice":"auto"`, 1},
			{"required", `,"tool_choice":"required"`, 0},
			{"empty_forced", `,"tools":[],"tool_choice":{"type":"image_generation"}`, 0},
			{"function_forced", `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"tool_choice":{"type":"image_generation"}`, 0},
			{"legacy", `,"functions":[{"name":"lookup"}],"function_call":"auto"`, 0},
			{"legacy_none", `,"function_call":"none"`, 0},
			{"legacy_empty", `,"functions":[]`, 0},
			{"forced_with_image", `,"tools":[{"type":"image_generation","output_format":"webp"}],"tool_choice":{"type":"image_generation"}`, 1},
			{"filtered", "", 0},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				captures := make(chan fingerprintRequestCapture, 1)
				server := fingerprintCaptureServer(t, captures)
				defer server.Close()
				cfg := fingerprintWebsocketConfig(mode)
				cfg.DisableImageGeneration = config.DisableImageGenerationOff
				if tc.name == "filtered" {
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}, Params: []string{"tools"}}}
				}
				body := []byte(`{"input":[{"role":"user","content":"test"}]` + tc.options + `}`)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body}
				isolationPathExecute(t, t.Context(), NewCodexExecutor(cfg), isolationAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: body}, opts, false)
				got := <-captures
				root := ojson.ParseBytes(got.body)
				list := root.Get("tools")
				count := 0
				for _, tool := range list.Array() {
					if tool.Get("type").Str == "image_generation" {
						count++
					}
				}
				want := tc.images
				if mode == config.CodexFingerprintOff && tc.name != "filtered" {
					want = 1
				}
				if count != want {
					t.Errorf("images=%d want %d, tools=%s", count, want, list.Raw)
				}
				if tc.name == "function" && (list.Get("0.name").Str != "lookup" || root.Get("parallel_tool_calls").Raw != "false") {
					t.Error("explicit function or parallel restriction lost")
				}
				if (tc.name == "image" || tc.name == "forced_with_image") && list.Get("0.output_format").Str != "webp" {
					t.Error("image output format overwritten")
				}
				t.Logf("tools=%s parallel=%s include=%s instructions=%s", list.Raw, root.Get("parallel_tool_calls").Raw, root.Get("include").Raw, root.Get("instructions").Raw)
			})
		}
	}
}

func TestCodexFingerprintChatLegacyTools(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, tc := range []struct{ name, extra, want, choice string }{
			{"named", `,"function_call":{"name":"lookup"}`, "lookup", `{"type":"function","name":"lookup"}`},
			{"none", `,"function_call":"none"`, "lookup", `"none"`},
			{"modern", `,"function_call":"none","tools":[{"type":"function","function":{"name":"new"}}],"tool_choice":"auto"`, "new", `"auto"`},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				captures := make(chan fingerprintRequestCapture, 1)
				server := fingerprintCaptureServer(t, captures)
				defer server.Close()
				cfg := fingerprintWebsocketConfig(mode)
				cfg.DisableImageGeneration = config.DisableImageGenerationOff
				body := []byte(`{"messages":[{"role":"user","content":"hello"}],"functions":[{"name":"lookup","parameters":{"type":"object","x":9007199254740993}}],"parallel_tool_calls":false` + tc.extra + "}")
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: body}
				isolationPathExecute(t, t.Context(), NewCodexExecutor(cfg), isolationAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: body}, opts, false)
				out := ojson.ParseBytes((<-captures).body)
				if len(out.Get("tools").Array()) != 1 || out.Get("tools.0.name").Str != tc.want || out.Get("tool_choice").Raw != tc.choice || out.Get("parallel_tool_calls").Raw != "false" {
					t.Fatalf("tools=%s choice=%s parallel=%s", out.Get("tools").Raw, out.Get("tool_choice").Raw, out.Get("parallel_tool_calls").Raw)
				}
				if tc.want == "lookup" && out.Get("tools.0.parameters.x").Raw != "9007199254740993" {
					t.Fatal("schema lost precision")
				}
			})
		}
	}
}

func TestCodexFingerprintNativeCompactionReplay(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			captures := make(chan fingerprintRequestCapture, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				captures <- fingerprintRequestCapture{r.Header.Clone(), body}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"resp_compacted","status":"completed","output":[{"type":"compaction","encrypted_content":"opaque-fixture"},{"type":"function_call","name":"lookup","call_id":"call_compact","arguments":"{\"thread_id\":\"business\"}"}]}}`+"\n\n")
			}))
			defer server.Close()
			exec := NewCodexExecutor(fingerprintWebsocketConfig(mode))
			auth := isolationAuth(server.URL)
			send := func(body []byte) []byte {
				t.Helper()
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Headers: http.Header{"Session-Id": {"parent"}}}
				got, err := exec.Execute(t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: body}, opts)
				if err != nil {
					t.Fatal(err)
				}
				return got.Payload
			}
			response := send([]byte(`{"input":[{"role":"user","content":"test"},{"type":"compaction_trigger"}]}`))
			item := ojson.GetBytes(response, "output.0")
			if item.Get("type").Str != "compaction" || item.Get("encrypted_content").Str != "opaque-fixture" {
				t.Fatal("compaction did not reach client")
			}
			next := ojson.NewDocString(`{"input":[]}`)
			if err := next.SetRaw("input.-1", item.Raw); err != nil {
				t.Fatal(err)
			}
			call := ojson.GetBytes(response, "output.1")
			if err := next.SetRaw("input.-1", call.Raw); err != nil {
				t.Fatal(err)
			}
			if err := next.SetRaw("input.-1", `{"type":"function_call_output","output":"lookup-result"}`); err != nil {
				t.Fatal(err)
			}
			if err := next.Set("input.2.call_id", call.Get("call_id").Str); err != nil {
				t.Fatal(err)
			}
			if err := next.SetRaw("input.-1", `{"role":"user","content":"continue"}`); err != nil {
				t.Fatal(err)
			}
			send(next.Bytes())
			first, second := <-captures, <-captures
			if first.headers.Get("X-Codex-Beta-Features") != "remote_compaction_v2" || second.headers.Get("Session_id") != first.headers.Get("Session_id") || ojson.GetBytes(second.body, "input.0.encrypted_content").Str != "opaque-fixture" {
				t.Fatal("lost compacted history or association")
			}
			replayed := ojson.ParseBytes(second.body)
			if replayed.Get("input.1.arguments").Str != `{"thread_id":"business"}` ||
				replayed.Get("input.1.call_id").Str != "call_compact" || replayed.Get("input.2.call_id").Str != "call_compact" ||
				replayed.Get("input.2.output").Str != "lookup-result" {
				t.Fatal("lost replayed tool arguments, result or call association")
			}
		})
	}
}

func TestCodexFingerprintWebsocketBeta(t *testing.T) {
	for _, tc := range []struct {
		name, fallback, want string
		beta                 []string
	}{
		{"absent", "", "remote_compaction_v2", nil},
		{"configured", "configured", "configured", nil},
		{"multi", "configured", "first,second", []string{"first", "second"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, captures := fingerprintWebsocketServer(t)
			defer server.Close()
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintDevice)
			cfg.CodexHeaderDefaults.BetaFeatures = tc.fallback
			exec := NewCodexWebsocketsExecutor(cfg)
			body := []byte(`{"input":[]}`)
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Codex-Beta-Features": tc.beta}, OriginalRequest: body}
			_, err := exec.Execute(core.WithDownstreamWebsocket(t.Context()), isolationAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: body}, opts)
			if err != nil {
				t.Fatal(err)
			}
			got := <-captures
			if got.headers.Get("X-Codex-Beta-Features") != tc.want || got.headers.Get("Session_id") != "" {
				t.Errorf("beta %q or unexpected session %q", got.headers.Get("X-Codex-Beta-Features"), got.headers.Get("Session_id"))
			}
		})
	}
}

func TestCodexFingerprintEndpointNegotiation(t *testing.T) {
	const v2 = "remote_compaction_v2"
	for _, tc := range []struct {
		name string
		beta []string
		want string
	}{
		{"compact", nil, v2},
		{"absent", nil, v2},
		{"empty", []string{" "}, v2},
		{"list", []string{"opt_a", "opt_b, opt_c"}, "opt_a,opt_b,opt_c"},
		{"already", []string{v2 + ",opt", v2}, v2 + ",opt"},
		{"trigger", []string{"opt"}, "opt," + v2},
		{"override", []string{"opt"}, "operator"},
		{"off", nil, ""},
		{"siwc", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captures := make(chan fingerprintRequestCapture, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				captures <- fingerprintRequestCapture{r.Header.Clone(), body}
				if tc.name == "compact" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"resp_c","object":"response.compaction","output":[]}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+`{"type":"response.completed","response":{"id":"resp_ok","status":"completed","output":[]}}`+"\n\n")
			}))
			defer server.Close()
			auth := isolationAuth(server.URL)
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
			headers := http.Header{}
			for _, value := range tc.beta {
				headers.Add("X-Codex-Beta-Features", value)
			}
			body := []byte(`{"input":[{"role":"user","content":"test"}]}`)
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers}
			switch tc.name {
			case "compact":
				opts.Alt = "responses/compact"
				body = []byte(`{"input":[],"conversation_id":"caller","prompt_cache_key":"shared-cache","previous_response_id":"resp_prev","tools":[{"type":"web_search"}],"parallel_tool_calls":false}`)
			case "trigger":
				body = []byte(`{"stream":true,"input":[{"type":"compaction_trigger"},{"role":"user","content":"test"},{"type":"compaction_trigger"}]}`)
			case "off":
				cfg.Codex.Fingerprint.Mode = config.CodexFingerprintOff
			case "siwc":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
			case "override":
				auth.Attributes["header:X-Codex-Beta-Features"] = "operator"
			}
			opts.OriginalRequest = body
			isolationPathExecute(t, usage.WithAPIKey(t.Context(), "caller-a"), NewCodexExecutor(cfg), auth, core.Request{Model: "gpt-6-astra", Payload: body}, opts, tc.name == "trigger")
			got := <-captures
			if beta := strings.Join(got.headers.Values("X-Codex-Beta-Features"), ","); beta != tc.want {
				t.Errorf("beta %q, want %q", beta, tc.want)
			}
			root := ojson.ParseBytes(got.body)
			if tc.name == "trigger" && (len(root.Get("input").Array()) != 2 || root.Get("input.1.type").Str != "compaction_trigger") {
				t.Error("expected one terminal trigger")
			}
			if tc.name != "compact" {
				return
			}
			for _, field := range []string{"conversation_id", "prompt_cache_key", "client_metadata", "store", "stream"} {
				if root.Get(field).Exists() {
					t.Errorf("compact leaked %s", field)
				}
			}
			if root.Get("previous_response_id").Str != "resp_prev" || root.Get("parallel_tool_calls").Raw != "false" {
				t.Error("lost compact continuation or tool constraint")
			}
			if got.headers.Get("Session_id") != "ed992abc4d95b7b9" {
				t.Error("compact lost scoped cache association")
			}
			for _, key := range []string{"Session-Id", "Conversation_id", "Thread-Id", "X-Codex-Installation-Id", "X-Codex-Window-Id", "X-Client-Request-Id"} {
				if got.headers.Get(key) != "" {
					t.Errorf("unexpected compact header %s", key)
				}
			}
		})
	}
}

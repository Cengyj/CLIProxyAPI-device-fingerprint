package claude

import (
	"context"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexReferenceClaudeToolSchemaAndCache(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"Use inspect."}],"thinking":{"type":"enabled","budget_tokens":4096},"tools":[{"name":"inspect","strict":true,"cache_control":{"type":"ephemeral"},"defer_loading":false,"input_schema":{"type":"object","$schema":"root-dialect","$id":"urn:root","properties":{"text":{"type":"string","pattern":"\\p{L}+","$id":"urn:text","$schema":"nested-dialect"},"n":{"type":"integer","maximum":9223372036854775808},"list":{"type":"array","uniqueItems":true}},"patternProperties":{"\\p{L}+":{"type":"string"}},"x-extension":{"kept":true}}}]}`)
	for _, path := range []translatorcommon.CodexRequestPath{
		translatorcommon.CodexOriginalRequest,
		translatorcommon.CodexReferenceHTTP,
		translatorcommon.CodexReferenceCompact,
		translatorcommon.CodexReferenceWebsocketExecute,
		translatorcommon.CodexReferenceWebsocketStream,
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("path-%d/stream-%t", path, stream), func(t *testing.T) {
				ctx := translatorcommon.WithCodexRequestPath(context.Background(), path)
				result := sdktranslator.TranslateRequestEnvelope(ctx, sdktranslator.FormatClaude, sdktranslator.FormatCodex,
					sdktranslator.RequestEnvelope{Format: sdktranslator.FormatClaude, Model: "gpt-5.4", Stream: stream, Body: body})
				if result.Err != nil {
					t.Fatal(result.Err)
				}
				tool := ojson.GetBytesNoCopy(result.Body, "tools.0")
				for _, field := range []string{"parameters.$schema", "defer_loading", "input_schema"} {
					if tool.Get(field).Exists() {
						t.Fatalf("unexpected %s: %s", field, tool.Raw)
					}
				}
				reference := path != translatorcommon.CodexOriginalRequest
				for _, field := range []string{"cache_control", "parameters.$id", "parameters.properties.text.$id", "parameters.properties.text.$schema", "parameters.properties.text.pattern"} {
					if got := tool.Get(field).Exists(); got != reference {
						t.Fatalf("%s existence=%t, want %t: %s", field, got, reference, tool.Raw)
					}
				}
				for field, expected := range map[string]string{
					"strict":                                 "false",
					"parameters.properties.n.maximum":        "9223372036854775808",
					"parameters.x-extension.kept":            "true",
					"parameters.properties.list.uniqueItems": "true",
				} {
					if got := tool.Get(field).Raw; got != expected {
						t.Fatalf("%s=%s, want %s", field, got, expected)
					}
				}
				if ojson.GetBytesNoCopy(result.Body, "reasoning.effort").String() == "" || ojson.GetBytesNoCopy(result.Body, "input.0.content.0.text").String() != "Use inspect." {
					t.Fatalf("tool adaptation lost thinking or input: %s", result.Body)
				}
			})
		}
	}
}

func TestCodexReferenceClaudeToolSchemaDefaults(t *testing.T) {
	cases := []struct {
		name, raw, expected string
	}{
		{"missing", "", `{"type":"object","properties":{}}`},
		{"null", "null", `{"type":"object","properties":{}}`},
		{"empty object", `{}`, `{"type":"object","properties":{}}`},
		{"object without properties", `{"type":"object"}`, `{"type":"object","properties":{}}`},
		{"null properties", `{"type":"object","properties":null}`, `{"type":"object","properties":null}`},
		{"type union", `{"type":["object","null"]}`, `{"type":["object","null"]}`},
		{"string type", `{"type":"string"}`, `{"type":"string"}`},
		{"null type", `{"type":null}`, `{"type":"object","properties":{}}`},
		{"empty array", `[]`, `[]`},
		{"array", `[1]`, `[1]`},
		{"scalar string", `"text"`, `{"type":"object","properties":{}}`},
		{"scalar number", `42`, `{"type":"object","properties":{}}`},
		{"scalar boolean", `true`, `{"type":"object","properties":{}}`},
	}
	ctx := translatorcommon.WithCodexRequestPath(context.Background(), translatorcommon.CodexReferenceHTTP)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"messages":[{"role":"user","content":"test"}],"tools":[{"name":"inspect"}]}`)
			if tc.raw != "" {
				if errSet := doc.SetRaw("tools.0.input_schema", tc.raw); errSet != nil {
					t.Fatal(errSet)
				}
			}
			out, errConvert := ConvertClaudeRequestToCodexContext(ctx, "gpt-5.4", doc.Bytes(), false)
			if errConvert != nil {
				t.Fatal(errConvert)
			}
			if got := ojson.GetBytesNoCopy(out, "tools.0.parameters").Raw; got != tc.expected {
				t.Fatalf("parameters=%s, want %s; body=%s", got, tc.expected, out)
			}
		})
	}
}

func TestCodexReferenceClaudeDeferredToolDeclarations(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"Use available tools."}],"tools":[{"name":"eager","input_schema":{}},{"name":"deferred","defer_loading":true,"cache_control":{"type":"ephemeral"},"input_schema":{"$id":"urn:deferred","type":"object"}},{"name":"deferred2","defer_loading":true,"input_schema":{}}]}`)
	for _, reference := range []bool{false, true} {
		t.Run(fmt.Sprintf("reference-%t", reference), func(t *testing.T) {
			ctx := context.Background()
			if reference {
				ctx = translatorcommon.WithCodexRequestPath(ctx, translatorcommon.CodexReferenceHTTP)
			}
			out, errConvert := ConvertClaudeRequestToCodexContext(ctx, "gpt-5.4", body, false)
			if errConvert != nil {
				t.Fatal(errConvert)
			}
			tools := ojson.GetBytesNoCopy(out, "tools").Array()
			wantNames := []string{"eager"}
			if reference {
				wantNames = append(wantNames, "deferred", "deferred2")
			}
			if len(tools) != len(wantNames) {
				t.Fatalf("tools=%d, want %d: %s", len(tools), len(wantNames), out)
			}
			for i, name := range wantNames {
				if tools[i].Get("name").String() != name || tools[i].Get("defer_loading").Exists() {
					t.Fatalf("tool %d changed name/order or retained defer_loading: %s", i, tools[i].Raw)
				}
			}
		})
	}
}

func TestCodexReferenceClaudeExplicitToolDiscovery(t *testing.T) {
	body := []byte(`{"tools":[{"name":"deferred","defer_loading":true,"input_schema":{"type":"object"}}],"messages":[{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_reference","name":"deferred"}},{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"new_tool","input_schema":{"type":"object","properties":{"value":{"type":"string"}}}}}}]},{"role":"user","content":"Use the tools."}]}`)
	ctx := translatorcommon.WithCodexRequestPath(context.Background(), translatorcommon.CodexReferenceHTTP)
	out, errConvert := ConvertClaudeRequestToCodexContext(ctx, "gpt-5.4", body, false)
	if errConvert != nil {
		t.Fatal(errConvert)
	}
	if ojson.GetBytesNoCopy(out, "tools.#").Int() != 1 || ojson.GetBytesNoCopy(out, "tools.0.name").String() != "deferred" {
		t.Fatalf("deferred declaration not emitted at top level: %s", out)
	}
	additional := ojson.GetBytesNoCopy(out, `input.#(type=="additional_tools").tools`).Array()
	if len(additional) != 1 || additional[0].Get("name").String() != "new_tool" {
		t.Fatalf("tool_reference duplicated a declaration or explicit discovery was lost: %s", out)
	}
}

type referenceClaudeToolHooks struct {
	sdktranslator.PluginHooks
	calls int
	seen  string
}

func (h *referenceClaudeToolHooks) NormalizeRequest(_ context.Context, _, _ sdktranslator.Format, _ string, body []byte, _ bool) []byte {
	h.calls++
	h.seen = ojson.GetBytesNoCopy(body, "tools.0.parameters.$id").String()
	doc := ojson.NewDoc(body)
	_ = doc.Delete("tools.0.parameters.$id")
	return doc.Bytes()
}

func TestCodexReferenceClaudeToolPolicyKeepsPluginAndCompat(t *testing.T) {
	r := sdktranslator.NewRegistry()
	r.RegisterRequestEnvelope(sdktranslator.FormatClaude, sdktranslator.FormatCodex, func(ctx context.Context, req sdktranslator.RequestEnvelope) sdktranslator.RequestEnvelope {
		req.Body, req.Err = ConvertClaudeRequestToCodexContext(ctx, req.Model, req.Body, req.Stream)
		return req
	})
	hooks := &referenceClaudeToolHooks{}
	r.SetPluginHooks(hooks)
	body := []byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"reason","signature":"opaque-compat"},{"type":"text","text":"answer"}]}],"tools":[{"name":"inspect","input_schema":{"type":"object","$id":"urn:fixture"}}]}`)
	ctx := translatorcommon.WithCodexRequestPath(context.Background(), translatorcommon.CodexReferenceHTTP)
	result := r.TranslateRequestEnvelope(ctx, sdktranslator.FormatClaude, sdktranslator.FormatCodex, sdktranslator.RequestEnvelope{Model: "gpt-5.4", Body: body})
	if result.Err != nil || hooks.calls != 1 || hooks.seen != "urn:fixture" || ojson.GetBytesNoCopy(result.Body, "tools.0.parameters.$id").Exists() {
		t.Fatalf("plugin no longer follows scoped translation: calls=%d seen=%s err=%v body=%s", hooks.calls, hooks.seen, result.Err, result.Body)
	}
	compat, errCompat := ConvertClaudeRequestToCodexWithCompatContext(ctx, "deepseek-v4", body, false)
	if errCompat != nil || ojson.GetBytesNoCopy(compat, `input.#(type=="reasoning").encrypted_content`).String() != "opaque-compat" || ojson.GetBytesNoCopy(compat, "tools.0.parameters.$id").String() != "urn:fixture" {
		t.Fatalf("tool policy changed explicit thinking compatibility: err=%v body=%s", errCompat, compat)
	}
	if !sdktranslator.HasStreamResponseTransformer(sdktranslator.FormatClaude, sdktranslator.FormatCodex) ||
		!sdktranslator.HasNonStreamResponseTransformer(sdktranslator.FormatClaude, sdktranslator.FormatCodex) {
		t.Fatal("tool adaptation removed a response route")
	}
}

package chat_completions

import (
	"context"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexReferenceChatToolStrict(t *testing.T) {
	cases := []struct {
		name, raw, original, reference string
	}{
		{"missing", "", "false", "false"},
		{"null", "null", "null", "false"},
		{"true", "true", "true", "true"},
		{"false", "false", "false", "false"},
		{"string", `"invalid"`, `"invalid"`, `"invalid"`},
		{"number", "0", "0", "0"},
		{"object", `{}`, `{}`, `{}`},
		{"array", `[]`, `[]`, `[]`},
	}
	paths := []translatorcommon.CodexRequestPath{
		translatorcommon.CodexOriginalRequest,
		translatorcommon.CodexReferenceHTTP,
		translatorcommon.CodexReferenceCompact,
		translatorcommon.CodexReferenceWebsocketExecute,
		translatorcommon.CodexReferenceWebsocketStream,
	}
	for _, path := range paths {
		for _, stream := range []bool{false, true} {
			for _, tc := range cases {
				t.Run(fmt.Sprintf("path-%d/stream-%t/%s", path, stream, tc.name), func(t *testing.T) {
					doc := ojson.NewDocString(`{"messages":[{"role":"user","content":"Use inspect."}],"tools":[{"type":"function","function":{"name":"inspect","parameters":{"type":"object","properties":{"n":{"type":"integer","maximum":9223372036854775808}}}}}],"reasoning_effort":"high"}`)
					if tc.raw != "" {
						if errSet := doc.SetRaw("tools.0.function.strict", tc.raw); errSet != nil {
							t.Fatal(errSet)
						}
					}
					ctx := translatorcommon.WithCodexRequestPath(context.Background(), path)
					result := sdktranslator.TranslateRequestEnvelope(ctx, sdktranslator.FormatOpenAI, sdktranslator.FormatCodex,
						sdktranslator.RequestEnvelope{Format: sdktranslator.FormatOpenAI, Model: "gpt-5.4", Stream: stream, Body: doc.Bytes()})
					if result.Err != nil {
						t.Fatal(result.Err)
					}
					want := tc.original
					if path != translatorcommon.CodexOriginalRequest {
						want = tc.reference
					}
					if got := ojson.GetBytesNoCopy(result.Body, "tools.0.strict").Raw; got != want {
						t.Fatalf("strict = %s, want %s; body=%s", got, want, result.Body)
					}
					for field, expected := range map[string]string{
						"tools.0.parameters.properties.n.maximum": "9223372036854775808",
						"reasoning.effort":                        `"high"`,
						"input.0.content.0.text":                  `"Use inspect."`,
					} {
						if got := ojson.GetBytesNoCopy(result.Body, field).Raw; got != expected {
							t.Fatalf("unrelated field %s = %s, want %s", field, got, expected)
						}
					}
				})
			}
		}
	}
}

type referenceChatToolHooks struct {
	sdktranslator.PluginHooks
	calls int
	seen  string
}

func (h *referenceChatToolHooks) NormalizeRequest(_ context.Context, _, _ sdktranslator.Format, _ string, body []byte, _ bool) []byte {
	h.calls++
	h.seen = ojson.GetBytesNoCopy(body, "tools.0.strict").Raw
	doc := ojson.NewDoc(body)
	_ = doc.Set("tools.0.strict", true)
	return doc.Bytes()
}

func TestCodexReferenceChatToolEnvelopeKeepsPluginAndResponseRoutes(t *testing.T) {
	r := sdktranslator.NewRegistry()
	r.RegisterRequestEnvelope(sdktranslator.FormatOpenAI, sdktranslator.FormatCodex, convertCodexChatEnvelope)
	hooks := &referenceChatToolHooks{}
	r.SetPluginHooks(hooks)
	ctx := translatorcommon.WithCodexRequestPath(context.Background(), translatorcommon.CodexReferenceHTTP)
	result := r.TranslateRequestEnvelope(ctx, sdktranslator.FormatOpenAI, sdktranslator.FormatCodex, sdktranslator.RequestEnvelope{
		Model: "gpt-5.4", Body: []byte(`{"messages":[{"role":"user","content":"test"}],"tools":[{"type":"function","function":{"name":"inspect","strict":null,"parameters":{}}}]}`),
	})
	if result.Err != nil || hooks.calls != 1 || hooks.seen != "false" || !ojson.GetBytesNoCopy(result.Body, "tools.0.strict").Bool() {
		t.Fatalf("native conversion/plugin order changed: calls=%d seen=%s error=%v body=%s", hooks.calls, hooks.seen, result.Err, result.Body)
	}
	if !sdktranslator.HasStreamResponseTransformer(sdktranslator.FormatOpenAI, sdktranslator.FormatCodex) ||
		!sdktranslator.HasNonStreamResponseTransformer(sdktranslator.FormatOpenAI, sdktranslator.FormatCodex) {
		t.Fatal("request envelope registration removed a response route")
	}
}

func TestCodexReferenceChatToolDirectDefaultsStayOriginal(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","function":{"name":"inspect","strict":null,"parameters":{}}}]}`)
	for _, convert := range []func(string, []byte, bool) ([]byte, error){ConvertOpenAIRequestToCodex, ConvertOpenAIRequestToResponses} {
		out, errConvert := convert("gpt-5.4", body, false)
		if errConvert != nil || ojson.GetBytesNoCopy(out, "tools.0.strict").Raw != "null" {
			t.Fatalf("unscoped converter changed strict null: err=%v body=%s", errConvert, out)
		}
	}
}

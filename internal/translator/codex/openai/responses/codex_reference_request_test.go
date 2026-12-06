package responses

import (
	"bytes"
	"context"
	"testing"

	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type referenceRequestHooks struct {
	sdktranslator.PluginHooks
	calls int
	seen  []byte
}

func (h *referenceRequestHooks) NormalizeRequest(_ context.Context, _, _ sdktranslator.Format, _ string, body []byte, _ bool) []byte {
	h.calls++
	h.seen = bytes.Clone(body)
	doc := ojson.NewDoc(body)
	_ = doc.SetRaw("input.-1", `{"type":"configuration_update","configuration":{"reasoning":{"effort":"low"}}}`)
	_ = doc.Set("plugin_seen", true)
	return doc.Bytes()
}

func TestReferenceResponsesEnvelopeKeepsPluginUpdateIntent(t *testing.T) {
	const raw = `{"model":"gpt-fixture","input":[],"parallel_tool_calls":false,"max_tokens":3,"store":true,"opaque":9007199254740993}`
	for _, path := range []translatorcommon.CodexRequestPath{translatorcommon.CodexOriginalRequest, translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceWebsocketExecute, translatorcommon.CodexReferenceWebsocketStream} {
		registry := sdktranslator.NewRegistry()
		registry.RegisterRequestEnvelope(sdktranslator.FormatOpenAIResponse, sdktranslator.FormatCodex, convertCodexResponsesEnvelope)
		hooks := &referenceRequestHooks{}
		registry.SetPluginHooks(hooks)
		ctx := translatorcommon.WithCodexRequestPath(context.Background(), path)
		out := registry.TranslateRequestEnvelope(ctx, sdktranslator.FormatOpenAIResponse, sdktranslator.FormatCodex, sdktranslator.RequestEnvelope{Model: "gpt-fixture", Body: []byte(raw), Stream: true})
		if out.Err != nil || hooks.calls != 1 || !out.ConfigurationUpdatesChanged || !ojson.GetBytesNoCopy(out.Body, "plugin_seen").Bool() {
			t.Fatalf("path=%d plugin/update tracking lost: calls=%d changed=%t err=%v body=%s", path, hooks.calls, out.ConfigurationUpdatesChanged, out.Err, out.Body)
		}
		if ojson.GetBytesNoCopy(out.Body, "opaque").Raw != "9007199254740993" {
			t.Fatalf("path=%d opaque integer lost precision: %s", path, out.Body)
		}
		if path == translatorcommon.CodexReferenceWebsocketStream && !bytes.Equal(hooks.seen, []byte(raw)) {
			t.Fatalf("native WS synthesized fields before plugin: %s", hooks.seen)
		}
	}
}

func TestReferenceResponsesImageOptionsAndUntargetedFields(t *testing.T) {
	raw := []byte(`{"model":"gpt-image-fixture","prompt":"  paint  ","size":"outer","quality":"high","partial_images":2,"parallel_tool_calls":false,"max_tokens":7,"tools":[{"type":"image_generation","size":null,"complexity":"high"}],"prompt_cache_options":{"x":1},"input_extension":9007199254740993}`)
	out, err := convertReferenceResponsesRequest(raw, translatorcommon.CodexReferenceHTTP)
	if err != nil {
		t.Fatal(err)
	}
	doc := ojson.ParseBytes(out)
	for path, want := range map[string]string{
		"input.0.content.0.text": `"paint"`, "prompt": "", "model": `"gpt-5.4-mini"`,
		"tools.0.model": `"gpt-image-fixture"`, "tools.0.size": "null", "tools.0.quality": `"high"`, "tools.0.partial_images": "2", "tools.0.complexity": `"high"`,
		"size": "", "quality": "", "partial_images": "", "max_tokens": "7", "parallel_tool_calls": "true", "store": "false",
		"prompt_cache_options": `{"x":1}`, "input_extension": "9007199254740993",
	} {
		if got := doc.Get(path); got.Raw != want || got.Exists() != (want != "") {
			t.Errorf("%s=%s, want %s (presence checked)", path, got.Raw, want)
		}
	}
}

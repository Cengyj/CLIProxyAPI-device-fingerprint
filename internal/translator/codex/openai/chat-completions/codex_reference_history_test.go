package chat_completions

import (
	"context"
	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	"strings"
	"testing"
)

func TestCodexReference070ChatHistoryScope(t *testing.T) {
	pixels := "data:image/png;base64," + strings.Repeat("A", 256)
	input := ojson.NewDocString(`{"messages":[{"role":"assistant","content":""},{"role":"user","content":"edit"}]}`)
	_ = input.Set("messages.0.content", pixels)
	raw := input.Bytes()
	for _, enabled := range []bool{false, true} {
		ctx := context.Background()
		if enabled {
			ctx = translatorcommon.WithCodexRequestPath(ctx, translatorcommon.CodexReferenceHTTP)
		}
		out, err := ConvertOpenAIRequestToCodexContext(ctx, "gpt-5.6-sol", raw, false)
		if err != nil {
			t.Fatal(err)
		}
		body := ojson.ParseBytes(out)
		if enabled {
			if body.Get("input.0.content.0.text").String() != "![generated image](cliproxy-image:1)" || body.Get("input.1.content.1.image_url").String() != pixels {
				t.Fatalf("history not prepared: %s", out)
			}
		} else if !strings.Contains(string(out), pixels) || strings.Contains(string(out), "cliproxy-image") {
			t.Fatal("off changed")
		}
		if string(raw) != input.String() {
			t.Fatal("caller input mutated")
		}
	}
}

func TestCodexReference070ChatToolHistoryOutput(t *testing.T) {
	pixels := "data:image/png;base64," + strings.Repeat("A", 400)
	for _, array := range []bool{false, true} {
		input := ojson.NewDocString(`{"messages":[{"role":"assistant","tool_calls":[{"id":"owned","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"owned","content":""},{"role":"user","content":"continue"}]}`)
		if array {
			_ = input.SetRaw("messages.1.content", `[{"type":"text","text":""},{"type":"image_url","image_url":{"url":"https://example.test/upload.png"}}]`)
			_ = input.Set("messages.1.content.0.text", pixels)
		} else {
			_ = input.Set("messages.1.content", pixels)
		}
		ctx := translatorcommon.WithCodexRequestPath(context.Background(), translatorcommon.CodexReferenceHTTP)
		out, err := ConvertOpenAIRequestToCodexContext(ctx, "gpt-5.6-sol", input.Bytes(), false)
		if err != nil {
			t.Fatal(err)
		}
		body := ojson.ParseBytes(out)
		if body.Get("input.2.call_id").String() != "owned" || body.Get("input.3.content.1").Exists() {
			t.Fatalf("ownership or reattachment: %s", out)
		}
		path := "input.2.output"
		if array {
			path += ".0.text"
			if body.Get("input.2.output.1.image_url").String() != "https://example.test/upload.png" {
				t.Fatal("structured tool media lost")
			}
		}
		if body.Get(path).String() != "![generated image](cliproxy-image:1)" {
			t.Fatalf("tool pixels retained: %s", out)
		}
	}
}

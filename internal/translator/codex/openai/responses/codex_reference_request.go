package responses

import (
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
)

// convertReferenceResponsesRequest implements the enabled OAuth Responses
// translation contract. The original converter remains the default. Executor
// preparation owns history hygiene, include merging and final payload rules.
func convertReferenceResponsesRequest(raw []byte, path translatorcommon.CodexRequestPath) ([]byte, error) {
	doc := ojson.NewDoc(raw)
	if path == translatorcommon.CodexReferenceHTTP {
		// Keep the caller bytes available to identity/routing and user-rule
		// matching. Image history edits share this translation document.
		if _, errHistory := codexrequest.StripCodexReferenceImageHistoryDoc(doc); errHistory != nil {
			return nil, errHistory
		}
	}
	if !doc.Get("input").Exists() {
		if prompt := strings.TrimSpace(doc.Get("prompt").String()); prompt != "" {
			_ = doc.Set("input", prompt)
			_ = doc.Delete("prompt")
		}
	}
	model := strings.TrimSpace(doc.Get("model").String())
	imageOnly := strings.HasPrefix(strings.ToLower(model), "gpt-image-")
	toolIndex := -1
	if tools := doc.Get("tools"); tools.IsArray() {
		for i, tool := range tools.Array() {
			if strings.TrimSpace(tool.Get("type").String()) == "image_generation" {
				toolIndex = i
				break
			}
		}
	}
	if imageOnly || toolIndex >= 0 {
		if toolIndex < 0 {
			_ = doc.SetRaw("tools", `[{"type":"image_generation"}]`)
			toolIndex = 0
		}
		toolPath := fmt.Sprintf("tools.%d.", toolIndex)
		if imageOnly && strings.TrimSpace(doc.Get(toolPath+"model").String()) == "" {
			_ = doc.Set(toolPath+"model", model)
		}
		for _, key := range []string{"size", "quality", "background", "output_format", "output_compression", "moderation", "style", "partial_images"} {
			if value := doc.Get(key); value.Exists() {
				if !doc.Get(toolPath + key).Exists() {
					_ = doc.SetRaw(toolPath+key, value.Raw)
				}
				_ = doc.Delete(key)
			}
		}
		if imageOnly {
			if !doc.Get("tool_choice").Exists() {
				_ = doc.SetRaw("tool_choice", `{"type":"image_generation"}`)
			}
			_ = doc.Set("model", "gpt-5.4-mini")
		}
	}
	// Append defaults in a stable order so unchanged attempts keep identical bytes.
	_ = doc.Set("stream", true)
	_ = doc.Set("store", false)
	_ = doc.Set("parallel_tool_calls", true)
	_ = doc.SetRaw("include", `["reasoning.encrypted_content"]`)
	for _, key := range []string{"max_output_tokens", "max_completion_tokens", "temperature", "top_p", "service_tier", "truncation", "user", "context_management"} {
		_ = doc.Delete(key)
	}
	input := doc.Get("input")
	if input.Type == ojson.String {
		message := ojson.NewDocString(`[{"type":"message","role":"user","content":[{"type":"input_text"}]}]`)
		_ = message.Set("0.content.0.text", input.String())
		_ = doc.SetRaw("input", message.String())
	} else if input.IsArray() {
		for i, item := range input.Array() {
			if item.Get("role").String() == "system" {
				_ = doc.Set(fmt.Sprintf("input.%d.role", i), "developer")
			}
		}
	}
	return doc.Bytes(), nil
}

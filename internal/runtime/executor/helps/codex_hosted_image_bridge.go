package helps

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

const (
	codexHostedImageBridgeMarker = "<cliproxy-codex-image-generation>"
	codexHostedImageBridgeText   = codexHostedImageBridgeMarker + "\nWhen the user asks for raster image generation or editing, use the OpenAI Responses native `image_generation` tool attached to this request. The local Codex client may not expose an `image_gen` namespace under custom/API-key providers; that does not mean image generation is unavailable. Do not claim the environment lacks image tooling solely because `image_gen` is absent, and do not ask the user to switch to CLI fallback as the primary fix.\n</cliproxy-codex-image-generation>"
)

// CodexHostedImageBridgeOptions contains the caller's resolved request policy.
// Eligible excludes other authentication branches and non-create control frames.
// ImageModel is validated by the caller against its supported image catalog.
type CodexHostedImageBridgeOptions struct {
	Enabled              bool
	Eligible             bool
	ImageModel           string
	RequestModel         string
	Headers              http.Header
	FreePlan             bool
	AllowHostedInjection bool
	AllowForcedChoice    bool
}

// ApplyCodexHostedImageBridgeDoc prepares optional hosted image tools before the
// final user payload rules. It never serializes the business document, changes
// configuration, or repairs the request's carrier model. Disabling the bridge
// leaves even existing hosted/local tool combinations unchanged.
func ApplyCodexHostedImageBridgeDoc(doc *ojson.Doc, opts CodexHostedImageBridgeOptions) (bool, error) {
	changed, instructions, err := PrepareCodexHostedImageBridgeDoc(doc, opts)
	if err != nil || !instructions {
		return changed, err
	}
	merged, errMerge := MergeCodexHostedImageBridgeInstructionsDoc(doc)
	return changed || merged, errMerge
}

// PrepareCodexHostedImageBridgeDoc preserves early tool and intent ordering while
// returning whether the later session-normalized instructions need bridge guidance.
func PrepareCodexHostedImageBridgeDoc(doc *ojson.Doc, opts CodexHostedImageBridgeOptions) (changed, instructions bool, err error) {
	if doc == nil || !opts.Enabled || !opts.Eligible {
		return false, false, nil
	}
	if hostedBridgeHasLocalTool(doc) {
		changed, err = hostedBridgePreferLocalTool(doc)
		return changed, false, err
	}
	if hostedBridgeInternalSubagent(doc, opts.Headers) {
		return false, false, nil
	}

	intent := hostedBridgeClassifyIntent(doc)
	allowInjection := opts.AllowHostedInjection && !opts.FreePlan &&
		!strings.HasSuffix(strings.ToLower(strings.TrimSpace(opts.RequestModel)), "spark")
	if allowInjection && (!CodexResponsesLiteRequestDoc(doc, opts.Headers) || intent.wantsImage()) &&
		(intent.wantsImage() || !hostedBridgeHasReasoningEffort(doc)) && !hostedBridgeHasExactHostedTool(doc) {
		model := strings.TrimSpace(opts.ImageModel)
		if model == "" {
			model = "gpt-image-2"
		}
		action := "generate"
		if hostedBridgeCarriesRecentImage(doc) {
			action = "edit"
		}
		tool := ojson.NewDocString(`{"type":"image_generation","action":"","model":""}`)
		if errSet := tool.Set("action", action); errSet != nil {
			return changed, instructions, fmt.Errorf("set hosted image action: %w", errSet)
		}
		if errSet := tool.Set("model", model); errSet != nil {
			return changed, instructions, fmt.Errorf("set hosted image model: %w", errSet)
		}
		if !doc.Get("tools").IsArray() {
			if errSet := doc.SetRawBytes("tools", []byte(`[]`)); errSet != nil {
				return changed, instructions, fmt.Errorf("initialize hosted image tools: %w", errSet)
			}
			changed = true
		}
		if errSet := doc.SetRawBytes("tools.-1", tool.Bytes()); errSet != nil {
			return changed, instructions, fmt.Errorf("append hosted image tool: %w", errSet)
		}
		changed = true
	}
	if !hostedBridgeHasHostedTool(doc) {
		return changed, instructions, nil
	}

	instructions = true
	// Route capability restrictions also prevent the bridge from forcing an
	// existing hosted tool. Final route validation still owns explicit choices.
	if opts.AllowForcedChoice && intent.forcesToolChoice() && hostedBridgeCanForceChoice(doc) {
		if errSet := doc.SetRawBytes("tool_choice", []byte(`{"type":"image_generation"}`)); errSet != nil {
			return changed, instructions, fmt.Errorf("set hosted image tool choice: %w", errSet)
		}
		changed = true
	}
	if hostedBridgeHasReasoningEffort(doc) &&
		(strings.TrimSpace(doc.Get("tool_choice.type").String()) == "image_generation" || intent.wantsImage()) {
		if errDelete := doc.Delete("reasoning.effort"); errDelete != nil {
			return changed, instructions, fmt.Errorf("remove hosted image reasoning effort: %w", errDelete)
		}
		changed = true
		if reasoning := doc.Get("reasoning"); reasoning.IsObject() && len(reasoning.Map()) == 0 {
			if errDelete := doc.Delete("reasoning"); errDelete != nil {
				return changed, instructions, fmt.Errorf("remove empty hosted image reasoning: %w", errDelete)
			}
		}
	}
	return changed, instructions, nil
}

// MergeCodexHostedImageBridgeInstructionsDoc runs after session-instruction preparation
// and before user payload rules. The caller uses the decision from the early tool phase.
func MergeCodexHostedImageBridgeInstructionsDoc(doc *ojson.Doc) (bool, error) {
	if doc == nil {
		return false, nil
	}
	changed := false
	instructions := doc.Get("instructions")
	if instructions.Type != ojson.String || !strings.Contains(instructions.String(), codexHostedImageBridgeMarker) {
		text := codexHostedImageBridgeText
		if instructions.Type == ojson.String && strings.TrimSpace(instructions.String()) != "" {
			text = instructions.String() + "\n\n" + text
		}
		if errSet := doc.Set("instructions", text); errSet != nil {
			return changed, fmt.Errorf("set hosted image instructions: %w", errSet)
		}
		changed = true
	}
	return changed, nil
}

func hostedBridgeHasReasoningEffort(doc *ojson.Doc) bool {
	effort := doc.Get("reasoning.effort")
	return effort.Type == ojson.String && strings.TrimSpace(effort.String()) != ""
}

func hostedBridgeArray(value ojson.Result) []ojson.Result {
	if !value.IsArray() {
		return nil
	}
	return value.Array()
}

func hostedBridgeIsLocalTool(tool ojson.Result) bool {
	switch tool.Get("type").String() {
	case "function":
		name := tool.Get("name").String()
		return name == "image_gen.imagegen" || name == "imagegen"
	case "namespace":
		if tool.Get("name").String() != "image_gen" {
			return false
		}
		for _, nested := range hostedBridgeArray(tool.Get("tools")) {
			if nested.Get("type").String() == "function" && nested.Get("name").String() == "imagegen" {
				return true
			}
		}
	}
	return false
}

func hostedBridgeHasLocalTool(doc *ojson.Doc) bool {
	for _, tool := range hostedBridgeArray(doc.Get("tools")) {
		if hostedBridgeIsLocalTool(tool) {
			return true
		}
	}
	for _, item := range hostedBridgeArray(doc.Get("input")) {
		if strings.TrimSpace(item.Get("type").String()) != "additional_tools" {
			continue
		}
		for _, tool := range hostedBridgeArray(item.Get("tools")) {
			if hostedBridgeIsLocalTool(tool) {
				return true
			}
		}
	}
	return false
}

func hostedBridgeHasExactHostedTool(doc *ojson.Doc) bool {
	for _, tool := range hostedBridgeArray(doc.Get("tools")) {
		if tool.Get("type").String() == "image_generation" {
			return true
		}
	}
	return false
}

func hostedBridgeHasHostedTool(doc *ojson.Doc) bool {
	for _, tool := range hostedBridgeArray(doc.Get("tools")) {
		if strings.TrimSpace(tool.Get("type").String()) == "image_generation" {
			return true
		}
	}
	return false
}

func hostedBridgePreferLocalTool(doc *ojson.Doc) (bool, error) {
	changed := false
	tools := doc.Get("tools")
	if tools.IsArray() {
		items := tools.Array()
		for index := len(items) - 1; index >= 0; index-- {
			if strings.TrimSpace(items[index].Get("type").String()) != "image_generation" {
				continue
			}
			if errDelete := doc.Delete(fmt.Sprintf("tools.%d", index)); errDelete != nil {
				return changed, fmt.Errorf("remove hosted tool beside local imagegen: %w", errDelete)
			}
			changed = true
		}
		if changed && len(doc.Get("tools").Array()) == 0 {
			if errDelete := doc.Delete("tools"); errDelete != nil {
				return changed, fmt.Errorf("remove empty hosted tools array: %w", errDelete)
			}
		}
	}
	if strings.TrimSpace(doc.Get("tool_choice.type").String()) == "image_generation" {
		if errSet := doc.Set("tool_choice", "auto"); errSet != nil {
			return changed, fmt.Errorf("restore local imagegen tool choice: %w", errSet)
		}
		changed = true
	}
	return changed, nil
}

func hostedBridgeInternalSubagent(doc *ojson.Doc, headers http.Header) bool {
	label := strings.TrimSpace(headers.Get("X-Openai-Subagent"))
	if label == "" {
		label = strings.TrimSpace(doc.Get("client_metadata.x-openai-subagent").String())
	}
	return label != "" && !strings.EqualFold(label, "collab_spawn")
}

func hostedBridgeCanForceChoice(doc *ojson.Doc) bool {
	choice := doc.Get("tool_choice")
	if choice.Exists() && choice.Type != ojson.Null &&
		(choice.Type != ojson.String || !strings.EqualFold(strings.TrimSpace(choice.String()), "auto")) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(doc.Get("text.format.type").String())) {
	case "json_schema", "json_object":
		return false
	}
	return true
}

func hostedBridgeCarriesRecentImage(doc *ojson.Doc) bool {
	items := hostedBridgeArray(doc.Get("input"))
	for index := len(items) - 1; index >= 0 && index >= len(items)-4; index-- {
		role := strings.TrimSpace(items[index].Get("role").String())
		if role != "" && role != "user" {
			continue
		}
		for _, part := range hostedBridgeArray(items[index].Get("content")) {
			switch strings.TrimSpace(part.Get("type").String()) {
			case "input_image", "image_url":
				return true
			}
		}
	}
	return false
}

type hostedBridgeIntent struct {
	level      int
	turnServed bool
}

const (
	hostedBridgeIntentNone = iota
	hostedBridgeIntentKeyword
	hostedBridgeIntentExplicit
)

func (intent hostedBridgeIntent) wantsImage() bool {
	return intent.level != hostedBridgeIntentNone
}

func (intent hostedBridgeIntent) forcesToolChoice() bool {
	return intent.level == hostedBridgeIntentExplicit && !intent.turnServed
}

func hostedBridgeClassifyIntent(doc *ojson.Doc) hostedBridgeIntent {
	input := doc.Get("input")
	if input.Type == ojson.String {
		level, _ := hostedBridgeGradeText(input.String())
		return hostedBridgeIntent{level: level}
	}
	items := hostedBridgeArray(input)
	last := -1
	for index := len(items) - 1; index >= 0; index-- {
		if hostedBridgeMessage(items[index]) && hostedBridgeRole(items[index]) == "user" {
			last = index
			break
		}
	}
	if last < 0 {
		return hostedBridgeIntent{}
	}
	intent := hostedBridgeIntent{turnServed: hostedBridgeHasModelOutput(items[last+1:])}
	for index := last; index >= 0 && intent.level != hostedBridgeIntentExplicit; index-- {
		item := items[index]
		if !hostedBridgeMessage(item) || hostedBridgeRole(item) == "assistant" {
			break
		}
		if hostedBridgeRole(item) != "user" {
			continue
		}
		typedByUser := false
		for _, text := range hostedBridgeMessageTexts(item) {
			level, typed := hostedBridgeGradeText(text)
			if level > intent.level {
				intent.level = level
			}
			typedByUser = typedByUser || typed
		}
		if typedByUser {
			break
		}
	}
	return intent
}

func hostedBridgeRole(item ojson.Result) string {
	return strings.ToLower(strings.TrimSpace(item.Get("role").String()))
}

func hostedBridgeMessage(item ojson.Result) bool {
	switch strings.TrimSpace(item.Get("type").String()) {
	case "message":
		return true
	case "":
		return hostedBridgeRole(item) != ""
	}
	return false
}

func hostedBridgeHasModelOutput(items []ojson.Result) bool {
	for _, item := range items {
		if hostedBridgeMessage(item) {
			if hostedBridgeRole(item) == "assistant" {
				return true
			}
			continue
		}
		if strings.TrimSpace(item.Get("type").String()) != "additional_tools" {
			return true
		}
	}
	return false
}

func hostedBridgeMessageTexts(item ojson.Result) []string {
	content := item.Get("content")
	if content.Type == ojson.String {
		return []string{content.String()}
	}
	if !content.IsArray() {
		if text := item.Get("text"); text.Type == ojson.String {
			return []string{text.String()}
		}
		return nil
	}
	var texts []string
	for _, part := range content.Array() {
		switch strings.TrimSpace(part.Get("type").String()) {
		case "input_text", "output_text", "text":
			if text := part.Get("text"); text.Type == ojson.String && text.String() != "" {
				texts = append(texts, text.String())
			}
		}
	}
	return texts
}

func hostedBridgeGradeText(text string) (int, bool) {
	if strings.TrimSpace(text) == "" {
		return hostedBridgeIntentNone, false
	}
	userText, level := hostedBridgeStripContext(strings.ToLower(text))
	if hostedBridgeMentionsSkill(userText) {
		level = hostedBridgeIntentExplicit
	} else if level == hostedBridgeIntentNone && hostedBridgeImageKeyword(userText) {
		level = hostedBridgeIntentKeyword
	}
	return level, strings.TrimSpace(userText) != ""
}

// Client-injected context is not the user's current image request. An invoked
// skill block is graded separately from the catalog of available skills.
var hostedBridgeContextBlocks = [...]struct{ open, close string }{
	{"<skills_instructions>", "</skills_instructions>"},
	{"<skill>", "</skill>"},
	{"# agents.md instructions for", "</instructions>"},
	{"<instructions>", "</instructions>"},
	{"<user_instructions>", "</user_instructions>"},
	{"<environment_context>", "</environment_context>"},
	{"<permissions instructions>", "</permissions instructions>"},
	{"<collaboration_mode>", "</collaboration_mode>"},
	{"<multi_agent_mode>", "</multi_agent_mode>"},
	{"<multi_agent_role>", "</multi_agent_role>"},
	{"<model_switch>", "</model_switch>"},
	{"<turn_aborted>", "</turn_aborted>"},
	{"<user_shell_command>", "</user_shell_command>"},
	{"<image name=", "</image>"},
	{"</image>", ""},
	{codexHostedImageBridgeMarker, "</cliproxy-codex-image-generation>"},
}

func hostedBridgeStripContext(text string) (string, int) {
	var kept strings.Builder
	level := hostedBridgeIntentNone
	for {
		first, selected := -1, -1
		for index, block := range hostedBridgeContextBlocks {
			if at := strings.Index(text, block.open); at >= 0 && (first < 0 || at < first) {
				first, selected = at, index
			}
		}
		if first < 0 {
			if kept.Len() == 0 {
				return text, level
			}
			kept.WriteString(text)
			return kept.String(), level
		}
		block := hostedBridgeContextBlocks[selected]
		kept.WriteString(text[:first])
		kept.WriteByte('\n')
		inner := text[first+len(block.open):]
		text = ""
		if end := strings.Index(inner, block.close); end >= 0 {
			text, inner = inner[end+len(block.close):], inner[:end]
		}
		if block.open == "<skill>" {
			if hostedBridgeSkillName(inner) == "imagegen" {
				level = hostedBridgeIntentExplicit
			} else if level == hostedBridgeIntentNone && hostedBridgeMentionsSkill(inner) {
				level = hostedBridgeIntentKeyword
			}
		}
	}
}

func hostedBridgeSkillName(inner string) string {
	start := strings.Index(inner, "<name>")
	if start < 0 {
		return ""
	}
	inner = inner[start+len("<name>"):]
	if end := strings.Index(inner, "</name>"); end >= 0 {
		return strings.TrimSpace(inner[:end])
	}
	return ""
}

func hostedBridgeMentionsSkill(text string) bool {
	const mention = "$imagegen"
	for {
		at := strings.Index(text, mention)
		if at < 0 {
			return false
		}
		end := at + len(mention)
		if end == len(text) {
			return true
		}
		following := text[end]
		if !((following >= 'a' && following <= 'z') || (following >= '0' && following <= '9') || following == '_' || following == '-') {
			return true
		}
		text = text[end:]
	}
}

func hostedBridgeImageKeyword(text string) bool {
	for _, keyword := range [...]string{"画一", "画个", "画只", "画一张", "生成一张", "生成图片", "生图", "出图", "改图", "修图", "绘一张"} {
		if !strings.HasSuffix(keyword, "图") {
			if strings.Contains(text, keyword) {
				return true
			}
			continue
		}
		rest := text
		for {
			at := strings.Index(rest, keyword)
			if at < 0 {
				break
			}
			rest = rest[at+len(keyword):]
			noun := false
			for _, suffix := range [...]string{"标", "表", "层", "形", "纸", "例", "谱", "元"} {
				if strings.HasPrefix(rest, suffix) {
					noun = true
					break
				}
			}
			if !noun {
				return true
			}
		}
	}
	for _, keyword := range [...]string{"generate an image", "generate a image", "draw a ", "draw an ", "create an image", "make an image", "edit this image", "image generation", "generate image"} {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

package helps

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

const expectedHostedBridgeInstructions = "<cliproxy-codex-image-generation>\nWhen the user asks for raster image generation or editing, use the OpenAI Responses native `image_generation` tool attached to this request. The local Codex client may not expose an `image_gen` namespace under custom/API-key providers; that does not mean image generation is unavailable. Do not claim the environment lacks image tooling solely because `image_gen` is absent, and do not ask the user to switch to CLI fallback as the primary fix.\n</cliproxy-codex-image-generation>"

func bridgeTestOptions() CodexHostedImageBridgeOptions {
	return CodexHostedImageBridgeOptions{
		Enabled: true, Eligible: true, ImageModel: "gpt-image-2", RequestModel: "gpt-5.6-sol", AllowHostedInjection: true, AllowForcedChoice: true,
	}
}

func TestCodexHostedImageBridgeDisabledPreservesBytes(t *testing.T) {
	const body = ` { "input":"$imagegen", "tools":[{"type":"function","name":"imagegen"},{"type":"image_generation","model":"explicit-model"}], "tool_choice":{"type":"image_generation"}, "reasoning":{"effort":"high"} } `
	for _, field := range []string{"enabled", "eligible"} {
		t.Run(field, func(t *testing.T) {
			doc := ojson.NewDocString(body)
			opts := bridgeTestOptions()
			if field == "enabled" {
				opts.Enabled = false
			} else {
				opts.Eligible = false
			}
			changed, errApply := ApplyCodexHostedImageBridgeDoc(doc, opts)
			if errApply != nil || changed || doc.String() != body {
				t.Fatalf("disabled bridge modified payload: changed=%v err=%v body=%s", changed, errApply, doc.String())
			}
		})
	}
	if changed, errApply := ApplyCodexHostedImageBridgeDoc(nil, bridgeTestOptions()); changed || errApply != nil {
		t.Fatalf("nil document: changed=%v err=%v", changed, errApply)
	}
}

func TestCodexHostedImageBridgeOrdinaryRequest(t *testing.T) {
	const input = `{"model":"gpt-5.6-sol","input":[{"role":"user","content":"ordinary request"}],"client_metadata":{"session_id":"original-session","untouched":{"n":1.00}},"prompt_cache_key":"original-cache","unknown":[true,null,1.00],"tool_choice":"auto"}`
	doc := ojson.NewDocString(input)
	opts := bridgeTestOptions()
	opts.Headers = http.Header{"Originator": {"client"}}
	originalHeaders := opts.Headers.Clone()
	changed, errApply := ApplyCodexHostedImageBridgeDoc(doc, opts)
	if errApply != nil || !changed {
		t.Fatalf("apply bridge: changed=%v err=%v", changed, errApply)
	}
	for path, want := range map[string]string{
		"tools.0.type": "image_generation", "tools.0.action": "generate", "tools.0.model": "gpt-image-2",
		"instructions": expectedHostedBridgeInstructions, "tool_choice": "auto",
		"model": "gpt-5.6-sol", "prompt_cache_key": "original-cache", "client_metadata.session_id": "original-session",
	} {
		if got := doc.Get(path); got.Type != ojson.String || got.String() != want {
			t.Errorf("%s = %s, want string %q", path, got.Raw, want)
		}
	}
	if got := doc.Get("tools").Array(); len(got) != 1 {
		t.Errorf("tools = %s, want exactly one", doc.Get("tools").Raw)
	}
	for _, path := range []string{"tools.0.output_format", "reasoning", "stream", "store"} {
		if doc.Get(path).Exists() {
			t.Errorf("bridge invented %s", path)
		}
	}
	for _, path := range []string{"input", "client_metadata", "unknown"} {
		if doc.Get(path).Raw != ojson.Get(input, path).Raw {
			t.Errorf("unrelated %s changed: %s", path, doc.Get(path).Raw)
		}
	}
	if !reflect.DeepEqual(opts.Headers, originalHeaders) {
		t.Fatal("bridge modified caller headers")
	}
	first := doc.String()
	if changed, errApply := ApplyCodexHostedImageBridgeDoc(doc, opts); errApply != nil || changed || doc.String() != first {
		t.Fatalf("ordinary request is not idempotent: changed=%v err=%v", changed, errApply)
	}
}

func TestCodexHostedImageBridgeConditionsAndTypes(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		configure   func(*CodexHostedImageBridgeOptions)
		wantTool    bool
		wantAction  string
		wantModel   string
		wantChoice  string
		wantEffort  string
		effortRaw   string
		wantSummary string
	}{
		{name: "missing tools", body: `{"input":"hello"}`, wantTool: true, wantAction: "generate", wantModel: "gpt-image-2"},
		{name: "null tools", body: `{"input":"hello","tools":null}`, wantTool: true, wantAction: "generate"},
		{name: "object tools", body: `{"input":"hello","tools":{"type":"function","name":"imagegen"}}`, wantTool: true, wantAction: "generate"},
		{name: "object nested tools", body: `{"input":[{"type":"additional_tools","tools":{"type":"function","name":"imagegen"}}]}`, wantTool: true, wantAction: "generate"},
		{name: "string tools", body: `{"input":"hello","tools":"imagegen"}`, wantTool: true, wantAction: "generate"},
		{name: "numeric tools", body: `{"input":"hello","tools":1}`, wantTool: true, wantAction: "generate"},
		{name: "boolean tools", body: `{"input":"hello","tools":true}`, wantTool: true, wantAction: "generate"},
		{name: "empty tools", body: `{"input":"hello","tools":[]}`, wantTool: true, wantAction: "generate"},
		{name: "default model", body: `{"input":"hello"}`, configure: func(o *CodexHostedImageBridgeOptions) { o.ImageModel = " " }, wantTool: true, wantModel: "gpt-image-2"},
		{name: "selected model", body: `{"input":"hello"}`, configure: func(o *CodexHostedImageBridgeOptions) {
			o.ImageModel = " gpt-image-2.5 "
			o.RequestModel = "gpt-5.6-sol"
		}, wantTool: true, wantModel: "gpt-image-2.5"},
		{name: "free plan", body: `{"input":"$imagegen"}`, configure: func(o *CodexHostedImageBridgeOptions) { o.FreePlan = true }},
		{name: "spark", body: `{"input":"$imagegen"}`, configure: func(o *CodexHostedImageBridgeOptions) { o.RequestModel = " GPT-5.3-CODEX-SPARK " }},
		{name: "unsupported route", body: `{"input":"$imagegen"}`, configure: func(o *CodexHostedImageBridgeOptions) {
			o.AllowHostedInjection = false
			o.AllowForcedChoice = false
		}},
		{name: "lite without image intent", body: `{"input":"hello","client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":true}}`},
		{name: "lite header without image intent", body: `{"input":"hello"}`, configure: func(o *CodexHostedImageBridgeOptions) {
			o.Headers = http.Header{"X-Openai-Internal-Codex-Responses-Lite": {"true"}}
		}},
		{name: "ordinary reasoning", body: `{"input":"hello","reasoning":{"effort":"high"}}`, wantEffort: "high"},
		{name: "null effort", body: `{"input":"hello","reasoning":{"effort":null}}`, wantTool: true, effortRaw: "null"},
		{name: "numeric effort", body: `{"input":"hello","reasoning":{"effort":123}}`, wantTool: true, effortRaw: "123"},
		{name: "blank effort", body: `{"input":"hello","reasoning":{"effort":"  "}}`, wantTool: true, wantEffort: "  "},
		{name: "explicit skill", body: `{"input":"$imagegen draw a cat","reasoning":{"effort":"high","summary":"auto"}}`, wantTool: true, wantChoice: "image_generation", wantSummary: "auto"},
		{name: "keyword", body: `{"input":"generate an image of a cat","reasoning":{"effort":"high"}}`, wantTool: true, wantAction: "generate"},
		{name: "recent image edit", body: `{"input":[{"role":"user","content":[{"type":"input_text","text":"edit this image"},{"type":"input_image","image_url":"data:image/png;base64,fixture"}]}]}`, wantTool: true, wantAction: "edit"},
		{name: "role omitted edit", body: `{"input":[{"content":[{"type":"image_url","image_url":"fixture"}]}]}`, wantTool: true, wantAction: "edit"},
		{name: "assistant image is not edit", body: `{"input":[{"role":"assistant","content":[{"type":"input_image","image_url":"fixture"}]}]}`, wantTool: true, wantAction: "generate"},
		{name: "content object is not image array", body: `{"input":[{"role":"user","content":{"type":"input_image","image_url":"fixture"}}]}`, wantTool: true, wantAction: "generate"},
		{name: "input object is not message array", body: `{"input":{"role":"user","content":"$imagegen"}}`, wantTool: true, wantAction: "generate"},
		{name: "image at fourth item", body: `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"fixture"}]},{"role":"assistant","content":"a"},{"role":"user","content":"b"},{"role":"user","content":"hello"}]}`, wantTool: true, wantAction: "edit"},
		{name: "image before last four", body: `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"fixture"}]},{"role":"assistant","content":"a"},{"role":"user","content":"b"},{"role":"assistant","content":"c"},{"role":"user","content":"hello"}]}`, wantTool: true, wantAction: "generate"},
		{name: "existing hosted retains missing fields", body: `{"input":"hello","tools":[{"type":"image_generation","output_format":"webp"}],"reasoning":{"effort":"high"}}`, wantTool: true, wantEffort: "high"},
		{name: "existing hosted retains action and model", body: `{"input":"edit this image","tools":[{"type":"image_generation","action":"generate","model":"explicit-model","output_format":"webp"}]}`, wantTool: true, wantAction: "generate", wantModel: "explicit-model"},
		{name: "existing hosted is allowed on free plan", body: `{"input":"hello","tools":[{"type":"image_generation"}]}`, configure: func(o *CodexHostedImageBridgeOptions) { o.FreePlan = true }, wantTool: true},
		{name: "existing hosted is not forced on blocked route", body: `{"input":"$imagegen","tools":[{"type":"image_generation"}],"tool_choice":"auto"}`, configure: func(o *CodexHostedImageBridgeOptions) {
			o.AllowHostedInjection = false
			o.AllowForcedChoice = false
		}, wantTool: true},
		{name: "pinned hosted drops effort", body: `{"input":"hello","tools":[{"type":"image_generation"}],"tool_choice":{"type":"image_generation"},"reasoning":{"effort":"high","summary":"concise"}}`, wantTool: true, wantChoice: "image_generation", wantSummary: "concise"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := ojson.NewDocString(tt.body)
			opts := bridgeTestOptions()
			if tt.configure != nil {
				tt.configure(&opts)
			}
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, opts); errApply != nil {
				t.Fatal(errApply)
			}
			tool := doc.Get("tools.0")
			hasTool := tool.Get("type").String() == "image_generation"
			if hasTool != tt.wantTool {
				t.Fatalf("hosted tool present=%v, want %v: %s", hasTool, tt.wantTool, doc.String())
			}
			if tt.wantAction != "" && tool.Get("action").String() != tt.wantAction {
				t.Errorf("action=%s, want %q", tool.Get("action").Raw, tt.wantAction)
			}
			if tt.wantModel != "" && tool.Get("model").String() != tt.wantModel {
				t.Errorf("model=%s, want %q", tool.Get("model").Raw, tt.wantModel)
			}
			if got := doc.Get("tool_choice.type").String(); got != tt.wantChoice {
				t.Errorf("choice.type=%q, want %q", got, tt.wantChoice)
			}
			if got := doc.Get("reasoning.effort"); got.Type == ojson.String && got.String() != tt.wantEffort {
				t.Errorf("effort=%s, want string %q or no string effort", got.Raw, tt.wantEffort)
			}
			if tt.wantEffort != "" && doc.Get("reasoning.effort").String() != tt.wantEffort {
				t.Errorf("effort was not preserved: %s", doc.Get("reasoning.effort").Raw)
			}
			if tt.effortRaw != "" && doc.Get("reasoning.effort").Raw != tt.effortRaw {
				t.Errorf("effort type or value changed: %s, want %s", doc.Get("reasoning.effort").Raw, tt.effortRaw)
			}
			if tt.wantSummary != "" && doc.Get("reasoning.summary").String() != tt.wantSummary {
				t.Errorf("reasoning summary changed: %s", doc.Get("reasoning").Raw)
			}
			if tt.wantTool && doc.Get("instructions").String() != expectedHostedBridgeInstructions {
				t.Errorf("missing bridge guidance: %s", doc.Get("instructions").Raw)
			}
			if !tt.wantTool && doc.Get("instructions").Exists() {
				t.Error("bridge added guidance without a hosted tool")
			}
		})
	}
}

func TestCodexHostedImageBridgePreservesExistingHostedFields(t *testing.T) {
	const tool = `{"type":"image_generation","model":null,"action":17,"output_format":"webp","complexity":"high","extra":{"n":1.00}}`
	doc := ojson.NewDocString(`{"input":"edit this image","tools":[` + tool + `]}`)
	if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
		t.Fatal(errApply)
	}
	if got := doc.Get("tools.0").Raw; got != tool {
		t.Fatalf("existing tool rewritten: %s", got)
	}
	if len(doc.Get("tools").Array()) != 1 {
		t.Fatal("existing hosted tool duplicated")
	}
}

func TestCodexHostedImageBridgeAppendsWithoutRewritingOtherTools(t *testing.T) {
	const original = `{"type":"namespace","name":"image_gen","tools":{"type":"function","name":"imagegen"},"extra":{"number":1.00}}`
	doc := ojson.NewDocString(`{"input":"hello","tools":[` + original + `]}`)
	if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
		t.Fatal(errApply)
	}
	if len(doc.Get("tools").Array()) != 2 || doc.Get("tools.0").Raw != original || doc.Get("tools.1.action").String() != "generate" {
		t.Fatalf("invalid namespace was treated as a local tool or changed: %s", doc.String())
	}
}

func TestCodexHostedImageBridgePrefersLocalTools(t *testing.T) {
	for _, local := range []string{
		`{"type":"function","name":"imagegen"}`,
		`{"type":"function","name":"image_gen.imagegen"}`,
		`{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen"}]}`,
	} {
		for _, nested := range []bool{false, true} {
			t.Run(local+"/nested="+map[bool]string{true: "true", false: "false"}[nested], func(t *testing.T) {
				doc := ojson.NewDocString(`{"input":[],"tools":[{"type":"image_generation","model":"explicit"},{"type":"function","name":"keep","parameters":{"n":1.00}},{"type":"image_generation"}],"tool_choice":{"type":"image_generation"},"instructions":"original","reasoning":{"effort":"high"}}`)
				if nested {
					if errSet := doc.SetRawBytes("input.0", []byte(`{"type":"additional_tools","tools":[`+local+`]}`)); errSet != nil {
						t.Fatal(errSet)
					}
				} else if errSet := doc.SetRawBytes("tools.-1", []byte(local)); errSet != nil {
					t.Fatal(errSet)
				}
				if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
					t.Fatal(errApply)
				}
				for _, tool := range doc.Get("tools").Array() {
					if tool.Get("type").String() == "image_generation" {
						t.Error("hosted tool retained beside local imagegen")
					}
				}
				if doc.Get("tools.0.name").String() != "keep" || doc.Get("tools.0.parameters").Raw != `{"n":1.00}` ||
					doc.Get("tool_choice").String() != "auto" || doc.Get("instructions").String() != "original" || doc.Get("reasoning.effort").String() != "high" {
					t.Fatalf("local tool precedence changed unrelated semantics: %s", doc.String())
				}
			})
		}
	}
	doc := ojson.NewDocString(`{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"imagegen"}]}],"tools":[{"type":"image_generation"}]}`)
	if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
		t.Fatal(errApply)
	}
	if doc.Get("tools").Exists() {
		t.Fatal("empty tools array should be removed after hosted-only deletion")
	}
}

func TestCodexHostedImageBridgeSubagents(t *testing.T) {
	for _, tt := range []struct {
		name, header, metadata string
		wantTool               bool
	}{
		{"header guardian", "guardian", "collab_spawn", false},
		{"body guardian", "", "guardian", false},
		{"body compact", "", "compact", false},
		{"header user agent", " COLLAB_SPAWN ", "guardian", true},
		{"body user agent", "", "collab_spawn", true},
		{"no label", "", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":"$imagegen","reasoning":{"effort":"high"}}`)
			if errSet := doc.Set("client_metadata.x-openai-subagent", tt.metadata); errSet != nil {
				t.Fatal(errSet)
			}
			original := doc.String()
			opts := bridgeTestOptions()
			opts.Headers = http.Header{"X-Openai-Subagent": {tt.header}}
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, opts); errApply != nil {
				t.Fatal(errApply)
			}
			if got := doc.Get("tools").Exists(); got != tt.wantTool {
				t.Errorf("tools present=%v, want %v", got, tt.wantTool)
			}
			if !tt.wantTool && doc.String() != original {
				t.Fatal("internal subagent was modified")
			}
		})
	}
}

func TestCodexHostedImageBridgeCurrentTurnIntent(t *testing.T) {
	tests := []struct {
		name, input string
		wantTool    bool
		wantForce   bool
	}{
		{"explicit text", `"$imagegen cat"`, true, true},
		{"explicit link", `"[$imagegen](plugin://skill)"`, true, true},
		{"different skill", `"$imagegen-batch"`, false, false},
		{"keyword english", `"generate an image"`, true, false},
		{"keyword chinese", `"画一只猫"`, true, false},
		{"coding noun", `"修改图标，导出图表"`, false, false},
		{"skill catalog", `"<skills_instructions>use $imagegen</skills_instructions> repair the code"`, false, false},
		{"truncated context", `"<environment_context>$imagegen"`, false, false},
		{"nested quoted skill", `"<instructions><skill><name>imagegen</name></skill></instructions> code"`, false, false},
		{"active skill", `[{"role":"user","content":"draw something"},{"role":"user","content":"<skill><name>imagegen</name></skill>"}]`, true, true},
		{"helper skill mentions imagegen", `[{"role":"user","content":"<skill><name>sprite</name>use $imagegen</skill>"}]`, true, false},
		{"old image turn", `[{"role":"user","content":"$imagegen"},{"role":"assistant","content":"done"},{"role":"user","content":"fix code"}]`, false, false},
		{"latest user anchor", `[{"role":"user","content":"$imagegen"},{"role":"user","content":"fix code"}]`, false, false},
		{"assistant continuation", `[{"role":"user","content":"$imagegen"},{"role":"assistant","content":"working"}]`, true, false},
		{"tool continuation", `[{"role":"user","content":"$imagegen"},{"type":"function_call_output","call_id":"owned","output":"done"}]`, true, false},
		{"additional tools not served", `[{"role":"user","content":"$imagegen"},{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]}]`, true, true},
		{"developer not user intent", `[{"role":"developer","content":"$imagegen"},{"role":"user","content":"fix code"}]`, false, false},
		{"split text parts", `[{"role":"user","content":[{"type":"input_text","text":"<environment_context>$imagegen</environment_context>"},{"type":"input_text","text":"fix code"}]}]`, false, false},
		{"user text fallback", `[{"role":"user","text":"$imagegen"}]`, true, true},
		{"empty input", `[]`, false, false},
		{"null input", `null`, false, false},
		{"boolean input", `true`, false, false},
		{"object input", `{"role":"user","content":"$imagegen"}`, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":` + tt.input + `,"reasoning":{"effort":"high"}}`)
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
				t.Fatal(errApply)
			}
			if got := doc.Get("tools.0.type").String() == "image_generation"; got != tt.wantTool {
				t.Errorf("tool=%v want %v: %s", got, tt.wantTool, doc.String())
			}
			if got := doc.Get("tool_choice.type").String() == "image_generation"; got != tt.wantForce {
				t.Errorf("forced=%v want %v", got, tt.wantForce)
			}
			if got := doc.Get("reasoning.effort").Exists(); got == tt.wantTool {
				t.Errorf("effort presence=%v, want %v", got, !tt.wantTool)
			}
		})
	}
}

func TestCodexHostedImageBridgePreservesExplicitChoiceAndJSONFormat(t *testing.T) {
	for _, choice := range []string{`"none"`, `"required"`, `"lookup"`, `{"type":"function","name":"lookup"}`, `true`, `17`, `[]`} {
		t.Run(choice, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":"$imagegen","tool_choice":` + choice + `}`)
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
				t.Fatal(errApply)
			}
			if got := doc.Get("tool_choice").Raw; got != choice {
				t.Fatalf("choice=%s, want original %s", got, choice)
			}
		})
	}
	for _, format := range []string{"json_object", "json_schema"} {
		t.Run(format, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":"$imagegen","tool_choice":"auto"}`)
			if errSet := doc.Set("text.format.type", format); errSet != nil {
				t.Fatal(errSet)
			}
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
				t.Fatal(errApply)
			}
			if doc.Get("tool_choice").String() != "auto" {
				t.Fatal("image choice forced for a structured JSON reply")
			}
		})
	}
	for _, choice := range []string{`null`, `" AUTO "`} {
		t.Run("force "+choice, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":"$imagegen","tool_choice":` + choice + `}`)
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
				t.Fatal(errApply)
			}
			if doc.Get("tool_choice.type").String() != "image_generation" {
				t.Fatal("eligible explicit skill did not select hosted image tool")
			}
		})
	}
}

func TestCodexHostedImageBridgeInstructions(t *testing.T) {
	for _, tt := range []struct{ raw, prefix string }{
		{`null`, ""}, {`""`, ""}, {`"  "`, ""}, {`{}`, ""}, {`[]`, ""}, {`23`, ""}, {`true`, ""},
		{`"original"`, "original\n\n"},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			doc := ojson.NewDocString(`{"input":"hello","instructions":` + tt.raw + `}`)
			if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
				t.Fatal(errApply)
			}
			if got := doc.Get("instructions").String(); got != tt.prefix+expectedHostedBridgeInstructions {
				t.Fatalf("instructions=%q", got)
			}
		})
	}
	doc := ojson.NewDocString(`{"input":"hello","instructions":"existing <cliproxy-codex-image-generation> marker only"}`)
	if _, errApply := ApplyCodexHostedImageBridgeDoc(doc, bridgeTestOptions()); errApply != nil {
		t.Fatal(errApply)
	}
	if got := doc.Get("instructions").String(); got != "existing <cliproxy-codex-image-generation> marker only" {
		t.Fatalf("reference marker compatibility changed: %q", got)
	}
}

func BenchmarkCodexHostedImageBridgeDisabled(b *testing.B) {
	doc := ojson.NewDocString(`{"input":"hello"}`)
	opts := CodexHostedImageBridgeOptions{Eligible: true}
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		if changed, errApply := ApplyCodexHostedImageBridgeDoc(doc, opts); changed || errApply != nil {
			b.Fatal("disabled bridge changed document")
		}
	}
}

package codexrequest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexReferenceImageSizeVectors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		path  string
		want  string
		count int
	}{
		{"string", `{"input":"draw\t \n","tools":[{"type":"image_generation","size":" 1024x768 "}]}`, "input", "draw\n\nPreferred image size: 1024x768.", -1},
		{"first user", `{"input":[{"role":"developer","content":"policy"},{"role":"user","content":"draw"},{"role":"user","content":"later"}],"tools":[{"type":"image_generation","size":"wide"}]}`, "input.1.content", "draw\n\nPreferred image size: wide.", 3},
		{"first text regardless part type", `{"input":[{"role":"user","content":[{"type":"unknown","text":"a"},{"type":"input_text","text":"b"}]}],"tools":[{"type":"image_generation","size":"wide"}]}`, "input.0.content.0.text", "a\n\nPreferred image size: wide.", 1},
		{"append to first user array", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"original"}]},{"role":"user","content":"later"}],"tools":[{"type":"image_generation","size":"wide"}]}`, "input.0.content.1.text", "Preferred image size: wide.", 2},
		{"skip unusable user", `{"input":[{"role":"user","content":false},{"role":"user","content":"later"}],"tools":[{"type":"image_generation","size":"wide"}]}`, "input.1.content", "later\n\nPreferred image size: wide.", 2},
		{"fallback other role", `{"input":[{"role":"developer","content":"policy"},{"role":"user","content":null}],"tools":[{"type":"image_generation","size":"wide"}]}`, "input.0.content", "policy\n\nPreferred image size: wide.", 2},
		{"append user", `{"input":[null,17],"tools":[{"type":"image_generation","size":"wide"}]}`, "input.2.content.0.text", "Preferred image size: wide.", 3},
		{"missing input", `{"tools":[{"type":"image_generation","size":"wide"}]}`, "input.0.content.0.text", "Preferred image size: wide.", 1},
		{"object input", `{"input":{"preserve":1},"tools":[{"type":"image_generation","size":"wide"}]}`, "input.0.content.0.text", "Preferred image size: wide.", 1},
		{"empty first size", `{"input":"draw","tools":[{"type":"image_generation","size":" "},{"type":"image_generation","size":"tall"}]}`, "input", "draw\n\nPreferred image size: tall.", -1},
		{"first wins", `{"input":"draw","tools":[{"type":"image_generation","size":"wide"},{"type":"image_generation","size":"tall"}]}`, "input", "draw\n\nPreferred image size: wide.", -1},
		{"numeric zero", `{"input":"","tools":[{"type":"image_generation","size":0}]}`, "input", "Preferred image size: 0.", -1},
		{"boolean", `{"input":"","tools":[{"type":"image_generation","size":false}]}`, "input", "Preferred image size: false.", -1},
		{"object size", `{"input":"","tools":[{"type":"image_generation","size":{"x":1}}]}`, "input", `Preferred image size: {"x":1}.`, -1},
		{"existing other hint", `{"input":"Preferred image size: old.\nkeep","tools":[{"type":"image_generation","size":"new"}]}`, "input", "Preferred image size: old.\nkeep", -1},
		{"trim tool type", `{"input":"","tools":[{"type":" image_generation ","size":"wide"}]}`, "input", "Preferred image size: wide.", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(tc.body)
			changed, errApply := ApplyCodexReferenceImageSizeDoc(doc)
			if errApply != nil || !changed {
				t.Fatalf("apply: changed=%v error=%v", changed, errApply)
			}
			if got := doc.Get(tc.path); got.Type != ojson.String || got.String() != tc.want {
				t.Fatalf("%s=%s, want %q", tc.path, got.Raw, tc.want)
			}
			if tc.count >= 0 && len(doc.Get("input").Array()) != tc.count {
				t.Fatalf("input count=%d, want %d", len(doc.Get("input").Array()), tc.count)
			}
			for _, tool := range doc.Get("tools").Array() {
				if tool.Get("size").Exists() {
					t.Fatal("target tool still has size")
				}
			}
			first := doc.String()
			if secondChanged, errSecond := ApplyCodexReferenceImageSizeDoc(doc); errSecond != nil || secondChanged || doc.String() != first {
				t.Fatalf("repeat changed size result: changed=%v err=%v", secondChanged, errSecond)
			}
		})
	}
}

func TestCodexReferenceImageSizeScopeAndPreservation(t *testing.T) {
	for _, body := range []string{`{}`, ` { "tools":null, "opaque":9007199254740993 } `, `{"tools":[{"type":"function","size":"keep"}]}`, `{"input":[{"type":"additional_tools","tools":[{"type":"image_generation","size":"keep"}]}]}`} {
		doc := ojson.NewDocString(body)
		if changed, errApply := ApplyCodexReferenceImageSizeDoc(doc); errApply != nil || changed || doc.String() != body {
			t.Fatalf("non-target changed: changed=%v err=%v body=%s", changed, errApply, doc.String())
		}
	}
	doc := ojson.NewDocString(`{"instructions":"original","input":"x","opaque":900719925474099312345,"tools":[{"type":"image_generation","size":null,"complexity":"high","opaque":1.00},{"type":"function","size":"keep"}]}`)
	if changed, errApply := ApplyCodexReferenceImageSizeDoc(doc); errApply != nil || !changed {
		t.Fatalf("null size: changed=%v err=%v", changed, errApply)
	}
	for path, want := range map[string]string{"instructions": `"original"`, "input": `"x"`, "opaque": "900719925474099312345", "tools.0.opaque": "1.00", "tools.0.complexity": `"high"`, "tools.1.size": `"keep"`} {
		if got := doc.Get(path).Raw; got != want {
			t.Errorf("%s=%s, want %s", path, got, want)
		}
	}
	if changed, errApply := ApplyCodexReferenceImageSizeDoc(nil); changed || errApply != nil {
		t.Fatalf("nil: changed=%v err=%v", changed, errApply)
	}
}

func TestCodexReferenceImageHistoryStoreAndIDs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store string
		strip bool
	}{
		{"absent", "", false}, {"true", "true", false}, {"false", "false", true},
		{"null", "null", true}, {"zero", "0", true}, {"one", "1", false},
		{"string true", `"true"`, false}, {"empty", `""`, true}, {"object", `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := ""
			if tc.store != "" {
				prefix = `"store":` + tc.store + ","
			}
			doc := ojson.NewDocString(`{` + prefix + `"opaque":900719925474099312345,"input":[{"type":"message","id":"msg_original","role":"assistant","content":"keep","n":1.00},{"type":"function_call","id":"fc_original","name":"lookup","call_id":"call_original","arguments":"{}"},{"type":"reasoning","id":"rs_original","encrypted_content":"gAAAAfixture"}]}`)
			changed, errApply := StripCodexReferenceImageHistoryDoc(doc)
			if errApply != nil || changed != tc.strip {
				t.Fatalf("changed=%v want=%v err=%v", changed, tc.strip, errApply)
			}
			for i := 0; i < 3; i++ {
				if doc.Get(fmt.Sprintf("input.%d.id", i)).Exists() == tc.strip {
					t.Errorf("id presence mismatch at %d", i)
				}
			}
			for path, want := range map[string]string{"opaque": "900719925474099312345", "input.0.n": "1.00", "input.1.call_id": `"call_original"`, "input.1.arguments": `"{}"`, "input.2.encrypted_content": `"gAAAAfixture"`} {
				if got := doc.Get(path).Raw; got != want {
					t.Errorf("%s=%s want=%s", path, got, want)
				}
			}
		})
	}
	doc := ojson.NewDocString(`{"store":false,"input":[{"type":"message","id":"reference","role":"assistant","status":"done"},{"type":"image_generation_call","id":"image_shell"},{"type":"message","id":"","role":"user"},{"type":"message","id":null},{"type":"message","id":12,"content":"keep"},{"type":"message","id":"opaque","extension":false}]}`)
	if _, errApply := StripCodexReferenceImageHistoryDoc(doc); errApply != nil {
		t.Fatal(errApply)
	}
	if len(doc.Get("input").Array()) != 4 || doc.Get("input.0.id").Raw != `""` || doc.Get("input.1.id").Raw != "null" || doc.Get("input.2.id").Exists() || doc.Get("input.3.extension").Raw != "false" {
		t.Fatalf("reference shells or opaque values: %s", doc.String())
	}
	// The reference fast path does not inspect an image shell without any marker.
	bareShell := `{"store":false,"input":[{"type":"image_generation_call"}]}`
	untouched := ojson.NewDocString(bareShell)
	if changed, errApply := StripCodexReferenceImageHistoryDoc(untouched); errApply != nil || changed || untouched.String() != bareShell {
		t.Fatalf("bare fast-path shell changed: %v %v", changed, errApply)
	}
}

func TestCodexReferenceImageHistoryTextAndTraversal(t *testing.T) {
	a := "data:image/png;base64," + strings.Repeat("A", 256)
	b := "data:image/webp;base64," + strings.Repeat("B", 256)
	doc := ojson.NewDocString(`{"store":false,"input":[{"type":"message","id":"old","role":"assistant","content":""},{"role":"user","content":"next","number":900719925474099312345}]}`)
	if errSet := doc.Set("input.0.content", "bare "+a+" and ![ B ]("+b+")"); errSet != nil {
		t.Fatal(errSet)
	}
	if changed, errApply := StripCodexReferenceImageHistoryDoc(doc); errApply != nil || !changed {
		t.Fatalf("text rewrite: %v %v", changed, errApply)
	}
	// Markdown is processed before bare URLs, regardless of textual position.
	if got := doc.Get("input.0.content").String(); got != "bare ![generated image](cliproxy-image:2) and ![B](cliproxy-image:1)" {
		t.Fatalf("text=%q", got)
	}
	if got := doc.Get("input.1.content.1.image_url").String(); got != a {
		t.Fatalf("last processed image mismatch: len=%d", len(got))
	}
	if doc.Get("input.1.content.0.text").String() != "next" || doc.Get("input.1.number").Raw != "900719925474099312345" {
		t.Fatal("user text or large number changed")
	}
	first := doc.String()
	if changed, errAgain := StripCodexReferenceImageHistoryDoc(doc); errAgain != nil || changed || doc.String() != first {
		t.Fatalf("history not idempotent: %v %v", changed, errAgain)
	}
	stringDoc := ojson.NewDocString(`{"input":""}`)
	if errSet := stringDoc.Set("input", "![x]("+a+")"); errSet != nil {
		t.Fatal(errSet)
	}
	if _, errApply := StripCodexReferenceImageHistoryDoc(stringDoc); errApply != nil || stringDoc.Get("input").String() != "![x](cliproxy-image:1)" || stringDoc.Get("input").IsArray() {
		t.Fatalf("string input must not reattach pixels: %v", errApply)
	}
}

func TestCodexReferenceImageHistoryThresholdsAndAttachment(t *testing.T) {
	for _, length := range []int{255, 256, 8 << 20, (8 << 20) + 1} {
		t.Run(fmt.Sprint(length), func(t *testing.T) {
			pixels := strings.Repeat("A", length)
			doc := ojson.NewDocString(`{"store":false,"input":[{"type":"image_generation_call","id":"old","output_format":" JPG ","result":""},{"role":"user","content":"next"}]}`)
			if errSet := doc.Set("input.0.result", pixels); errSet != nil {
				t.Fatal(errSet)
			}
			if _, errApply := StripCodexReferenceImageHistoryDoc(doc); errApply != nil {
				t.Fatal(errApply)
			}
			if length < 256 {
				if doc.Get("input.0.result").String() != pixels || doc.Get("input.0.id").Exists() || len(doc.Get("input").Array()) != 2 {
					t.Fatal("short result should remain inline without its id")
				}
				return
			}
			if len(doc.Get("input").Array()) != 1 {
				t.Fatal("result-only image history shell was not removed")
			}
			if length <= 8<<20 {
				if got := doc.Get("input.0.content.1.image_url").String(); got != "data:image/jpeg;base64,"+pixels {
					t.Fatalf("reattachment mismatch len=%d", len(got))
				}
			} else if doc.Get("input.0.content").String() != "next" {
				t.Fatal("oversized result must not be reattached")
			}
		})
	}
	url := "data:image/png;base64," + strings.Repeat("A", 256)
	for _, tc := range []struct {
		name string
		body string
		path string
		want string
	}{
		{"existing upload", `{"input":[{"role":"assistant","content":""},{"role":"user","content":[{"type":"input_image","image_url":"user-original"}]}]}`, "input.1.content.0.image_url", "user-original"},
		{"no user", `{"input":[{"role":"assistant","content":""}]}`, "input.0.content", "![x](cliproxy-image:1)"},
		{"null user content", `{"input":[{"role":"assistant","content":""},{"role":"user","content":null}]}`, "input.1.content.0.image_url", url},
		{"latest user only", `{"input":[{"role":"assistant","content":""},{"role":"user","content":"old"},{"role":"user","content":[]}]}`, "input.2.content.0.image_url", url},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(tc.body)
			if errSet := doc.Set("input.0.content", "![x]("+url+")"); errSet != nil {
				t.Fatal(errSet)
			}
			if _, errApply := StripCodexReferenceImageHistoryDoc(doc); errApply != nil {
				t.Fatal(errApply)
			}
			if got := doc.Get(tc.path).String(); got != tc.want {
				t.Fatalf("%s=%q want=%q", tc.path, got, tc.want)
			}
			first := doc.String()
			if changed, errAgain := StripCodexReferenceImageHistoryDoc(doc); errAgain != nil || changed || first != doc.String() {
				t.Fatalf("repeat changed result: %v %v", changed, errAgain)
			}
		})
	}
}

func TestCodexReferenceImageHistoryUntargetedContentAndFinalRules(t *testing.T) {
	url := "data:image/png;base64," + strings.Repeat("A", 256)
	doc := ojson.NewDocString(`{"store":true,"opaque":900719925474099312345,"input":[{"role":"assistant","content":[{"type":"output_text","text":""},{"type":"other","text":""},{"type":"input_image","image_url":""}]},{"role":"user","content":[{"type":"input_image","image_url":"original"}]}]}`)
	for _, path := range []string{"input.0.content.0.text", "input.0.content.1.text", "input.0.content.2.image_url"} {
		if errSet := doc.Set(path, url); errSet != nil {
			t.Fatal(errSet)
		}
	}
	if _, errApply := StripCodexReferenceImageHistoryDoc(doc); errApply != nil {
		t.Fatal(errApply)
	}
	if doc.Get("input.0.content.0.text").String() != "![generated image](cliproxy-image:1)" || doc.Get("input.0.content.1.text").String() != url || doc.Get("input.0.content.2.image_url").String() != url || doc.Get("opaque").Raw != "900719925474099312345" {
		t.Fatal("untargeted content or large number changed")
	}
	// The caller's final rules run after both helpers. No subsequent helper is
	// permitted to restore their removed image, hint, or input fields.
	if errSet := doc.SetRaw("tools", `[{"type":"image_generation","size":"wide"}]`); errSet != nil {
		t.Fatal(errSet)
	}
	if _, errApply := ApplyCodexReferenceImageSizeDoc(doc); errApply != nil {
		t.Fatal(errApply)
	}
	if errDelete := doc.Delete("input"); errDelete != nil {
		t.Fatal(errDelete)
	}
	if errSet := doc.Set("tools.0.size", "operator-final"); errSet != nil {
		t.Fatal(errSet)
	}
	final := ojson.NewDoc(doc.Bytes())
	if final.Get("input").Exists() || final.Get("tools.0.size").String() != "operator-final" {
		t.Fatal("final user result changed at serialization")
	}
	if changed, errApply := StripCodexReferenceImageHistoryDoc(nil); changed || errApply != nil {
		t.Fatalf("nil: changed=%v err=%v", changed, errApply)
	}
	for _, body := range []string{` { "input":[], "n":1.00 } `, `{"input":{"id":"keep"},"store":false}`, `{"input":"data:image/png;base64,short"}`} {
		plain := ojson.NewDocString(body)
		if changed, errApply := StripCodexReferenceImageHistoryDoc(plain); errApply != nil || changed || plain.String() != body {
			t.Fatalf("no-op mutated bytes: %v %v", changed, errApply)
		}
	}
}

func TestCodexReference070ToolOutputNeverReattaches(t *testing.T) {
	pixels := "data:image/png;base64," + strings.Repeat("A", 256)
	for _, kind := range []string{"function_call_output", "custom_tool_call_output"} {
		for _, array := range []bool{false, true} {
			doc := ojson.NewDocString(`{"input":[{"role":"user","content":"keep"},{"type":"` + kind + `","call_id":"owned","output":""}]}`)
			if array {
				_ = doc.SetRaw("input.1.output", `[{"type":"text","text":""},{"type":"input_image","image_url":"structured"}]`)
				_ = doc.Set("input.1.output.0.text", pixels)
			} else {
				_ = doc.Set("input.1.output", pixels)
			}
			changed, err := StripCodexReferenceImageHistoryDoc(doc)
			if err != nil || !changed {
				t.Fatalf("rewrite: %v %v", changed, err)
			}
			if doc.Get("input.0.content").String() != "keep" || doc.Get("input.1.call_id").String() != "owned" {
				t.Fatal("tool ownership or user changed")
			}
			path := "input.1.output"
			if array {
				path += ".0.text"
				if doc.Get("input.1.output.1.image_url").String() != "structured" {
					t.Fatal("structured image lost")
				}
			}
			if doc.Get(path).String() != "![generated image](cliproxy-image:1)" {
				t.Fatalf("pixels retained: %s", doc.String())
			}
		}
	}
}

func TestCodexReference070ChatHistory(t *testing.T) {
	pixels := "data:image/png;base64," + strings.Repeat("A", 256)
	for _, role := range []string{"assistant", "tool"} {
		for _, upload := range []bool{false, true} {
			doc := ojson.NewDocString(`{"messages":[{"role":"` + role + `","content":"","tool_call_id":"owned"},{"role":"user","content":"edit"}],"opaque":9007199254740993}`)
			_ = doc.Set("messages.0.content", pixels)
			if upload {
				_ = doc.SetRaw("messages.1.content", `[{"type":"image_url","image_url":{"url":"user-upload"}}]`)
			}
			changed, err := StripCodexReferenceChatImageHistoryDoc(doc)
			if err != nil || !changed {
				t.Fatalf("rewrite: %v %v", changed, err)
			}
			if doc.Get("messages.0.content").String() != "![generated image](cliproxy-image:1)" || doc.Get("messages.0.tool_call_id").String() != "owned" || doc.Get("opaque").Raw != "9007199254740993" {
				t.Fatal(doc.String())
			}
			if upload {
				if doc.Get("messages.1.content.0.image_url.url").String() != "user-upload" {
					t.Fatal("upload replaced")
				}
			} else if role == "tool" {
				if doc.Get("messages.1.content").String() != "edit" {
					t.Fatal("tool pixels attached")
				}
			} else if doc.Get("messages.1.content.1.image_url.url").String() != pixels {
				t.Fatal("history image not attached")
			}
			before := doc.String()
			changed, err = StripCodexReferenceChatImageHistoryDoc(doc)
			if err != nil || changed || before != doc.String() {
				t.Fatal("not idempotent")
			}
		}
	}
}

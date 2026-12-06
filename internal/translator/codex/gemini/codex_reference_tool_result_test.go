package gemini

import (
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
)

func TestReferenceGeminiToolResultVectors(t *testing.T) {
	for _, tc := range []struct{ name, response, want string }{
		{"absent response", `{}`, ``},
		{"empty response", `{"response":{}}`, `"{}"`},
		{"null response", `{"response":null}`, `"null"`},
		{"null result", `{"response":{"result":null}}`, `"null"`},
		{"empty result string", `{"response":{"result":""}}`, `""`},
		{"empty result object", `{"response":{"result":{}}}`, `"{}"`},
		{"numeric result", `{"response":{"result":0}}`, `"0"`},
		{"boolean result", `{"response":{"result":false}}`, `"false"`},
		{"result string", `{"response":{"result":"ok"}}`, `"ok"`},
		{"content string", `{"response":{"content":"ok"}}`, `"ok"`},
		{"raw object", `{"response":{"result":{"status":1}}}`, `"{\"status\":1}"`},
		{"response fallback", `{"response":{"status":1}}`, `"{\"status\":1}"`},
		{"text list", `{"response":{"result":[{"type":"text","text":"a"},"b",{"type":"output_text","text":"c"}]}}`, `"a\nb\nc"`},
		{"empty result list", `{"response":{"result":[]}}`, ``},
		{"empty recognized list", `{"response":{"result":[{"type":"text","text":""}]}}`, `""`},
		{"plain data list", `{"response":{"result":[{"answer":42},false]}}`, `"[{\"answer\":42},false]"`},
		{"chat image", `{"response":{"content":[{"type":"text","text":"screen"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGVsbG8=","detail":"low"}}]}}`, `[{"type":"input_text","text":"screen"},{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8=","detail":"low"}]`},
		{"responses image", `{"response":{"result":{"type":"input_image","image_url":{"url":"https://example.test/image.png"},"detail":"high"}}}`, `[{"type":"input_image","image_url":"https://example.test/image.png","detail":"high"}]`},
		{"claude base64", `{"response":{"result":{"type":"image","source":{"type":"base64","data":"aGVsbG8="}}}}`, `[{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8="}]`},
		{"claude url", `{"response":{"result":{"type":"image","source":{"type":"url","url":"https://example.test/image.png"}}}}`, `[{"type":"input_image","image_url":"https://example.test/image.png"}]`},
		{"inline missing mime", `{"response":{"result":{"inlineData":{"data":"aGVsbG8="}}}}`, `[{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8="}]`},
		{"inline snake mime", `{"response":{"result":{"inline_data":{"mime_type":"image/jpeg","data":"aGVsbG8="}}}}`, `[{"type":"input_image","image_url":"data:image/jpeg;base64,aGVsbG8="}]`},
		{"file missing mime", `{"response":{"content":{"file_data":{"file_uri":"https://example.test/image.png"}}}}`, `[{"type":"input_image","image_url":"https://example.test/image.png"}]`},
		{"file URL spelling", `{"response":{"content":{"fileData":{"fileUri":" https://example.test/image.png "}}}}`, `[{"type":"input_image","image_url":" https://example.test/image.png "}]`},
		{"Claude URL spelling", `{"response":{"content":{"type":"image","source":{"type":"url","url":" https://example.test/image.png "}}}}`, `[{"type":"input_image","image_url":" https://example.test/image.png "}]`},
		{"OpenAI URL trim", `{"response":{"content":{"type":"input_image","image_url":" https://example.test/image.png "}}}`, `[{"type":"input_image","image_url":"https://example.test/image.png"}]`},
		{"missing data mime", `{"response":{"result":[{"type":"input_image","image_url":" data:;base64,aGVsbG8= "}]}}`, `[{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8="}]`},
		{"invalid data URL", `{"response":{"result":[{"type":"image_url","image_url":{"url":"data:image/png,aGVsbG8="}}]}}`, `""`},
		{"image file id only", `{"response":{"result":[{"type":"input_image","file_id":"file_1"}]}}`, `""`},
		{"mixed unknown and image", `{"response":{"result":[{"other":7},{"type":"input_image","image_url":"https://example.test/image.png"}]}}`, `[{"type":"input_text","text":"{\"other\":7}"},{"type":"input_image","image_url":"https://example.test/image.png"}]`},
		{"result and sibling error", `{"response":{"result":"partial","error":"failed"}}`, `"{\"result\":\"partial\",\"error\":\"failed\"}"`},
		{"image and sibling error", `{"response":{"result":[{"type":"input_image","image_url":"https://example.test/image.png"}],"error":"failed","error.code":5}}`, `[{"type":"input_image","image_url":"https://example.test/image.png"},{"type":"input_text","text":"{\"error\":\"failed\",\"error.code\":5}"}]`},
		{"extra image parts", `{"response":{"result":"ok"},"parts":[{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}]}`, `[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8="}]`},
		{"result has priority", `{"response":{"result":[{"type":"input_image","image_url":"https://example.test/one.png"}],"content":"extra"}}`, `[{"type":"input_image","image_url":"https://example.test/one.png"},{"type":"input_text","text":"{\"content\":\"extra\"}"}]`},
		{"PDF remains a file", `{"response":{"result":[{"inlineData":{"mimeType":"application/pdf","data":"JVBERi0="}}]}}`, `[{"type":"input_file","file_data":"data:application/pdf;base64,JVBERi0=","filename":"document.pdf"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := ojson.NewDocString(`{}`)
			audio := setCodexReferenceFunctionCallOutputFromGemini(doc, ojson.Parse(tc.response))
			got := doc.Get("output")
			if len(audio) != 0 || got.Exists() != (tc.want != "") {
				t.Fatalf("presence or output carrier mismatch: output=%s audio=%q", doc.String(), audio)
			}
			if tc.want == "" {
				return
			}
			var observed, expected any
			if err := json.Unmarshal([]byte(got.Raw), &observed); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(observed, expected) {
				t.Fatalf("output=%s, want=%s", got.Raw, tc.want)
			}
		})
	}
}

func TestReferenceGeminiToolResultsScopeAndAudio(t *testing.T) {
	const raw = `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"call_one","name":"capture","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"call_one","name":"capture","response":{"content":[{"type":"text","text":"screen"},{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8="}]},"parts":[{"inlineData":{"mimeType":"audio/wav","data":"UklGRg=="}}]}}]}]}`
	for _, enabled := range []bool{false, true} {
		ctx := t.Context()
		if enabled {
			ctx = translatorcommon.WithCodexRequestPath(ctx, translatorcommon.CodexReferenceHTTP)
		}
		body, err := ConvertGeminiRequestToCodexContext(ctx, "gpt-5.4", []byte(raw), false)
		if err != nil {
			t.Fatal(err)
		}
		items := ojson.GetBytes(body, "input").Array()
		if len(items) != 3 || items[0].Get("call_id").String() != "call_one" || items[1].Get("call_id").String() != "call_one" || items[2].Get("role").String() != "user" {
			t.Fatalf("tool pairing/audio relay changed: %s", body)
		}
		if enabled {
			if !items[1].Get("output").IsArray() || items[1].Get("output.1.type").String() != "input_image" || items[1].Get("output.0.text").String() != "screen" {
				t.Fatalf("device image result was stringified: %s", body)
			}
		} else if got := items[1].Get("output"); got.Type != ojson.String || !strings.Contains(got.String(), `"content"`) || !strings.Contains(got.String(), "aGVsbG8=") {
			t.Fatalf("off must retain baseline tool result rendering: %s", body)
		}
		if !strings.Contains(items[2].Raw, `"type":"input_audio"`) || !strings.Contains(items[2].Raw, "UklGRg==") || strings.Contains(items[1].Raw, "input_audio") {
			t.Fatalf("audio must stay outside function_call_output: %s", body)
		}
	}
}

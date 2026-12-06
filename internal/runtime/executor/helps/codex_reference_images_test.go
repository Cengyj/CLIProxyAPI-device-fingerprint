package helps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexReferenceImagesPublicRequestVector(t *testing.T) {
	raw := []byte(`{"model":"gpt-image-2.5-flare","prompt":"  draw a blue circle  ","n":2,"size":"512X1024","quality":" HIGH ","background":" transparent ","output_format":" JPEG ","output_compression":75,"partial_images":2,"moderation":" low ","style":" vivid ","input_fidelity":"high","response_format":"b64_json","client_metadata":{"session_id":"must-not-copy"},"prompt_cache_key":"must-not-copy","unknown":"must-not-copy"}`)
	want := ojson.Parse(`{"instructions":"","stream":true,"reasoning":{"summary":"auto"},"parallel_tool_calls":true,"include":["reasoning.encrypted_content"],"model":"","store":false,"tool_choice":{"type":"image_generation"},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"draw a blue circle\n\nPreferred image size: 512x1024."}]}],"tools":[{"type":"image_generation","action":"generate","model":"gpt-image-2.5-flare","quality":"high","background":"transparent","output_format":"jpeg","moderation":"low","style":"vivid","output_compression":75,"partial_images":2}]}`)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			doc, count, format, prefix, err := PrepareCodexReferenceImageDoc(raw, "application/json", "gpt-image-2", stream)
			if err != nil {
				t.Fatal(err)
			}
			if count != 2 || format != "b64_json" || prefix != "image_generation" {
				t.Fatalf("count=%d format=%q prefix=%q", count, format, prefix)
			}
			if got := ojson.ParseBytes(doc.Bytes()); !reflect.DeepEqual(got.Value(), want.Value()) {
				t.Fatalf("request differs from independent reference vector:\n%s", doc.Bytes())
			}
			if !bytes.Contains(raw, []byte(`"n":2`)) || !bytes.Contains(raw, []byte(`"size":"512X1024"`)) {
				t.Fatal("original input was mutated")
			}
		})
	}
}

func TestCodexReferenceImagesSourcesAndDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, body, route, model, prompt, format, action string
		count                                            int
	}{
		{"defaults", `{"prompt":"x"}`, "", "gpt-image-2", "x", "b64_json", "generate", 1},
		{"route fallback", `{"prompt":"x"}`, "gpt-image-2.6", "gpt-image-2.6", "x", "b64_json", "generate", 1},
		{"raw model first", `{"prompt":"x","model":"gpt-image-1.5"}`, "other", "gpt-image-1.5", "x", "b64_json", "generate", 1},
		{"future model family", `{"prompt":"x","model":"GPT-Image-future"}`, "", "GPT-Image-future", "x", "b64_json", "generate", 1},
		{"main route prefix", `{"prompt":"x","model":"tenant/gpt-image-2"}`, "", "tenant/gpt-image-2", "x", "b64_json", "generate", 1},
		{"resolved image alias", `{"prompt":"x","model":"operator-alias"}`, "gpt-image-2", "operator-alias", "x", "b64_json", "generate", 1},
		{"data URL extension", `{"prompt":"x","response_format":" URL ","stream":true}`, "", "gpt-image-2", "x", "url", "generate", 1},
		{"preexisting size hint", `{"prompt":"x\nPreferred image size: 7x9.","size":"2x3"}`, "", "gpt-image-2", "x\nPreferred image size: 7x9.", "b64_json", "generate", 1},
		{"number conversion", `{"prompt":"x","n":1.9}`, "", "gpt-image-2", "x", "b64_json", "generate", 1},
		{"max count", `{"prompt":"x","n":4}`, "", "gpt-image-2", "x", "b64_json", "generate", 4},
		{"edit by actual input", `{"prompt":"x","images":[{"image_url":" https://example.test/image.png "}]}`, "", "gpt-image-2", "x", "b64_json", "edit", 1},
		{"empty image list", `{"prompt":"x","images":[]}`, "", "gpt-image-2", "x", "b64_json", "generate", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, count, format, prefix, err := PrepareCodexReferenceImageDoc([]byte(tc.body), "application/json", tc.route, false)
			if err != nil {
				t.Fatal(err)
			}
			if count != tc.count || format != tc.format || doc.Get("tools.0.model").String() != tc.model || doc.Get("tools.0.action").String() != tc.action || doc.Get("input.0.content.0.text").String() != tc.prompt {
				t.Fatalf("count=%d format=%q body=%s", count, format, doc.Bytes())
			}
			wantPrefix := "image_generation"
			if tc.action == "edit" {
				wantPrefix = "image_edit"
			}
			if prefix != wantPrefix {
				t.Fatalf("prefix=%q want=%q", prefix, wantPrefix)
			}
			for _, path := range []string{"reasoning.effort", "n", "tools.0.size", "client_metadata", "prompt_cache_key", "tools.0.input_fidelity"} {
				if doc.Get(path).Exists() {
					t.Errorf("unexpected field %s", path)
				}
			}
		})
	}
}

func TestCodexReferenceImagesJSONMedia(t *testing.T) {
	raw := []byte(`{"prompt":"edit","images":[{"image_url":"https://example.test/first.png"}],"image_files":[{"data_base64":"AAEC","content_type":"image/png"},{"data_base64":"AwQ="}],"mask":{"image_url":"https://example.test/ignored-mask.png"},"mask_file":{"data_base64":"BQ==","content_type":"image/png"}}`)
	doc, _, _, prefix, err := PrepareCodexReferenceImageDoc(raw, "application/json", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if prefix != "image_edit" || doc.Get("input.0.content.#").Int() != 4 {
		t.Fatalf("input count/prefix: %q %s", prefix, doc.Bytes())
	}
	want := []string{"https://example.test/first.png", "data:image/png;base64,AAEC", "data:application/octet-stream;base64,AwQ="}
	for index, imageURL := range want {
		if got := doc.Get(fmt.Sprintf("input.0.content.%d.image_url", index+1)).String(); got != imageURL {
			t.Errorf("image %d=%q want=%q", index, got, imageURL)
		}
	}
	if got := doc.Get("tools.0.input_image_mask.image_url").String(); got != "data:image/png;base64,BQ==" {
		t.Errorf("mask=%q", got)
	}
}

func TestCodexReferenceImagesRejectedInputs(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"invalid JSON", `{`, "invalid"},
		{"array", `[]`, "invalid"},
		{"missing prompt", `{}`, "prompt"},
		{"non-image model", `{"prompt":"x","model":"custom-image"}`, "not supported"},
		{"empty prompt", `{"prompt":" "}`, "prompt"},
		{"n string", `{"prompt":"x","n":"2"}`, "n must be a number"},
		{"n null", `{"prompt":"x","n":null}`, "n must be a number"},
		{"n zero", `{"prompt":"x","n":0}`, "between 1 and 4"},
		{"n five", `{"prompt":"x","n":5}`, "between 1 and 4"},
		{"stream type", `{"prompt":"x","stream":1}`, "boolean"},
		{"format", `{"prompt":"x","response_format":"binary"}`, "response_format"},
		{"size auto", `{"prompt":"x","size":"auto"}`, "WIDTHxHEIGHT"},
		{"size zero", `{"prompt":"x","size":"0x1"}`, "WIDTHxHEIGHT"},
		{"size leading zero", `{"prompt":"x","size":"01x1"}`, "WIDTHxHEIGHT"},
		{"size extra separator", `{"prompt":"x","size":"1x2x3"}`, "WIDTHxHEIGHT"},
		{"quality", `{"prompt":"x","quality":"ultra"}`, "quality"},
		{"numeric type", `{"prompt":"x","output_compression":"7"}`, "number"},
		{"partial null", `{"prompt":"x","partial_images":null}`, "number"},
		{"images object", `{"prompt":"x","images":{}}`, "array"},
		{"uploads object", `{"prompt":"x","image_files":{}}`, "array"},
		{"empty upload", `{"prompt":"x","image_files":[{"data_base64":""}]}`, "base64"},
		{"invalid upload", `{"prompt":"x","image_files":[{"data_base64":"%"}]}`, "base64"},
		{"mask without image", `{"prompt":"x","mask":{"image_url":"https://example.test/mask"}}`, "image input"},
		{"null mask upload", `{"prompt":"x","mask_file":null}`, "base64"},
		{"duplicate input", `{"prompt":"x","n":1,"n":2}`, "duplicate"},
		{"unrouted file ID", `{"prompt":"x","images":[{"file_id":"file-source"}]}`, "direct Images"},
		{"unrouted mask ID", `{"prompt":"x","images":[{"image_url":"https://example.test/a"}],"mask":{"file_id":"file-mask"}}`, "direct Images"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, _, _, _, err := PrepareCodexReferenceImageDoc([]byte(tc.raw), "application/json", "", false)
			if err == nil || !strings.Contains(err.Error(), tc.want) || doc != nil {
				t.Fatalf("doc=%v err=%v want error containing %q", doc, err, tc.want)
			}
		})
	}
}

func TestCodexReferenceImagesDirectFileIDBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      bool
	}{
		{"image file ID", `{"images":[{"file_id":"file-source"}]}`, true},
		{"mask file ID", `{"mask":{"file_id":"file-mask"}}`, true},
		{"mixed URL and file ID", `{"images":[{"image_url":"https://example.test/a"},{"file_id":"file-source"}]}`, true},
		{"URL", `{"images":[{"image_url":"https://example.test/a"}]}`, false},
		{"empty file ID", `{"images":[{"file_id":" "}],"mask":{"file_id":null}}`, false},
		{"unrelated metadata", `{"unknown":{"file_id":"file-source"},"image_files":[{"file_name":"file_id","data_base64":"AA=="}]}`, false},
		{"invalid JSON", `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CodexImageRequiresDirectFileIDs([]byte(tc.raw), "application/json"); got != tc.want {
				t.Fatalf("direct=%t want=%t", got, tc.want)
			}
		})
	}
	for _, key := range []string{"mask[file_id]", "mask.file_id", "images.0.file_id"} {
		t.Run(key, func(t *testing.T) {
			var buffer bytes.Buffer
			writer := multipart.NewWriter(&buffer)
			if errWrite := writer.WriteField("prompt", "edit"); errWrite != nil {
				t.Fatal(errWrite)
			}
			if errWrite := writer.WriteField(key, "file-source"); errWrite != nil {
				t.Fatal(errWrite)
			}
			if errClose := writer.Close(); errClose != nil {
				t.Fatal(errClose)
			}
			if !CodexImageRequiresDirectFileIDs(buffer.Bytes(), writer.FormDataContentType()) {
				t.Fatal("file ID field did not select direct endpoint")
			}
			if _, _, _, _, err := PrepareCodexReferenceImageDoc(buffer.Bytes(), writer.FormDataContentType(), "", false); err == nil || !strings.Contains(err.Error(), "direct Images") {
				t.Fatalf("unrouted file ID error=%v", err)
			}
		})
	}
	data, kind := codexReferenceImageMultipart(t, "1", 1)
	if CodexImageRequiresDirectFileIDs(data, kind) {
		t.Fatal("ordinary multipart upload selected direct endpoint")
	}
}

func codexReferenceImageMultipart(t *testing.T, count string, fileCount int) ([]byte, string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for _, field := range [][2]string{{"prompt", "edit"}, {"n", count}, {"size", "2x3"}, {"style", "natural"}, {"output_compression", "75"}, {"stream", "true"}} {
		if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	for index := 0; index < fileCount+1; index++ {
		key := "image[]"
		if index == fileCount {
			key = "mask"
		}
		header := textproto.MIMEHeader{"Content-Disposition": []string{fmt.Sprintf(`form-data; name=%q; filename="source.png"`, key)}, "Content-Type": []string{"image/png"}}
		part, errPart := writer.CreatePart(header)
		if errPart != nil {
			t.Fatal(errPart)
		}
		if _, errWrite := part.Write([]byte{byte(index)}); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	if errClose := writer.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	return buffer.Bytes(), writer.FormDataContentType()
}

func TestCodexReferenceImagesMultipart(t *testing.T) {
	raw, contentType := codexReferenceImageMultipart(t, "2", 2)
	doc, count, format, prefix, err := PrepareCodexReferenceImageDoc(raw, contentType, "gpt-image-2", true)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || format != "b64_json" || prefix != "image_edit" {
		t.Fatalf("count=%d format=%q prefix=%q", count, format, prefix)
	}
	for path, want := range map[string]string{
		"input.0.content.0.text":             "edit\n\nPreferred image size: 2x3.",
		"input.0.content.1.image_url":        "data:image/png;base64,AA==",
		"input.0.content.2.image_url":        "data:image/png;base64,AQ==",
		"tools.0.input_image_mask.image_url": "data:image/png;base64,Ag==",
		"tools.0.style":                      "natural",
	} {
		if got := doc.Get(path).String(); got != want {
			t.Errorf("%s=%q want=%q", path, got, want)
		}
	}
	if doc.Get("tools.0.output_compression").Int() != 75 || doc.Get("tools.0.size").Exists() {
		t.Fatalf("tool parameters: %s", doc.Bytes())
	}
	for _, tc := range []struct {
		name, n string
		files   int
	}{
		{"no image", "1", 0}, {"too many files", "1", 6}, {"invalid number", "x", 1}, {"too many results", "5", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, kind := codexReferenceImageMultipart(t, tc.n, tc.files)
			if _, _, _, _, err := PrepareCodexReferenceImageDoc(body, kind, "", false); err == nil {
				t.Fatal("expected invalid multipart rejection")
			}
		})
	}
}

func TestCodexReferenceImagesMultipartMaskURLs(t *testing.T) {
	for _, key := range []string{"mask[image_url]", "mask.image_url"} {
		t.Run(key, func(t *testing.T) {
			var buffer bytes.Buffer
			writer := multipart.NewWriter(&buffer)
			for _, field := range [][2]string{{"prompt", "edit"}, {key, "https://example.test/mask.png"}} {
				if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
					t.Fatal(errWrite)
				}
			}
			part, errPart := writer.CreateFormFile("image[]", "source.png")
			if errPart != nil {
				t.Fatal(errPart)
			}
			if _, errWrite := part.Write([]byte{0}); errWrite != nil {
				t.Fatal(errWrite)
			}
			if errClose := writer.Close(); errClose != nil {
				t.Fatal(errClose)
			}
			if CodexImageRequiresDirectFileIDs(buffer.Bytes(), writer.FormDataContentType()) {
				t.Fatal("URL mask selected direct endpoint")
			}
			doc, _, _, _, err := PrepareCodexReferenceImageDoc(buffer.Bytes(), writer.FormDataContentType(), "", false)
			if err != nil {
				t.Fatal(err)
			}
			if got := doc.Get("tools.0.input_image_mask.image_url").String(); got != "https://example.test/mask.png" {
				t.Fatalf("mask=%q", got)
			}
		})
	}
}

func TestCodexReferenceImagesBatchStopCannotBeContinued(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		status int
	}{
		{"upstream status", coreauth.NewRequestScopedError("upstream rejected", http.StatusServiceUnavailable), http.StatusServiceUnavailable},
		{"canceled", context.Canceled, http.StatusBadGateway},
		{"wrapped", fmt.Errorf("decode: %w", coreauth.NewRequestScopedError("upstream rejected", http.StatusUnauthorized)), http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := NewCodexImageBatchStop(tc.cause, 2)
			if !coreauth.IsRequestStopError(err) || !errors.Is(err, tc.cause) || !strings.Contains(err.Error(), "after 2 completed") {
				t.Fatalf("missing stop or cause: %v", err)
			}
			var scoped core.RequestScopedError
			var status core.StatusError
			if !errors.As(err, &scoped) || !scoped.IsRequestScoped() || !errors.As(err, &status) || status.StatusCode() != tc.status {
				t.Fatalf("missing request/status contracts: %v", err)
			}
			annotated := fmt.Errorf("attempt: %w", err)
			if !coreauth.IsRequestStopError(annotated) {
				t.Fatal("wrapping removed stop")
			}
		})
	}
	if NewCodexImageBatchStop(nil, 0) != nil {
		t.Fatal("nil error acquired a batch failure")
	}
}

func TestCodexReferenceImagesMergePreservesResultsAndUsage(t *testing.T) {
	payloads := [][]byte{
		[]byte(`{"created":10,"quality":"high","data":[{"b64_json":"AA==","revised_prompt":"first"}],"usage":{"input_tokens":9007199254740993,"output_tokens":2,"input_tokens_details":{"image_tokens":2,"text_tokens":1},"cost":0.1,"diagnostic":"kept","literal.key":3}}`),
		[]byte(`{"created":20,"data":[{"url":"data:image/png;base64,AQ==","extra":"keep"}],"usage":{"input_tokens":2,"output_tokens":3,"input_tokens_details":{"image_tokens":4,"cached_tokens":2},"cost":2e-1,"diagnostic":"later","literal.key":4}}`),
		[]byte(`{"created":30,"data":[{"b64_json":"Ag=="}],"usage":{"input_tokens":3,"output_tokens":4,"input_tokens_details":{"image_tokens":6},"cost":0.05}}`),
	}
	out, err := MergeCodexImageResponses(payloads)
	if err != nil {
		t.Fatal(err)
	}
	doc := ojson.NewDoc(out)
	for path, want := range map[string]string{
		"created": "10", "quality": "high", "data.#": "3", "data.0.revised_prompt": "first", "data.1.extra": "keep", "data.2.b64_json": "Ag==",
		"usage.input_tokens": "9007199254740998", "usage.output_tokens": "9", "usage.input_tokens_details.image_tokens": "12", "usage.input_tokens_details.text_tokens": "1", "usage.input_tokens_details.cached_tokens": "2", "usage.cost": "0.35", "usage.diagnostic": "kept", "usage.literal\\.key": "7",
	} {
		if got := doc.Get(path).String(); got != want {
			t.Errorf("%s=%q want=%q; body=%s", path, got, want, out)
		}
	}
	if !bytes.Contains(payloads[0], []byte(`"input_tokens":9007199254740993`)) {
		t.Fatal("response input was mutated")
	}
}

func TestCodexReferenceImagesMergeMissingUsageAndErrors(t *testing.T) {
	out, err := MergeCodexImageResponses([][]byte{[]byte(`{"data":[{"b64_json":"AA=="}],"created":1}`), []byte(`{"data":[{"b64_json":"AQ=="}],"usage":{"output_tokens":7,"nested":{"count":2}}}`)})
	if err != nil || ojson.GetBytesNoCopy(out, "usage.nested.count").Int() != 2 || ojson.GetBytesNoCopy(out, "usage.output_tokens").Int() != 7 {
		t.Fatalf("missing initial usage: %s err=%v", out, err)
	}
	for _, payloads := range [][][]byte{nil, {[]byte(`{`)}, {[]byte(`[]`)}, {[]byte(`{"data":null}`)}} {
		if _, err := MergeCodexImageResponses(payloads); err == nil {
			t.Fatal("expected invalid response error")
		}
	}
	for _, raw := range []string{"1e-999999999", "1e999999999", "1e9999999999999999999999999", strings.Repeat("9", 1025), "0." + strings.Repeat("0", 1024) + "1"} {
		payloads := [][]byte{[]byte(`{"data":[],"usage":{"tokens":1}}`), []byte(`{"data":[],"usage":{"tokens":` + raw + `}}`)}
		if _, err := MergeCodexImageResponses(payloads); err == nil || !strings.Contains(err.Error(), "precision") {
			t.Errorf("unbounded number %q error=%v", raw[:min(len(raw), 40)], err)
		}
	}
}

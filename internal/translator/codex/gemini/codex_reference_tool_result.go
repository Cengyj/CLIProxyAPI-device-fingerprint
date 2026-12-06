package gemini

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
)

// setCodexReferenceFunctionCallOutputFromGemini recognizes the reference's
// result/content carriers before rendering them. Keep the main project's
// sibling error data, file outputs and audio relay rather than losing them
// when a tool returns an image together with other content.
func setCodexReferenceFunctionCallOutputFromGemini(doc *ojson.Doc, response ojson.Result) [][]byte {
	container := response.Get("response")
	value := container
	carrier := ""
	for _, key := range []string{"result", "content"} {
		if candidate := container.Get(key); candidate.Exists() {
			value, carrier = candidate, key
			break
		}
	}
	var siblings *ojson.Doc
	if carrier != "" && container.IsObject() {
		container.ForEach(func(key, _ ojson.Result) bool {
			if key.String() == carrier {
				return true
			}
			siblings = ojson.NewDocString(container.Raw)
			_ = siblings.Delete(carrier)
			return false
		})
	}

	parts, raw := referenceGeminiToolResultParts(value)
	var extra [][]byte
	for _, part := range response.Get("parts").Array() {
		if output, known := referenceGeminiToolPart(part); known && len(output) > 0 {
			extra = append(extra, output)
		} else if part.IsObject() && len(part.Map()) == 1 && part.Get("text").Type == ojson.String && part.Get("text").String() != "" {
			extra = append(extra, referenceGeminiToolText(part.Get("text").String()))
		}
	}
	// Preserve the legacy complete JSON result for ordinary result+error
	// objects. For content with media, append only the sibling object so image
	// data is not duplicated into text while error/status fields still survive.
	if siblings != nil && !referenceGeminiHasMedia(parts) {
		parts, raw = nil, container
	}
	if raw.Exists() && (len(parts) > 0 || len(extra) > 0) {
		if text := referenceGeminiToolRawText(raw); text != "" {
			parts = append([][]byte{referenceGeminiToolText(text)}, parts...)
		}
		raw = ojson.Result{}
	}
	if siblings != nil && referenceGeminiHasMedia(parts) {
		parts = append(parts, referenceGeminiToolText(siblings.String()))
	}
	parts = append(parts, extra...)
	var output, audio [][]byte
	for _, part := range parts {
		if ojson.GetBytes(part, "type").String() == "input_audio" {
			audio = append(audio, part)
		} else {
			output = append(output, part)
		}
	}
	if referenceGeminiHasMedia(output) {
		_ = doc.SetRawBytes("output", translatorcommon.JoinRawArray(output))
	} else if len(output) > 0 {
		texts := make([]string, 0, len(output))
		for _, part := range output {
			if text := ojson.GetBytes(part, "text").String(); text != "" {
				texts = append(texts, text)
			}
		}
		_ = doc.Set("output", strings.Join(texts, "\n"))
	} else if raw.Exists() {
		_ = doc.Set("output", referenceGeminiToolRawText(raw))
	} else if len(audio) > 0 {
		_ = doc.Set("output", "[Tool returned audio content; the audio follows in the next user message.]")
	}
	return audio
}

func referenceGeminiToolResultParts(value ojson.Result) ([][]byte, ojson.Result) {
	if value.IsArray() {
		elements := value.Array()
		var parts [][]byte
		unknown := false
		for _, element := range elements {
			part, known := referenceGeminiToolPart(element)
			if !known {
				unknown = true
				part = referenceGeminiToolText(element.Raw)
			}
			if len(part) > 0 {
				parts = append(parts, part)
			}
		}
		if unknown && !referenceGeminiHasMedia(parts) {
			return nil, value
		}
		if len(parts) == 0 && len(elements) > 0 {
			return nil, ojson.Parse(`""`)
		}
		return parts, ojson.Result{}
	}
	if value.IsObject() {
		if part, known := referenceGeminiToolPart(value); known && len(part) > 0 {
			return [][]byte{part}, ojson.Result{}
		}
	}
	return nil, value
}

func referenceGeminiHasMedia(parts [][]byte) bool {
	for _, part := range parts {
		if ojson.GetBytes(part, "type").String() != "input_text" {
			return true
		}
	}
	return false
}

func referenceGeminiToolRawText(value ojson.Result) string {
	if value.Type == ojson.String {
		return value.String()
	}
	return value.Raw
}

func referenceGeminiToolText(text string) []byte {
	doc := ojson.NewDocString(`{"type":"input_text","text":""}`)
	_ = doc.Set("text", text)
	return doc.Bytes()
}

func referenceGeminiToolImage(rawURL, detail string) []byte {
	url := strings.TrimSpace(rawURL)
	if url == "" {
		return nil
	}
	if strings.HasPrefix(url, "data:") {
		header, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ",")
		if !ok || data == "" || !strings.HasSuffix(header, ";base64") {
			return nil
		}
		mime := strings.TrimSuffix(header, ";base64")
		if mime == "" {
			mime = "image/png"
		}
		url = "data:" + mime + ";base64," + data
	}
	return referenceGeminiToolImageValue(url, detail)
}

// Gemini fileData and Claude source.url preserve their original spelling in
// the reference, unlike OpenAI image_url carriers parsed above.
func referenceGeminiToolImageValue(url, detail string) []byte {
	if url == "" {
		return nil
	}
	doc := ojson.NewDocString(`{"type":"input_image","image_url":""}`)
	_ = doc.Set("image_url", url)
	if detail != "" {
		_ = doc.Set("detail", detail)
	}
	return doc.Bytes()
}

func referenceGeminiToolPart(part ojson.Result) ([]byte, bool) {
	if part.Type == ojson.String {
		if part.String() == "" {
			return nil, true
		}
		return referenceGeminiToolText(part.String()), true
	}
	if !part.IsObject() {
		return nil, false
	}
	for _, key := range []string{"inlineData", "inline_data"} {
		if data := part.Get(key); data.Exists() {
			mime := data.Get("mimeType").String()
			if mime == "" {
				mime = data.Get("mime_type").String()
			}
			if mime == "" || strings.HasPrefix(strings.ToLower(mime), "image/") {
				if mime == "" {
					mime = "image/png"
				}
				if data.Get("data").String() == "" {
					return nil, true
				}
				return referenceGeminiToolImageValue("data:"+mime+";base64,"+data.Get("data").String(), ""), true
			}
			out, _ := codexContentPartFromGeminiInlineData(part)
			return out, true
		}
	}
	for _, key := range []string{"fileData", "file_data"} {
		if data := part.Get(key); data.Exists() {
			mime := data.Get("mimeType").String()
			if mime == "" {
				mime = data.Get("mime_type").String()
			}
			if mime == "" || strings.HasPrefix(strings.ToLower(mime), "image/") {
				uri := data.Get("fileUri").String()
				if uri == "" {
					uri = data.Get("file_uri").String()
				}
				return referenceGeminiToolImageValue(uri, ""), true
			}
			out, _ := codexContentPartFromGeminiFileData(part)
			return out, true
		}
	}
	switch part.Get("type").String() {
	case "text", "input_text", "output_text":
		if part.Get("text").String() == "" {
			return nil, true
		}
		return referenceGeminiToolText(part.Get("text").String()), true
	case "image_url":
		return referenceGeminiToolImage(part.Get("image_url.url").String(), part.Get("image_url.detail").String()), true
	case "input_image":
		url := part.Get("image_url")
		if url.IsObject() {
			url = url.Get("url")
		}
		return referenceGeminiToolImage(url.String(), part.Get("detail").String()), true
	case "image":
		source := part.Get("source")
		if source.Get("type").String() == "url" {
			return referenceGeminiToolImageValue(source.Get("url").String(), ""), true
		}
		if source.Get("type").String() == "base64" && source.Get("data").String() != "" {
			mime := source.Get("media_type").String()
			if mime == "" {
				mime = "image/png"
			}
			return referenceGeminiToolImageValue("data:"+mime+";base64,"+source.Get("data").String(), ""), true
		}
		return nil, true
	}
	return nil, false
}

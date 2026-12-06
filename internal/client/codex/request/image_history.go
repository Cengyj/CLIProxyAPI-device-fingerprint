package codexrequest

import (
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/MoeForge/moego/regexp"
)

const (
	codexReferenceImageSizePrefix = "Preferred image size: "
	codexReferenceHistoryImageMax = 8 << 20
)

var (
	codexReferenceMarkdownImage = regexp.MustCompile(`!\[([^\]]*)\]\((data:image\/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=\r\n]{256,})\)`)
	codexReferenceBareImage     = regexp.MustCompile(`data:image\/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=\r\n]{256,}`)
)

// ApplyCodexReferenceImageSizeDoc moves top-level hosted image tool sizes into
// an input hint before user payload rules. The caller selects the eligible
// OAuth mode and transport: native WS streaming does not use this rule.
func ApplyCodexReferenceImageSizeDoc(doc *ojson.Doc) (bool, error) {
	if doc == nil || !doc.Get("tools").IsArray() {
		return false, nil
	}
	changed, size := false, ""
	for index, tool := range doc.Get("tools").Array() {
		if strings.TrimSpace(tool.Get("type").String()) != "image_generation" {
			continue
		}
		value := tool.Get("size")
		if !value.Exists() {
			continue
		}
		if size == "" {
			size = strings.TrimSpace(value.String())
		}
		if errDelete := doc.Delete(fmt.Sprintf("tools.%d.size", index)); errDelete != nil {
			return changed, fmt.Errorf("remove codex reference image size: %w", errDelete)
		}
		changed = true
	}
	if size == "" {
		return changed, nil
	}
	hint := codexReferenceImageSizePrefix + size + "."
	input := doc.Get("input")
	if input.Type == ojson.String {
		if errSet := doc.Set("input", codexReferenceImageSizeText(input.String(), hint)); errSet != nil {
			return changed, fmt.Errorf("set codex reference image size hint: %w", errSet)
		}
		return true, nil
	}
	if input.IsArray() {
		items := input.Array()
		for _, userOnly := range []bool{true, false} {
			for index, item := range items {
				if userOnly && strings.TrimSpace(item.Get("role").String()) != "user" {
					continue
				}
				if applied, errHint := codexReferenceImageSizeAtItem(doc, index, item, hint); applied || errHint != nil {
					return changed || applied, errHint
				}
			}
		}
	} else if errSet := doc.SetRaw("input", "[]"); errSet != nil {
		return changed, fmt.Errorf("initialize codex reference image hint input: %w", errSet)
	}
	message := ojson.NewDocString(`{"type":"message","role":"user","content":[{"type":"input_text","text":""}]}`)
	if errSet := message.Set("content.0.text", hint); errSet != nil {
		return changed, fmt.Errorf("prepare codex reference image hint: %w", errSet)
	}
	if errSet := doc.SetRawBytes("input.-1", message.Bytes()); errSet != nil {
		return changed, fmt.Errorf("append codex reference image hint: %w", errSet)
	}
	return true, nil
}

func codexReferenceImageSizeAtItem(doc *ojson.Doc, index int, item ojson.Result, hint string) (bool, error) {
	path := fmt.Sprintf("input.%d.content", index)
	content := item.Get("content")
	if content.Type == ojson.String {
		if errSet := doc.Set(path, codexReferenceImageSizeText(content.String(), hint)); errSet != nil {
			return false, fmt.Errorf("set codex reference image size text: %w", errSet)
		}
		return true, nil
	}
	if !content.IsArray() {
		return false, nil
	}
	for partIndex, part := range content.Array() {
		if text := part.Get("text"); text.Type == ojson.String {
			if errSet := doc.Set(fmt.Sprintf("%s.%d.text", path, partIndex), codexReferenceImageSizeText(text.String(), hint)); errSet != nil {
				return false, fmt.Errorf("set codex reference image size part: %w", errSet)
			}
			return true, nil
		}
	}
	part := ojson.NewDocString(`{"type":"input_text"}`)
	if errSet := part.Set("text", hint); errSet != nil {
		return false, fmt.Errorf("prepare codex reference image hint part: %w", errSet)
	}
	if errSet := doc.SetRawBytes(path+".-1", part.Bytes()); errSet != nil {
		return false, fmt.Errorf("append codex reference image hint part: %w", errSet)
	}
	return true, nil
}

func codexReferenceImageSizeText(text, hint string) string {
	if strings.Contains(text, codexReferenceImageSizePrefix) {
		return text
	}
	text = strings.TrimRight(text, " \t\r\n")
	if text == "" {
		return hint
	}
	return text + "\n\n" + hint
}

// StripCodexReferenceImageHistoryDoc removes replayed text pixels and stored
// item references using the document's current store value. Call it before
// translation for Responses HTTP input, and after built-in translation on the
// reference sanitizer paths. Never run it after user payload rules, or on the
// native WS streaming path. All retained image state is local to this call.
func StripCodexReferenceImageHistoryDoc(doc *ojson.Doc) (bool, error) {
	if doc == nil || doc.Len() == 0 {
		return false, nil
	}
	store := doc.Get("store")
	stripIDs := store.Exists() && !store.Bool()
	root := doc.Get("@this").Raw
	hasDataURL := strings.Contains(root, "data:image/")
	hasResult := strings.Contains(root, `"image_generation_call"`) && strings.Contains(root, `"result"`)
	if !hasDataURL && !hasResult && !(stripIDs && strings.Contains(root, `"id"`)) {
		return false, nil
	}
	state := codexReferenceHistoryImages{}
	input := doc.Get("input")
	if input.Type == ojson.String {
		before := input.String()
		after := state.replaceText(before)
		if after == before {
			return false, nil
		}
		// A string input has no user content array to receive structured pixels.
		if errSet := doc.Set("input", after); errSet != nil {
			return false, fmt.Errorf("strip codex reference string image history: %w", errSet)
		}
		return true, nil
	}
	if !input.IsArray() {
		return false, nil
	}
	items := input.Array()
	rebuilt := make([][]byte, 0, len(items))
	changed := false
	for _, item := range items {
		raw, edited, dropped, errItem := state.rewriteItem(item, hasDataURL, stripIDs)
		if errItem != nil {
			return false, errItem
		}
		changed = changed || edited || dropped
		if !dropped {
			rebuilt = append(rebuilt, raw)
		}
	}
	if state.lastImage != "" {
		attached, errAttach := codexReferenceAttachHistoryImage(rebuilt, state.lastImage)
		if errAttach != nil {
			return false, errAttach
		}
		changed = changed || attached
	}
	if !changed {
		return false, nil
	}
	if errSet := doc.SetRawBytes("input", joinRawJSONArray(rebuilt)); errSet != nil {
		return false, fmt.Errorf("set codex reference image history: %w", errSet)
	}
	return true, nil
}

type codexReferenceHistoryImages struct {
	sequence  int
	lastImage string
}

func (s *codexReferenceHistoryImages) remember(dataURL string) {
	dataURL = strings.TrimSpace(dataURL)
	if !strings.HasPrefix(dataURL, "data:image/") {
		return
	}
	meta, payload, found := strings.Cut(strings.TrimPrefix(dataURL, "data:"), ",")
	payload = strings.TrimSpace(payload)
	if !found || !strings.Contains(meta, "base64") || len(payload) < 256 || len(payload) > codexReferenceHistoryImageMax {
		return
	}
	mime, _, _ := strings.Cut(meta, ";")
	mime = strings.TrimSpace(mime)
	if mime == "" {
		mime = "image/png"
	}
	s.lastImage = "data:" + mime + ";base64," + payload
}

func (s *codexReferenceHistoryImages) placeholder(alt string) string {
	s.sequence++
	alt = strings.TrimSpace(alt)
	if alt == "" {
		alt = "generated image"
	}
	return fmt.Sprintf("![%s](cliproxy-image:%d)", alt, s.sequence)
}

func (s *codexReferenceHistoryImages) replaceText(text string) string {
	if !strings.Contains(text, "data:image/") {
		return text
	}
	text = codexReferenceMarkdownImage.ReplaceAllStringFunc(text, func(match string) string {
		parts := codexReferenceMarkdownImage.FindStringSubmatch(match)
		s.remember(parts[2])
		return s.placeholder(parts[1])
	})
	return codexReferenceBareImage.ReplaceAllStringFunc(text, func(match string) string {
		s.remember(match)
		return s.placeholder("")
	})
}

func (s *codexReferenceHistoryImages) rewriteItem(item ojson.Result, hasDataURL, stripIDs bool) ([]byte, bool, bool, error) {
	var fragment *ojson.Doc
	edit := func() *ojson.Doc {
		if fragment == nil {
			fragment = ojson.NewDocString(item.Raw)
		}
		return fragment
	}
	if strings.TrimSpace(item.Get("type").String()) == "image_generation_call" {
		if result := item.Get("result"); result.Exists() {
			pixels := strings.TrimSpace(result.String())
			if len(pixels) >= 256 {
				if len(pixels) <= codexReferenceHistoryImageMax {
					s.remember("data:" + codexReferenceHistoryMIME(item.Get("output_format").String()) + ";base64," + pixels)
				}
				if errDelete := edit().Delete("result"); errDelete != nil {
					return nil, false, false, fmt.Errorf("remove codex reference image result: %w", errDelete)
				}
			}
		}
	} else if hasDataURL {
		if errField := s.rewriteTextField(item, "content", edit, true); errField != nil {
			return nil, false, false, errField
		}
		if errField := s.rewriteTextField(item, "output", edit, false); errField != nil {
			return nil, false, false, errField
		}
	}
	current := item
	if fragment != nil {
		current = fragment.Get("@this")
	}
	if stripIDs {
		hadID := strings.TrimSpace(current.Get("id").String()) != ""
		if hadID {
			if errDelete := edit().Delete("id"); errDelete != nil {
				return nil, false, false, fmt.Errorf("remove codex reference history item id: %w", errDelete)
			}
			current = fragment.Get("@this")
		}
		if strings.TrimSpace(current.Get("type").String()) == "image_generation_call" && strings.TrimSpace(current.Get("result").String()) == "" {
			return nil, fragment != nil, true, nil
		}
		if hadID && codexReferenceHistoryReferenceOnly(current) {
			return nil, true, true, nil
		}
	}
	if fragment != nil {
		return fragment.Bytes(), true, false, nil
	}
	return []byte(item.Raw), false, false, nil
}

func codexReferenceHistoryReferenceOnly(item ojson.Result) bool {
	referenceOnly := true
	item.ForEach(func(key, _ ojson.Result) bool {
		switch key.String() {
		case "type", "status", "role", "name", "call_id":
			return true
		default:
			referenceOnly = false
			return false
		}
	})
	return referenceOnly
}

func codexReferenceHistoryMIME(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg", "jpg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	default:
		return "image/png"
	}
}

func codexReferenceAttachHistoryImage(items [][]byte, dataURL string) (bool, error) {
	for index := len(items) - 1; index >= 0; index-- {
		item := ojson.ParseBytes(items[index])
		if strings.TrimSpace(item.Get("role").String()) != "user" {
			continue
		}
		content := item.Get("content")
		if content.IsArray() {
			for _, part := range content.Array() {
				if strings.TrimSpace(part.Get("type").String()) == "input_image" {
					return false, nil
				}
			}
		}
		imageDoc := ojson.NewDocString(`{"type":"input_image"}`)
		if errSet := imageDoc.Set("image_url", dataURL); errSet != nil {
			return false, fmt.Errorf("prepare codex reference history image: %w", errSet)
		}
		parts := make([][]byte, 0, 2)
		if content.Type == ojson.String {
			textDoc := ojson.NewDocString(`{"type":"input_text"}`)
			if errSet := textDoc.Set("text", content.String()); errSet != nil {
				return false, fmt.Errorf("prepare codex reference history user text: %w", errSet)
			}
			parts = append(parts, textDoc.Bytes())
		} else if content.IsArray() {
			for _, part := range content.Array() {
				parts = append(parts, []byte(part.Raw))
			}
		}
		parts = append(parts, imageDoc.Bytes())
		itemDoc := ojson.NewDoc(items[index])
		if errSet := itemDoc.SetRawBytes("content", joinRawJSONArray(parts)); errSet != nil {
			return false, fmt.Errorf("attach codex reference history image: %w", errSet)
		}
		items[index] = itemDoc.Bytes()
		return true, nil
	}
	return false, nil
}

// joinRawJSONArray preserves opaque numbers and untouched item fragments.
func joinRawJSONArray(items [][]byte) []byte {
	size := len(items) + 1
	for _, item := range items {
		size += len(item)
	}
	out := make([]byte, 0, size)
	out = append(out, '[')
	for index, item := range items {
		if index > 0 {
			out = append(out, ',')
		}
		out = append(out, item...)
	}
	return append(out, ']')
}

// rewriteTextField preserves structured images and suppresses reattachment of
// tool pixels while sharing placeholder numbering with surrounding history.
func (s *codexReferenceHistoryImages) rewriteTextField(item ojson.Result, field string, edit func() *ojson.Doc, remember bool) error {
	previous := s.lastImage
	if !remember {
		defer func() { s.lastImage = previous }()
	}
	value := item.Get(field)
	if value.Type == ojson.String {
		before := value.String()
		if after := s.replaceText(before); after != before {
			return edit().Set(field, after)
		}
		return nil
	}
	if !value.IsArray() {
		return nil
	}
	parts := make([][]byte, 0, len(value.Array()))
	changed := false
	for _, part := range value.Array() {
		raw := []byte(part.Raw)
		switch strings.TrimSpace(part.Get("type").String()) {
		case "input_text", "output_text", "text":
			before := part.Get("text").String()
			if after := s.replaceText(before); after != before {
				doc := ojson.NewDocString(part.Raw)
				if err := doc.Set("text", after); err != nil {
					return err
				}
				raw, changed = doc.Bytes(), true
			}
		}
		parts = append(parts, raw)
	}
	if changed {
		return edit().SetRawBytes(field, joinRawJSONArray(parts))
	}
	return nil
}

// StripCodexReferenceChatImageHistoryDoc runs on the existing input document
// before Chat translation. Tool output never supplies a reattached image.
func StripCodexReferenceChatImageHistoryDoc(doc *ojson.Doc) (bool, error) {
	if doc == nil || !strings.Contains(doc.Get("@this").Raw, "data:image/") || !doc.Get("messages").IsArray() {
		return false, nil
	}
	state := codexReferenceHistoryImages{}
	items := doc.Get("messages").Array()
	raw := make([][]byte, 0, len(items))
	changed := false
	for _, item := range items {
		var fragment *ojson.Doc
		edit := func() *ojson.Doc {
			if fragment == nil {
				fragment = ojson.NewDocString(item.Raw)
			}
			return fragment
		}
		if err := state.rewriteTextField(item, "content", edit, strings.TrimSpace(item.Get("role").String()) != "tool"); err != nil {
			return false, err
		}
		if fragment != nil {
			raw = append(raw, fragment.Bytes())
			changed = true
		} else {
			raw = append(raw, []byte(item.Raw))
		}
	}
	if state.lastImage != "" {
		for i := len(raw) - 1; i >= 0; i-- {
			item := ojson.ParseBytes(raw[i])
			if strings.TrimSpace(item.Get("role").String()) != "user" {
				continue
			}
			content := item.Get("content")
			hasImage := false
			for _, part := range content.Array() {
				kind := strings.TrimSpace(part.Get("type").String())
				if kind == "image_url" || kind == "input_image" {
					hasImage = true
					break
				}
			}
			if hasImage {
				break
			}
			parts := make([][]byte, 0, 2)
			if content.Type == ojson.String {
				textDoc := ojson.NewDocString(`{"type":"text"}`)
				if err := textDoc.Set("text", content.String()); err != nil {
					return false, err
				}
				parts = append(parts, textDoc.Bytes())
			} else if content.IsArray() {
				for _, part := range content.Array() {
					parts = append(parts, []byte(part.Raw))
				}
			}
			imageDoc := ojson.NewDocString(`{"type":"image_url","image_url":{}}`)
			if err := imageDoc.Set("image_url.url", state.lastImage); err != nil {
				return false, err
			}
			parts = append(parts, imageDoc.Bytes())
			itemDoc := ojson.NewDoc(raw[i])
			if err := itemDoc.SetRawBytes("content", joinRawJSONArray(parts)); err != nil {
				return false, err
			}
			raw[i] = itemDoc.Bytes()
			changed = true
			break
		}
	}
	if !changed {
		return false, nil
	}
	if err := doc.SetRawBytes("messages", joinRawJSONArray(raw)); err != nil {
		return false, err
	}
	return true, nil
}

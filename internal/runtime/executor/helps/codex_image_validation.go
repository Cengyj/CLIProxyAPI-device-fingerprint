package helps

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"strings"

	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
)

// ValidateCodexImageInput consumes the common ingress requirement before the
// device bridge/direct split. It reads the authoritative input without applying
// payload rules, rebuilding media, or importing bridge-specific restrictions.
func ValidateCodexImageInput(raw []byte, contentType string) (bool, error) {
	prompt, direct, errInspect := inspectCodexImageInput(raw, contentType)
	if errInspect != nil {
		return false, errInspect
	}
	if strings.TrimSpace(prompt) == "" {
		return false, codexImageInputErrorf("Invalid request: prompt is required")
	}
	return direct, nil
}

// ValidateCodexDirectImageEditInput checks the prepared direct representation,
// where uploads and stored sources share the images array. A mask alone cannot
// supply the image being edited. Call before final user payload rules so their
// explicit replacements and deletions remain authoritative.
func ValidateCodexDirectImageEditInput(raw []byte) error {
	images := ojson.GetBytesNoCopy(raw, "images")
	if images.IsArray() {
		for _, image := range images.Array() {
			if codexImageSourceURL(image.Get("image_url")) != "" || codexImageSourceString(image.Get("file_id")) != "" {
				return nil
			}
		}
	}
	return codexImageInputErrorf("Invalid request: image is required")
}

// codexImageSourceString keeps JSON type information instead of coercing numbers
// or objects into apparent image references.
func codexImageSourceString(value ojson.Result) string {
	if value.Type != ojson.String {
		return ""
	}
	return strings.TrimSpace(value.String())
}

// codexImageSourceURL implements the common minimum source precondition. It
// does not fetch URLs or impose a new image decoder on either transport.
func codexImageSourceURL(value ojson.Result) string {
	text := codexImageSourceString(value)
	if strings.HasPrefix(strings.ToLower(text), "data:") {
		_, data, found := strings.Cut(text, ",")
		if !found || strings.TrimSpace(data) == "" {
			return ""
		}
	}
	return text
}

// Only call this at a known input-validation failure. Internal preparation,
// serialization and upstream errors must retain their own classification.
func codexImageInputErrorf(format string, args ...any) error {
	return codexrequest.NewImageValidationError(fmt.Errorf(format, args...).Error())
}

func inspectCodexImageInput(raw []byte, contentType string) (string, bool, error) {
	if ojson.ValidBytes(raw) {
		root := ojson.ParseBytes(raw)
		return root.Get("prompt").String(), codexImageHasFileIDs(root.Get("mask.file_id"), root.Get("images")), nil
	}
	mediaType, params, errParse := mime.ParseMediaType(contentType)
	if errParse != nil || !strings.EqualFold(mediaType, "multipart/form-data") {
		return "", false, codexImageInputErrorf("invalid OpenAI image request JSON")
	}
	if params["boundary"] == "" {
		return "", false, codexImageInputErrorf("multipart boundary is required")
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	var prompt string
	promptSeen, direct := false, false
	for {
		part, errNext := reader.NextPart()
		if errNext == io.EOF {
			return prompt, direct, nil
		}
		if errNext != nil {
			return "", false, codexImageInputErrorf("read image multipart part: %w", errNext)
		}
		name := part.FormName()
		isPrompt := name == "prompt" && !promptSeen
		isReference := codexImageFileIDFormField(strings.TrimSpace(name))
		if part.FileName() == "" && (isPrompt || isReference) {
			data, errRead := io.ReadAll(part)
			errClose := part.Close()
			if errRead != nil {
				return "", false, codexImageInputErrorf("read image multipart field: %w", errRead)
			}
			if errClose != nil {
				return "", false, codexImageInputErrorf("close image multipart field: %w", errClose)
			}
			if isPrompt {
				// Match the public handler's first scalar, including an empty
				// value. A later duplicate cannot rescue invalid ingress.
				prompt, promptSeen = string(data), true
			}
			if isReference && strings.TrimSpace(string(data)) != "" {
				direct = true
			}
		} else if errClose := part.Close(); errClose != nil {
			return "", false, codexImageInputErrorf("close image multipart part: %w", errClose)
		}
	}
}

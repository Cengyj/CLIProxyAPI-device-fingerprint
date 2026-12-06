package helps

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
)

const codexReferenceImageMaxN = 4

type codexImageBatchStopError struct {
	cause     error
	completed int
}

func (e *codexImageBatchStopError) Error() string {
	return fmt.Sprintf("image batch stopped after %d completed image request(s): %v", e.completed, e.cause)
}

func (e *codexImageBatchStopError) Unwrap() error       { return e.cause }
func (*codexImageBatchStopError) IsRequestStop() bool   { return true }
func (*codexImageBatchStopError) IsRequestScoped() bool { return true }

func (e *codexImageBatchStopError) StatusCode() int {
	var upstream interface{ StatusCode() int }
	if errors.As(e.cause, &upstream) && upstream.StatusCode() > 0 {
		return upstream.StatusCode()
	}
	return http.StatusBadGateway
}

// NewCodexImageBatchStop prevents a partially completed batch from being
// replayed, even when operator error rules normally continue on another auth.
// The cause remains available for status reporting and cancellation checks.
func NewCodexImageBatchStop(err error, completed int) error {
	if err == nil {
		return nil
	}
	return &codexImageBatchStopError{cause: err, completed: completed}
}

// CodexImageRequiresDirectFileIDs preserves the existing Images endpoint for
// file references whose support on the subscription Responses API is unknown.
// Ordinary URLs and uploaded bytes never select this compatibility branch.
func CodexImageRequiresDirectFileIDs(raw []byte, contentType string) bool {
	_, direct, errInspect := inspectCodexImageInput(raw, contentType)
	return errInspect == nil && direct
}

func codexImageHasFileIDs(maskID, images ojson.Result) bool {
	if strings.TrimSpace(maskID.String()) != "" {
		return true
	}
	if images.IsArray() {
		for _, item := range images.Array() {
			if strings.TrimSpace(item.Get("file_id").String()) != "" {
				return true
			}
		}
	}
	return false
}

func codexImageFileIDFormField(key string) bool {
	return key == "mask[file_id]" || key == "mask.file_id" || strings.HasPrefix(key, "images.") && strings.HasSuffix(key, ".file_id")
}

// PrepareCodexReferenceImageDoc builds one image attempt before user payload
// rules. Count belongs to the caller's serial batch; it is not sent upstream.
// The caller supplies the carrier model and retains the original media payload.
// Streaming and data-URL responses extend the reference's non-streaming API.
func PrepareCodexReferenceImageDoc(raw []byte, contentType, routeModel string, stream bool) (*ojson.Doc, int, string, string, error) {
	source, errSource := codexReferenceImageSource(raw, contentType)
	if errSource != nil {
		return nil, 0, "", "", errSource
	}
	if codexImageHasFileIDs(source.Get("mask.file_id"), source.Get("images")) {
		return nil, 0, "", "", codexImageInputErrorf("image file_id requires the direct Images endpoint")
	}
	field := func(name string) string { return strings.TrimSpace(source.Get(name).String()) }
	prompt := field("prompt")
	if prompt == "" {
		return nil, 0, "", "", codexImageInputErrorf("prompt is required")
	}
	count := 1
	if n := source.Get("n"); n.Exists() {
		if n.Type != ojson.Number {
			return nil, 0, "", "", codexImageInputErrorf("n must be a number")
		}
		// The reference public handler converts JSON numbers with Int first.
		count = int(n.Int())
	}
	if count < 1 || count > codexReferenceImageMaxN {
		return nil, 0, "", "", codexImageInputErrorf("n must be between 1 and %d", codexReferenceImageMaxN)
	}
	if value := source.Get("stream"); value.Exists() && value.Type != ojson.True && value.Type != ojson.False {
		return nil, 0, "", "", codexImageInputErrorf("stream must be a boolean")
	}
	// Stream selection is owned by the public handler. Both output styles use
	// Responses SSE upstream, so a late caller flag cannot alter this body.
	_ = stream
	format := strings.ToLower(field("response_format"))
	if format == "" {
		format = "b64_json"
	}
	if format != "b64_json" && format != "url" {
		return nil, 0, "", "", codexImageInputErrorf("response_format must be b64_json or url")
	}
	size := strings.ToLower(field("size"))
	if size != "" {
		width, height, found := strings.Cut(size, "x")
		positive := func(text string) bool {
			if text == "" || text[0] == '0' {
				return false
			}
			for _, digit := range text {
				if digit < '0' || digit > '9' {
					return false
				}
			}
			return true
		}
		if !found || !positive(width) || !positive(height) {
			return nil, 0, "", "", codexImageInputErrorf("size must be WIDTHxHEIGHT using positive integers")
		}
		if !strings.Contains(prompt, "Preferred image size: ") {
			prompt += "\n\nPreferred image size: " + size + "."
		}
	}
	quality := strings.ToLower(field("quality"))
	switch quality {
	case "", "low", "medium", "high", "xhigh", "max", "auto":
	default:
		return nil, 0, "", "", codexImageInputErrorf("quality must be one of low, medium, high, xhigh, max, auto")
	}
	images := make([]string, 0)
	if value := source.Get("images"); value.Exists() {
		if !value.IsArray() {
			return nil, 0, "", "", codexImageInputErrorf("images must be an array")
		}
		for _, item := range value.Array() {
			if imageURL := codexImageSourceURL(item.Get("image_url")); imageURL != "" {
				images = append(images, imageURL)
			}
		}
	}
	if uploads := source.Get("image_files"); uploads.Exists() {
		if !uploads.IsArray() || len(uploads.Array()) > 5 {
			return nil, 0, "", "", codexImageInputErrorf("image_files must be an array of at most 5 images")
		}
		for _, upload := range uploads.Array() {
			dataURL, errUpload := codexReferenceImageUpload(upload)
			if errUpload != nil {
				return nil, 0, "", "", errUpload
			}
			images = append(images, dataURL)
		}
	}
	mask := field("mask.image_url")
	if upload := source.Get("mask_file"); upload.Exists() {
		var errMask error
		mask, errMask = codexReferenceImageUpload(upload)
		if errMask != nil {
			return nil, 0, "", "", errMask
		}
	}
	if mask != "" && len(images) == 0 {
		return nil, 0, "", "", codexImageInputErrorf("image input is required")
	}
	action, prefix := "generate", "image_generation"
	if len(images) > 0 {
		action, prefix = "edit", "image_edit"
	}
	model := field("model")
	if model == "" {
		model = strings.TrimSpace(routeModel)
	}
	if model == "" {
		model = "gpt-image-2"
	}
	if !codexrequest.IsImageModelFamily(model) && !codexrequest.IsImageModelFamily(routeModel) {
		return nil, 0, "", "", codexImageInputErrorf("model %q is not supported by the Codex image endpoint", model)
	}
	doc := ojson.NewDocString(`{"instructions":"","stream":true,"reasoning":{"summary":"auto"},"parallel_tool_calls":true,"include":["reasoning.encrypted_content"],"model":"","store":false,"tool_choice":{"type":"image_generation"},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":""}]}],"tools":[{"type":"image_generation"}]}`)
	_ = doc.Set("input.0.content.0.text", prompt)
	for index, imageURL := range images {
		path := fmt.Sprintf("input.0.content.%d", index+1)
		_ = doc.Set(path, map[string]string{"type": "input_image", "image_url": imageURL})
	}
	_ = doc.Set("tools.0.action", action)
	_ = doc.Set("tools.0.model", model)
	for _, key := range []string{"quality", "background", "output_format", "moderation", "style"} {
		value := field(key)
		if key == "quality" {
			value = quality
		} else if key == "output_format" {
			value = strings.ToLower(value)
		}
		if value != "" {
			_ = doc.Set("tools.0."+key, value)
		}
	}
	for _, key := range []string{"output_compression", "partial_images"} {
		if value := source.Get(key); value.Exists() {
			if value.Type != ojson.Number {
				return nil, 0, "", "", codexImageInputErrorf("%s must be a number", key)
			}
			_ = doc.Set("tools.0."+key, value.Int())
		}
	}
	if mask != "" {
		_ = doc.Set("tools.0.input_image_mask.image_url", mask)
	}
	return doc, count, format, prefix, nil
}

func codexReferenceImageUpload(upload ojson.Result) (string, error) {
	encoded := strings.TrimSpace(upload.Get("data_base64").String())
	data, errDecode := base64.StdEncoding.DecodeString(encoded)
	if errDecode != nil || len(data) == 0 {
		return "", codexImageInputErrorf("image upload data_base64 must contain nonempty base64 data")
	}
	contentType := strings.TrimSpace(upload.Get("content_type").String())
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

func codexReferenceImageSource(raw []byte, contentType string) (*ojson.Doc, error) {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if !strings.EqualFold(mediaType, "multipart/form-data") {
		if !ojson.ValidBytes(raw) || !ojson.ParseBytes(raw).IsObject() {
			return nil, codexImageInputErrorf("invalid OpenAI image request JSON")
		}
		if errKeys := codexIdentityCheckJSONKeys(raw); errKeys != nil {
			return nil, errKeys
		}
		return ojson.NewDoc(raw), nil
	}
	if params["boundary"] == "" {
		return nil, codexImageInputErrorf("multipart boundary is required")
	}
	doc := ojson.NewDocString(`{}`)
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	uploads := 0
	for {
		part, errNext := reader.NextPart()
		if errNext == io.EOF {
			break
		}
		if errNext != nil {
			return nil, codexImageInputErrorf("read image multipart: %w", errNext)
		}
		data, errRead := io.ReadAll(part)
		errClose := part.Close()
		if errRead != nil {
			return nil, codexImageInputErrorf("read image multipart part: %w", errRead)
		}
		if errClose != nil {
			return nil, codexImageInputErrorf("close image multipart part: %w", errClose)
		}
		key := part.FormName()
		if part.FileName() != "" {
			imagePart := codexrequest.IsImageUploadField(key)
			if !imagePart && key != "mask" || key == "mask" && doc.Get("mask_file").Exists() {
				continue
			}
			if len(data) == 0 || len(data) > 20<<20 {
				return nil, codexImageInputErrorf("image file must be nonempty and no larger than 20 MiB")
			}
			path := "mask_file"
			if imagePart {
				if uploads >= 5 {
					return nil, codexImageInputErrorf("image edit supports at most 5 images")
				}
				path = fmt.Sprintf("image_files.%d", uploads)
				uploads++
			}
			_ = doc.Set(path, map[string]string{"data_base64": base64.StdEncoding.EncodeToString(data), "content_type": part.Header.Get("Content-Type")})
			continue
		}
		value := strings.TrimSpace(string(data))
		if codexImageFileIDFormField(strings.TrimSpace(key)) && value != "" {
			return nil, codexImageInputErrorf("image file_id requires the direct Images endpoint")
		}
		if value == "" || doc.Get(ojson.Escape(key)).Exists() {
			continue
		}
		switch key {
		case "mask[image_url]", "mask.image_url":
			if !doc.Get("mask.image_url").Exists() {
				_ = doc.Set("mask.image_url", value)
			}
		case "n", "output_compression", "partial_images":
			parsed, errNumber := strconv.ParseInt(value, 10, 64)
			if errNumber != nil {
				return nil, codexImageInputErrorf("%s must be an integer", key)
			}
			_ = doc.Set(key, parsed)
		case "stream":
			// The public multipart handler accepts these boolean aliases and
			// falls back to false for all other text. Restoring ingress media
			// order must not make an already selected output format invalid.
			switch strings.ToLower(value) {
			case "1", "true", "yes", "on":
				_ = doc.Set(key, true)
			default:
				_ = doc.Set(key, false)
			}
		case "model", "prompt", "size", "quality", "response_format", "background", "output_format", "moderation", "style", "input_fidelity":
			_ = doc.Set(key, value)
		}
	}
	if uploads == 0 {
		return nil, codexImageInputErrorf("image file is required")
	}
	return doc, nil
}

// MergeCodexImageResponses preserves the first response's metadata, appends all
// image results, and sums numeric usage recursively without floating-point loss.
func MergeCodexImageResponses(payloads [][]byte) ([]byte, error) {
	if len(payloads) == 0 {
		return nil, fmt.Errorf("no image responses to merge")
	}
	var doc *ojson.Doc
	var images [][]byte
	for index, payload := range payloads {
		if !ojson.ValidBytes(payload) {
			return nil, fmt.Errorf("invalid image response %d", index+1)
		}
		root := ojson.ParseBytes(payload)
		if !root.IsObject() || !root.Get("data").IsArray() {
			return nil, fmt.Errorf("image response %d has no data array", index+1)
		}
		if doc == nil {
			doc = ojson.NewDoc(payload)
		} else if usage := root.Get("usage"); usage.IsObject() {
			if errMerge := codexMergeImageUsage(doc, "usage", usage); errMerge != nil {
				return nil, errMerge
			}
		}
		for _, item := range root.Get("data").Array() {
			images = append(images, []byte(item.Raw))
		}
	}
	if errSet := doc.SetRawBytes("data", JoinRawJSONArray(images)); errSet != nil {
		return nil, errSet
	}
	return doc.Bytes(), nil
}

func codexMergeImageUsage(doc *ojson.Doc, path string, usage ojson.Result) error {
	var failure error
	usage.ForEach(func(key, value ojson.Result) bool {
		part := ojson.Escape(key.String())
		if strings.HasPrefix(part, ":") {
			part = "\\" + part
		}
		childPath := path + "." + part
		old := doc.Get(childPath)
		switch {
		case !old.Exists():
			failure = doc.SetRaw(childPath, value.Raw)
		case old.IsObject() && value.IsObject():
			failure = codexMergeImageUsage(doc, childPath, value)
		case old.Type == ojson.Number && value.Type == ojson.Number:
			leftScale, errLeft := codexImageNumberScale(old.Raw)
			rightScale, errRight := codexImageNumberScale(value.Raw)
			if errLeft != nil || errRight != nil {
				failure = fmt.Errorf("image usage number exceeds supported precision")
				break
			}
			left, okLeft := new(big.Rat).SetString(old.Raw)
			right, okRight := new(big.Rat).SetString(value.Raw)
			if !okLeft || !okRight {
				failure = fmt.Errorf("invalid image usage number")
				break
			}
			scale := max(leftScale, rightScale)
			failure = doc.SetRaw(childPath, left.Add(left, right).FloatString(scale))
		}
		return failure == nil
	})
	return failure
}

func codexImageNumberScale(raw string) (int, error) {
	// Usage normally contains small integers. Bound both decimal expansion
	// and exponent parsing before big.Rat can allocate from upstream input.
	const limit = 1024
	if len(raw) > limit {
		return 0, fmt.Errorf("usage mantissa is too long")
	}
	mantissa, exponent, _ := strings.Cut(strings.ToLower(raw), "e")
	scale := 0
	if _, fraction, found := strings.Cut(mantissa, "."); found {
		scale = len(fraction)
	}
	if exponent != "" {
		value, errValue := strconv.Atoi(exponent)
		if errValue != nil || value < -limit || value > limit || len(mantissa)+max(value, 0) > limit {
			return 0, fmt.Errorf("usage exponent is too large")
		}
		scale -= value
	}
	if scale > limit {
		return 0, fmt.Errorf("usage decimal scale is too large")
	}
	return max(scale, 0), nil
}

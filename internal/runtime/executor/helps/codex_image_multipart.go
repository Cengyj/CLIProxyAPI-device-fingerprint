package helps

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/base64"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
)

// CodexDirectImageMultipart carries the existing direct endpoint's fields and
// stored references alongside uploaded images in their original wire order.
type CodexDirectImageMultipart struct {
	Values map[string][]string
	Images []string
	Mask   string
}

// ReadCodexDirectImageMultipart is used only after the actual device policy is
// selected. It keeps repeated scalar values and does not sort upload labels.
func ReadCodexDirectImageMultipart(payload []byte, boundary string) (CodexDirectImageMultipart, error) {
	result := CodexDirectImageMultipart{Values: make(map[string][]string)}
	reader := multipart.NewReader(bytes.NewReader(payload), boundary)
	for {
		part, errNext := reader.NextPart()
		if errNext == io.EOF {
			return result, nil
		}
		if errNext != nil {
			return result, fmt.Errorf("read multipart form failed: %w", errNext)
		}
		name := part.FormName()
		image := codexrequest.IsImageUploadField(name)
		file := part.FileName() != ""
		if name == "" || file && !image && (name != "mask" || result.Mask != "") {
			if errClose := part.Close(); errClose != nil {
				return result, fmt.Errorf("close multipart part: %w", errClose)
			}
			continue
		}
		data, errRead := io.ReadAll(part)
		errClose := part.Close()
		if errRead != nil {
			return result, fmt.Errorf("read multipart part: %w", errRead)
		}
		if errClose != nil {
			return result, fmt.Errorf("close multipart part: %w", errClose)
		}
		if !file {
			result.Values[name] = append(result.Values[name], string(data))
			continue
		}
		mediaType := strings.TrimSpace(part.Header.Get("Content-Type"))
		if mediaType == "" {
			mediaType = http.DetectContentType(data)
		}
		url := base64.EncodeDataURL(mediaType, data)
		if image {
			result.Images = append(result.Images, url)
		} else {
			result.Mask = url
		}
	}
}

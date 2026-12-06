package helps

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

// CodexMediaPayloadModel reads the finalized model without changing media bytes
// or running payload rules again. Multipart file parts are never decoded as JSON.
func CodexMediaPayloadModel(body []byte, contentType string) string {
	if ojson.ValidBytes(body) {
		return strings.TrimSpace(ojson.GetBytesNoCopy(body, "model").String())
	}
	kind, params, errParse := mime.ParseMediaType(contentType)
	if errParse != nil || kind != "multipart/form-data" {
		return ""
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, errNext := reader.NextPart()
		if errNext != nil {
			return ""
		}
		isModel := part.FormName() == "model" && part.FileName() == ""
		if isModel {
			value, errRead := io.ReadAll(part)
			errClose := part.Close()
			if errRead == nil && errClose == nil {
				return strings.TrimSpace(string(value))
			}
			return ""
		}
		if errClose := part.Close(); errClose != nil {
			return ""
		}
	}
}

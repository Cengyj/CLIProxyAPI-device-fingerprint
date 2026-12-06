package helps

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
)

type codexForwardedStreamError struct{ cause error }

func (e *codexForwardedStreamError) Error() string              { return e.cause.Error() }
func (e *codexForwardedStreamError) Unwrap() error              { return e.cause }
func (*codexForwardedStreamError) IsRequestStop() bool          { return true }
func (*codexForwardedStreamError) StreamErrorPayloadSent() bool { return true }

// NewCodexForwardedStreamError preserves upstream classification while stopping
// replay of a request whose original error payload has already been forwarded.
// It is not a local input error and does not bypass upstream cooldown rules.
func NewCodexForwardedStreamError(err error) error {
	if err == nil {
		return nil
	}
	return &codexForwardedStreamError{cause: err}
}

// CodexImageStreamFailureEvent projects only the accounting copy into the
// existing Codex error parser's shape. Original SSE bytes remain untouched.
func CodexImageStreamFailureEvent(event string, payload []byte) []byte {
	if !ojson.ValidBytes(payload) {
		return nil
	}
	root := ojson.ParseBytes(payload)
	switch root.Get("type").String() {
	case "error", "response.failed":
		return payload
	}
	errValue := root.Get("error")
	if strings.TrimSpace(event) != "error" && (!errValue.Exists() || errValue.Type == ojson.Null) {
		return nil
	}
	doc := ojson.NewDoc(payload)
	if errSet := doc.Set("type", "error"); errSet != nil {
		return nil
	}
	return doc.Bytes()
}

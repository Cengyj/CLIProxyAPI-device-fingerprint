package helps

import (
	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
)

// ApplyCodexReferenceImageSizeDoc applies the shared request rule before final
// user payload configuration. The caller owns mode and transport eligibility.
func ApplyCodexReferenceImageSizeDoc(doc *ojson.Doc) (bool, error) {
	return codexrequest.ApplyCodexReferenceImageSizeDoc(doc)
}

// StripCodexReferenceImageHistoryDoc delegates to the dependency-light core so
// translators and executors can share one document across preparation stages.
func StripCodexReferenceImageHistoryDoc(doc *ojson.Doc) (bool, error) {
	return codexrequest.StripCodexReferenceImageHistoryDoc(doc)
}

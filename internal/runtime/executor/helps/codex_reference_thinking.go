package helps

import (
	"context"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// ApplyCodexRequestThinkingDoc keeps the selected request policy consistent
// across HTTP, compact and both WS preparation paths, before image processing
// and the final user payload rules. Excluded requests retain the original path.
func ApplyCodexRequestThinkingDoc(ctx context.Context, doc *ojson.Doc, req core.Request, opts core.Options, from, to, provider string, updatesChanged ...bool) error {
	if translatorcommon.CodexRequestPathFromContext(ctx) == translatorcommon.CodexOriginalRequest {
		return ApplyRequestThinkingDoc(doc, req, opts, from, to, provider, updatesChanged...)
	}
	// Compact targets openai-response and normally preserves translated effort.
	// An explicit local thinking suffix must still be consumed before its model
	// name is normalized. Final user rules retain priority over that effort.
	if to != "codex" && !thinking.HasThinkingSuffix(req.Model) {
		return nil
	}
	info, resolved := coreauth.ResolvedModelInfo(req)
	return thinking.ApplyCodexReferenceThinkingDoc(doc, req.Model, from, info, resolved)
}

package helps

import (
	"context"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// PrepareCodexReferencePrewarm runs after actual credential selection but before
// any business payload preparation or upstream transport. No snapshot or user
// payload rules are evaluated for a locally acknowledged, unsent turn.
func PrepareCodexReferencePrewarm(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, req core.Request, opts core.Options) (*core.StreamResult, bool, error) {
	if !core.DownstreamWebsocket(ctx) || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return nil, false, nil
	}
	mode, binding := codexReferencePrewarmBinding(ctx, cfg, auth, opts)
	if err := core.CheckWebsocketPrewarmContinuation(ctx, binding); err != nil {
		return nil, true, err
	}
	if mode == config.CodexConvergenceOff {
		return nil, false, nil
	}
	generate := ojson.GetBytesNoCopy(req.Payload, "generate")
	if !generate.Exists() || generate.Bool() {
		return nil, false, nil
	}
	handler := core.WebsocketPrewarmHandlerFromContext(ctx)
	if handler == nil {
		return nil, false, nil
	}
	if err := codexIdentityCheckOriginalJSONKeys(req.Payload, opts.Headers); err != nil {
		return nil, true, err
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	result, err := handler(req.Payload, binding)
	return result, true, err
}

// ValidateCodexReferencePrewarmContinuation checks the selected policy before
// stream preparation or transport can consume the buffered data.
func ValidateCodexReferencePrewarmContinuation(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, opts core.Options) error {
	_, binding := codexReferencePrewarmBinding(ctx, cfg, auth, opts)
	return core.CheckWebsocketPrewarmContinuation(ctx, binding)
}

func codexReferencePrewarmBinding(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, opts core.Options) (config.CodexConvergenceMode, string) {
	mode, _ := CodexIdentityPolicy(cfg, auth, coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers))
	if mode == config.CodexConvergenceOff || !core.DownstreamWebsocket(ctx) || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return mode, ""
	}
	return mode, string(mode) + ":" + CodexWebsocketInstructionOwner(auth, opts)
}

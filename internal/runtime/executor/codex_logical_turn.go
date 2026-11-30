package executor

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func codexFingerprintCallerScope(ctx context.Context, req core.Request, opts core.Options) string {
	if scope := metadataString(opts.Metadata, core.CallerScopeMetadataKey); scope != "" {
		return scope
	}
	if scope := metadataString(req.Metadata, core.CallerScopeMetadataKey); scope != "" {
		return scope
	}
	return session.CallerScope(helps.APIKeyFromContext(ctx))
}

func codexLogicalTurn(ctx context.Context, req core.Request, opts core.Options) helps.CodexLogicalTurn {
	source := cliproxyauth.CodexTurnSourceFromContext(ctx)
	if source == nil {
		return codexFrameLogicalTurn(ctx, req, opts)
	}
	return resolveCodexLogicalTurn(ctx, source)
}

// A duplex business frame starts a new logical turn on an existing execution.
func codexFrameLogicalTurn(ctx context.Context, req core.Request, opts core.Options) helps.CodexLogicalTurn {
	return resolveCodexLogicalTurn(ctx, session.NewCodexTurnSource(req, opts))
}

func resolveCodexLogicalTurn(ctx context.Context, source *session.CodexTurnSource) helps.CodexLogicalTurn {
	return source.Resolve(func(body []byte, headers http.Header, format translator.Format, caller, execution string) session.CodexLogicalTurn {
		if headers == nil && ctx != nil {
			if c, ok := ctx.Value("gin").(*gin.Context); ok && c != nil && c.Request != nil {
				headers = c.Request.Header
			}
		}
		if caller == "" {
			caller = session.CallerScope(helps.APIKeyFromContext(ctx))
		}
		if format == translator.FormatOpenAI {
			return helps.NewCodexChatLogicalTurn(body, headers, caller, execution)
		}
		turn := helps.NewCodexLogicalTurn(body, headers, caller, execution)
		if caller == "" {
			return turn
		}
		if format == translator.FormatClaude {
			root := helps.ExtractClaudeCodeSessionID(ctx, body, headers)
			if parent := session.ClaudeMetadataParentSessionID(body); root != "" && parent != "" {
				root = parent
			}
			if root != "" {
				turn.Root = helps.CodexSourceSessionRoot(caller, root)
				turn.CallScoped = false
			}
		}
		return turn
	})
}

// HTTP prepares the selected turn once; its original root scopes managed
// instructions while PreparedSessionIDs supplies both outbound carriers.
func (e *CodexExecutor) prepareCodexHTTPLogicalTurn(ctx context.Context, auth *cliproxyauth.Auth, req core.Request, opts core.Options, policy *helps.CodexDevicePolicy, ordinaryResponses bool) helps.CodexSessionRoot {
	ordinary := ordinaryResponses && policy.RegularOAuthResponses && opts.SourceFormat == translator.FormatOpenAIResponse &&
		!core.DownstreamWebsocket(ctx) && !codexCompactionSummaryFromContext(ctx)
	if !ordinary && !policy.SessionMode() {
		return helps.CodexSessionRoot{}
	}
	source := cliproxyauth.CodexTurnSourceFromContext(ctx)
	if source == nil {
		source = session.NewCodexTurnSource(req, opts)
	}
	if ordinary {
		if cacheKey, caller, native := source.ResponsesCacheSource(); native {
			if caller == "" {
				caller = session.CallerScope(helps.APIKeyFromContext(ctx))
			}
			e.deviceResolver.PrepareResponsesHeaders(policy, auth, caller, cacheKey)
		}
	}
	if !policy.SessionMode() {
		return helps.CodexSessionRoot{}
	}
	turn := resolveCodexLogicalTurn(ctx, source)
	ids := policy.SessionIDs(turn)
	if policy.OrdinaryHTTPHeaders && !ids.IsZero() {
		if outbound := source.ResponsesTurn(); outbound.ID != "" {
			ids.TurnID = outbound.ID
			ids.StartedMS = outbound.StartedMS
			ids.OrdinaryResponses = true
			ids.OriginalSessionCacheKey = outbound.SessionCacheKey
		}
	}
	policy.PreparedSessionIDs = ids
	return turn.InstructionRoot()
}

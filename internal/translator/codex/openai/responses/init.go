package responses

import (
	"context"
	. "github.com/router-for-me/CLIProxyAPI/v8/internal/constant"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/translator/translator"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func init() {
	translator.Register(
		OpenaiResponse,
		Codex,
		ConvertOpenAIResponsesRequestToCodex,
		interfaces.TranslateResponse{
			Stream:    ConvertCodexResponseToOpenAIResponses,
			NonStream: ConvertCodexResponseToOpenAIResponsesNonStream,
		},
	)
	sdktranslator.RegisterRequestEnvelope(sdktranslator.FormatOpenAIResponse, sdktranslator.FormatCodex, convertCodexResponsesEnvelope)
}

func convertCodexResponsesEnvelope(ctx context.Context, req sdktranslator.RequestEnvelope) sdktranslator.RequestEnvelope {
	switch translatorcommon.CodexRequestPathFromContext(ctx) {
	case translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceWebsocketExecute:
		req.Body, req.Err = convertReferenceResponsesRequest(req.Body, translatorcommon.CodexRequestPathFromContext(ctx))
	case translatorcommon.CodexReferenceWebsocketStream:
		// Native WS already carries Responses semantics. Returning through
		// the envelope still runs plugin normalizers and tracks updates.
	default:
		req.Body, req.Err = ConvertOpenAIResponsesRequestToCodex(req.Model, req.Body, req.Stream)
	}
	return req
}

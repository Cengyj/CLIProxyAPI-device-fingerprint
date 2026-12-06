package helps

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// PrepareCodexReferenceWebsocketCaller applies ingress rules after actual auth
// selection. The original caller bytes are never replaced by a prior turn's
// compatibility model, and user payload configuration has not run yet.
func PrepareCodexReferenceWebsocketCaller(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, req core.Request, opts core.Options) (core.Request, core.Options, error) {
	mode, _ := CodexIdentityPolicy(cfg, auth, coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers))
	raw := core.WebsocketCallerRequest(ctx)
	if mode == config.CodexConvergenceOff || !core.DownstreamWebsocket(ctx) || opts.SourceFormat != sdktranslator.FormatOpenAIResponse || len(raw) == 0 {
		return req, opts, nil
	}
	root := ojson.ParseBytes(raw)
	subsequent := strings.TrimSpace(root.Get("previous_response_id").String()) != "" || strings.TrimSpace(root.Get("type").String()) == "response.append"
	model := root.Get("model")
	if subsequent && !model.Exists() {
		if inherited := core.WebsocketInheritedCallerModel(ctx); inherited != "" {
			model = ojson.Parse(inherited)
		}
	}
	reject := func(status int, message string) (core.Request, core.Options, error) {
		return req, opts, &core.WebsocketRequestValidationError{Status: status, Message: message}
	}
	if !subsequent && strings.TrimSpace(model.String()) == "" {
		return reject(http.StatusBadRequest, "missing model in response.create request")
	}
	if subsequent && !root.Get("input").IsArray() {
		return reject(http.StatusBadRequest, "websocket request requires array field: input")
	}
	generate := root.Get("generate")
	prewarm := generate.Exists() && !generate.Bool()
	emptyExplicitModel := subsequent && model.Exists() && strings.TrimSpace(model.String()) == ""
	if emptyExplicitModel && !prewarm {
		return reject(http.StatusBadGateway, "unknown provider for model "+model.String())
	}
	missingInput := !subsequent && !root.Get("input").Exists() && !ojson.GetBytesNoCopy(req.Payload, "input").Exists()
	if !emptyExplicitModel && !missingInput {
		return req, opts, nil
	}
	doc := ojson.NewDoc(req.Payload)
	if emptyExplicitModel {
		_ = doc.SetRaw("model", model.Raw)
	}
	if missingInput {
		_ = doc.SetRaw("input", "[]")
	}
	prepared := doc.Bytes()
	if bytes.Equal(opts.OriginalRequest, req.Payload) {
		opts.OriginalRequest = prepared
	}
	req.Payload = prepared
	return req, opts, nil
}

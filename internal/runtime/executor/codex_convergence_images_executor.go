package executor

import (
	"context"
	"net/http"
	"strings"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// The reference public Images handler fans out n before invoking the executor.
// Keep this provider-specific behavior here so off and other providers retain
// their existing routes. Every image starts from a fresh, unconfigured document.
func (e *CodexExecutor) executeOpenAIImage(ctx context.Context, auth *coreauth.Auth, req core.Request, opts core.Options) (core.Response, error) {
	ctx = coreauth.WithCodexClientRequest(ctx, true)
	mode, _ := helps.CodexIdentityPolicy(e.cfg, auth, codexUseSIWCForRequest(ctx, auth, opts.Headers))
	if errValidation := codexrequest.CheckDeferredImageValidation(ctx, mode != config.CodexConvergenceOff); errValidation != nil {
		return core.Response{}, errValidation
	}
	if errValidation := codexrequest.CheckDeferredImageModelValidation(ctx, req.Model); errValidation != nil {
		return core.Response{}, errValidation
	}
	if mode == config.CodexConvergenceOff {
		return e.executeOpenAIImagePrepared(ctx, auth, req, opts, nil)
	}
	req, opts = helps.RestoreCodexImageSource(ctx, req, opts)
	direct, errInput := helps.ValidateCodexImageInput(req.Payload, opts.Headers.Get("Content-Type"))
	if errInput != nil {
		return core.Response{}, errInput
	}
	if direct {
		// The reference cannot carry stored file references through its image
		// bridge. Preserve the existing endpoint rather than discarding media.
		if endpoint := codexDirectOpenAIImageEndpoint(req, opts); endpoint != "" {
			return e.executeDirectOpenAIImage(ctx, auth, req, opts, endpoint)
		}
	}
	var payloads [][]byte
	var headers http.Header
	count := 1
	for index := 0; index < count; index++ {
		if errContext := ctx.Err(); errContext != nil {
			return core.Response{}, errContext
		}
		prepared, requested, errPrepare := e.prepareConvergedOpenAIImage(auth, req, opts, false)
		if errPrepare != nil {
			if index > 0 {
				return core.Response{}, helps.NewCodexImageBatchStop(errPrepare, index)
			}
			return core.Response{}, errPrepare
		}
		count = requested
		response, errExecute := e.executeOpenAIImagePrepared(ctx, auth, req, opts, prepared)
		if errExecute != nil {
			if index > 0 {
				// Do not restart an already productive batch, including when an
				// operator's error rule would otherwise continue on another auth.
				return core.Response{}, helps.NewCodexImageBatchStop(errExecute, index)
			}
			return core.Response{}, errExecute
		}
		if headers == nil {
			headers = response.Headers
		}
		payloads = append(payloads, response.Payload)
	}
	merged, errMerge := helps.MergeCodexImageResponses(payloads)
	if errMerge != nil {
		return core.Response{}, helps.NewCodexImageBatchStop(errMerge, count)
	}
	return core.Response{Payload: merged, Headers: headers}, nil
}

// Streaming is an existing main-project capability. Use the same reference
// request builder while retaining partial images, cancellation and terminal
// checks; never replay completed or partially emitted images as a new batch.
func (e *CodexExecutor) executeOpenAIImageStream(ctx context.Context, auth *coreauth.Auth, req core.Request, opts core.Options) (*core.StreamResult, error) {
	ctx = coreauth.WithCodexClientRequest(ctx, true)
	mode, _ := helps.CodexIdentityPolicy(e.cfg, auth, codexUseSIWCForRequest(ctx, auth, opts.Headers))
	if errValidation := codexrequest.CheckDeferredImageValidation(ctx, mode != config.CodexConvergenceOff); errValidation != nil {
		return nil, errValidation
	}
	if errValidation := codexrequest.CheckDeferredImageModelValidation(ctx, req.Model); errValidation != nil {
		return nil, errValidation
	}
	if mode == config.CodexConvergenceOff {
		return e.executeOpenAIImageStreamPrepared(ctx, auth, req, opts, nil)
	}
	req, opts = helps.RestoreCodexImageSource(ctx, req, opts)
	direct, errInput := helps.ValidateCodexImageInput(req.Payload, opts.Headers.Get("Content-Type"))
	if errInput != nil {
		return nil, errInput
	}
	if direct {
		if endpoint := codexDirectOpenAIImageEndpoint(req, opts); endpoint != "" {
			return e.executeDirectOpenAIImageStream(ctx, auth, req, opts, endpoint)
		}
	}
	prepared, count, errPrepare := e.prepareConvergedOpenAIImage(auth, req, opts, true)
	if errPrepare != nil {
		return nil, errPrepare
	}
	if count == 1 {
		return e.executeOpenAIImageStreamPrepared(ctx, auth, req, opts, prepared)
	}
	ctx, cancel := context.WithCancel(ctx)
	first, errExecute := e.executeOpenAIImageStreamPrepared(ctx, auth, req, opts, prepared)
	if errExecute != nil {
		cancel()
		return nil, errExecute
	}
	out := make(chan core.StreamChunk)
	go func() {
		defer close(out)
		defer cancel()
		current := first
		send := func(chunk core.StreamChunk) bool {
			select {
			case out <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}
		emitted := false
		for index := 0; index < count; index++ {
			if index > 0 {
				if ctx.Err() != nil {
					return
				}
				prepared, _, errPrepare := e.prepareConvergedOpenAIImage(auth, req, opts, true)
				if errPrepare != nil {
					send(core.StreamChunk{Err: helps.NewCodexImageBatchStop(errPrepare, index)})
					return
				}
				var errNext error
				current, errNext = e.executeOpenAIImageStreamPrepared(ctx, auth, req, opts, prepared)
				if errNext != nil {
					send(core.StreamChunk{Err: helps.NewCodexImageBatchStop(errNext, index)})
					return
				}
			}
			for chunk := range current.Chunks {
				if chunk.Err != nil && (index > 0 || emitted) {
					chunk.Err = helps.NewCodexImageBatchStop(chunk.Err, index)
				}
				emitted = emitted || len(chunk.Payload) > 0
				if !send(chunk) || chunk.Err != nil {
					return
				}
			}
		}
	}()
	return &core.StreamResult{Headers: first.Headers, Chunks: out}, nil
}

func (e *CodexExecutor) prepareConvergedOpenAIImage(auth *coreauth.Auth, req core.Request, opts core.Options, stream bool) (*codexOpenAIImagePreparedRequest, int, error) {
	doc, count, format, prefix, errPrepare := helps.PrepareCodexReferenceImageDoc(req.Payload, opts.Headers.Get("Content-Type"), req.Model, stream)
	if errPrepare != nil {
		return nil, 0, errPrepare
	}
	if strings.HasSuffix(strings.TrimSpace(helps.PayloadRequestPath(opts)), codexImagesEditsPath) && prefix != "image_edit" {
		return nil, 0, codexrequest.NewImageValidationError("image input is required")
	}
	// Preserve the main project's configured upstream aliases and routing-prefix
	// normalization. Ordinary reference inputs keep their original spelling.
	if upstream := e.directOpenAIImageModel(auth, req, opts); upstream != "" && !strings.EqualFold(upstream, doc.Get("tools.0.model").String()) {
		if errModel := doc.Set("tools.0.model", upstream); errModel != nil {
			return nil, 0, errModel
		}
	}
	return &codexOpenAIImagePreparedRequest{Doc: doc, Body: req.Payload, ResponseFormat: format, StreamPrefix: prefix}, count, nil
}

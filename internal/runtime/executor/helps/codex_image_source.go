package helps

import (
	"bytes"
	"context"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// RestoreCodexImageSource is called only after the actual device policy is known.
// Keep business preparation and final payload matching on the same ingress bytes.
func RestoreCodexImageSource(ctx context.Context, req core.Request, opts core.Options) (core.Request, core.Options) {
	if len(opts.OriginalRequest) > 0 && !bytes.Equal(opts.OriginalRequest, req.Payload) {
		return req, opts
	}
	raw, contentType, ok := codexrequest.RestoreMultipartSource(ctx, req.Payload, opts.Headers.Get("Content-Type"))
	if !ok {
		return req, opts
	}
	req.Payload = raw
	opts.OriginalRequest = bytes.Clone(raw)
	opts.Headers = opts.Headers.Clone()
	opts.Headers.Set("Content-Type", contentType)
	return req, opts
}

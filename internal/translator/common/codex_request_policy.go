package common

import "context"

// CodexRequestPath selects request semantics after authentication has resolved.
// It is internal request state, never a client-controlled translation option.
type CodexRequestPath uint8

const (
	CodexOriginalRequest CodexRequestPath = iota
	CodexReferenceHTTP
	CodexReferenceCompact
	CodexReferenceWebsocketExecute
	CodexReferenceWebsocketStream
)

type codexRequestPathKey struct{}

func WithCodexRequestPath(ctx context.Context, path CodexRequestPath) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, codexRequestPathKey{}, path)
}

func CodexRequestPathFromContext(ctx context.Context) CodexRequestPath {
	if ctx == nil {
		return CodexOriginalRequest
	}
	path, _ := ctx.Value(codexRequestPathKey{}).(CodexRequestPath)
	return path
}

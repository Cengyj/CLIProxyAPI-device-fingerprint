package executor

import "context"

type websocketPrewarmHandlerKey struct{}
type websocketPrewarmContinuationKey struct{}

// WebsocketPrewarmHandler acknowledges a local turn and retains its unsent input
// in the downstream connection. The selected provider decides applicability.
type WebsocketPrewarmHandler func(payload []byte, binding string) (*StreamResult, error)

func WithWebsocketPrewarmHandler(ctx context.Context, handler WebsocketPrewarmHandler) context.Context {
	return context.WithValue(ctx, websocketPrewarmHandlerKey{}, handler)
}

func WebsocketPrewarmHandlerFromContext(ctx context.Context) WebsocketPrewarmHandler {
	if ctx == nil {
		return nil
	}
	handler, _ := ctx.Value(websocketPrewarmHandlerKey{}).(WebsocketPrewarmHandler)
	return handler
}

// WithWebsocketPrewarmContinuation validates buffered caller data only after
// the next attempt has selected its actual authentication and policy snapshot.
func WithWebsocketPrewarmContinuation(ctx context.Context, check func(string) error) context.Context {
	return context.WithValue(ctx, websocketPrewarmContinuationKey{}, check)
}

func CheckWebsocketPrewarmContinuation(ctx context.Context, binding string) error {
	if ctx != nil {
		if check, _ := ctx.Value(websocketPrewarmContinuationKey{}).(func(string) error); check != nil {
			return check(binding)
		}
	}
	return nil
}

func HasWebsocketPrewarmContinuation(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	check, _ := ctx.Value(websocketPrewarmContinuationKey{}).(func(string) error)
	return check != nil
}

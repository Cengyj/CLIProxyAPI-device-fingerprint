package interfaces

import "context"

// ResponsesWebsocketAttempt prepares the downstream tool input for one selected
// execution. An empty owner selects the ordinary authenticated session cache.
type ResponsesWebsocketAttempt func(owner string, payload []byte) ([]byte, error)

type responsesWebsocketAttemptKey struct{}

func WithResponsesWebsocketAttempt(ctx context.Context, attempt ResponsesWebsocketAttempt) context.Context {
	return context.WithValue(ctx, responsesWebsocketAttemptKey{}, attempt)
}

func ResponsesWebsocketAttemptFromContext(ctx context.Context) ResponsesWebsocketAttempt {
	if ctx == nil {
		return nil
	}
	attempt, _ := ctx.Value(responsesWebsocketAttemptKey{}).(ResponsesWebsocketAttempt)
	return attempt
}

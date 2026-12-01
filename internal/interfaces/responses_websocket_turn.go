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

// ResponsesWebsocketPriorFrame delivers an already classified old response frame
// without exposing it to the current exchange's tool and terminal state. The
// stream bridge calls it in delivery order, outside bootstrap preparation.
type ResponsesWebsocketPriorFrame func([]byte) error

type responsesWebsocketPriorFrameKey struct{}

func WithResponsesWebsocketPriorFrame(ctx context.Context, deliver ResponsesWebsocketPriorFrame) context.Context {
	return context.WithValue(ctx, responsesWebsocketPriorFrameKey{}, deliver)
}

func ResponsesWebsocketPriorFrameFromContext(ctx context.Context) ResponsesWebsocketPriorFrame {
	if ctx == nil {
		return nil
	}
	deliver, _ := ctx.Value(responsesWebsocketPriorFrameKey{}).(ResponsesWebsocketPriorFrame)
	return deliver
}

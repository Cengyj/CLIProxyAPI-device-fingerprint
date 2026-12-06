package executor

import (
	"context"
)

type websocketHistoryPreparationKey struct{}

// WebsocketHistoryPreparation rebuilds fallback tool history for a selected
// owner before translation. Native passthrough restores the caller input without
// HTTP fallback repair. Payload rules have not run at this boundary.
type WebsocketHistoryPreparation func(owner string, payload []byte, native bool) ([]byte, error)

type websocketHistoryPreparation struct {
	prepare WebsocketHistoryPreparation
	reset   func()
}

func WithWebsocketHistoryPreparation(ctx context.Context, prepare WebsocketHistoryPreparation, reset ...func()) context.Context {
	value := websocketHistoryPreparation{prepare: prepare}
	if prepare != nil && len(reset) > 0 {
		value.reset = reset[0]
	}
	return context.WithValue(ctx, websocketHistoryPreparationKey{}, value)
}

func WebsocketHistoryPreparationFromContext(ctx context.Context) WebsocketHistoryPreparation {
	if ctx == nil {
		return nil
	}
	value, _ := ctx.Value(websocketHistoryPreparationKey{}).(websocketHistoryPreparation)
	return value.prepare
}

// ResetWebsocketHistoryPreparation restores the original response handle when
// a pre-output retry selects an outside-scope credential. It creates no state.
func ResetWebsocketHistoryPreparation(ctx context.Context) {
	if ctx == nil {
		return
	}
	value, _ := ctx.Value(websocketHistoryPreparationKey{}).(websocketHistoryPreparation)
	if value.reset != nil {
		value.reset()
	}
}

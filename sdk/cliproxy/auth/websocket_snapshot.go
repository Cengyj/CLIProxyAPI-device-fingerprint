package auth

import "context"

type websocketAuthSnapshotKey struct{}

// WithWebsocketAuthSnapshot supplies a live read-only credential lookup for
// connection ownership checks. It never selects a replacement credential.
func WithWebsocketAuthSnapshot(ctx context.Context, lookup func(string) (*Auth, bool)) context.Context {
	return context.WithValue(ctx, websocketAuthSnapshotKey{}, lookup)
}

// WebsocketAuthSnapshot distinguishes an absent lookup from a removed credential.
func WebsocketAuthSnapshot(ctx context.Context, id string) (*Auth, bool, bool) {
	if ctx == nil {
		return nil, false, false
	}
	lookup, ok := ctx.Value(websocketAuthSnapshotKey{}).(func(string) (*Auth, bool))
	if !ok || lookup == nil {
		return nil, false, false
	}
	auth, found := lookup(id)
	return auth, found, true
}

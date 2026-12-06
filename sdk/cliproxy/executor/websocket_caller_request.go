package executor

import "context"

type websocketCallerRequestKey struct{}
type websocketLegacyValidationKey struct{}
type websocketCallerRequest struct {
	payload           []byte
	inheritedModelRaw string
}

// WithWebsocketCallerRequest borrows immutable ingress bytes separately from
// compatibility normalization. The caller and consumers must not mutate them.
// Executors opt in after selection; off does not clone a second request body.
func WithWebsocketCallerRequest(ctx context.Context, payload []byte, inheritedModelRaw ...string) context.Context {
	value := websocketCallerRequest{payload: payload}
	if len(inheritedModelRaw) > 0 {
		value.inheritedModelRaw = inheritedModelRaw[0]
	}
	return context.WithValue(ctx, websocketCallerRequestKey{}, value)
}

func WebsocketCallerRequest(ctx context.Context) []byte {
	if ctx == nil {
		return nil
	}
	value, _ := ctx.Value(websocketCallerRequestKey{}).(websocketCallerRequest)
	return value.payload
}

func WebsocketInheritedCallerModel(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(websocketCallerRequestKey{}).(websocketCallerRequest)
	return value.inheritedModelRaw
}

// WithWebsocketLegacyValidation defers a compatibility-only ingress rejection
// until the actual executor and credential can select the request policy.
func WithWebsocketLegacyValidation(ctx context.Context, err error) context.Context {
	return context.WithValue(ctx, websocketLegacyValidationKey{}, err)
}

func CheckWebsocketLegacyValidation(ctx context.Context, referencePolicy bool) error {
	if ctx == nil || referencePolicy {
		return nil
	}
	err, _ := ctx.Value(websocketLegacyValidationKey{}).(error)
	return err
}

// WebsocketRequestValidationError reports local, unsent request validation. It
// does not invalidate the credential or an existing upstream connection.
type WebsocketRequestValidationError struct {
	Message string
	Status  int
}

func (e *WebsocketRequestValidationError) Error() string       { return e.Message }
func (e *WebsocketRequestValidationError) StatusCode() int     { return e.Status }
func (*WebsocketRequestValidationError) IsRequestScoped() bool { return true }

package executor

import (
	"context"
	"sync"
)

type codexFingerprintOperationKey struct{}

// CodexFingerprintOperation owns immutable per-credential turn snapshots until
// one logical execution ends. It is allocated only after OAuth opt-in.
type CodexFingerprintOperation struct {
	mu sync.Mutex
	// Most operations use one credential and never need an overflow map.
	firstKey   string
	firstValue any
	hasFirst   bool
	others     map[string]any
}

func (o *CodexFingerprintOperation) loadLocked(key string) (any, bool) {
	if o.hasFirst && key == o.firstKey {
		return o.firstValue, true
	}
	value, ok := o.others[key]
	return value, ok
}

func (o *CodexFingerprintOperation) Load(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.loadLocked(key)
}

func WithCodexFingerprintOperation(ctx context.Context, operation *CodexFingerprintOperation) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, codexFingerprintOperationKey{}, operation)
}

func CodexFingerprintOperationFromContext(ctx context.Context) *CodexFingerprintOperation {
	if ctx == nil {
		return nil
	}
	operation, _ := ctx.Value(codexFingerprintOperationKey{}).(*CodexFingerprintOperation)
	return operation
}

// LoadOrCreate serializes first use, including random generation failures.
func (o *CodexFingerprintOperation) LoadOrCreate(key string, create func() (any, error)) (any, error) {
	if o == nil {
		return create()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if value, ok := o.loadLocked(key); ok {
		return value, nil
	}
	value, err := create()
	if err != nil {
		return nil, err
	}
	if !o.hasFirst {
		o.firstKey, o.firstValue, o.hasFirst = key, value, true
		return value, nil
	}
	if o.others == nil {
		o.others = make(map[string]any)
	}
	o.others[key] = value
	return value, nil
}

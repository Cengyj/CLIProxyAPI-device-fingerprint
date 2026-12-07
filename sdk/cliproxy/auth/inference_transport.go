package auth

import (
	"context"
	"fmt"
)

type inferenceTransportLifecycleKey struct{}

// InferenceTransportLifecycle is a read-only transport lifetime. The manager
// installs it at the existing manager transport boundary for inference callers.
type InferenceTransportLifecycle struct {
	Namespace string
	Lookup    func(string) (*Auth, bool)
	Watch     func(string) (<-chan struct{}, func())
}

func withInferenceTransportLifecycle(ctx context.Context, manager *Manager) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if manager == nil {
		return ctx
	}
	return context.WithValue(ctx, inferenceTransportLifecycleKey{}, InferenceTransportLifecycle{Namespace: fmt.Sprintf("%p", manager), Lookup: manager.GetByID, Watch: manager.WatchAuthChanges})
}

func InferenceTransportLifecycleFrom(ctx context.Context) (InferenceTransportLifecycle, bool) {
	if ctx == nil {
		return InferenceTransportLifecycle{}, false
	}
	lifecycle, ok := ctx.Value(inferenceTransportLifecycleKey{}).(InferenceTransportLifecycle)
	return lifecycle, ok && lifecycle.Lookup != nil && lifecycle.Watch != nil
}

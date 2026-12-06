package common

import (
	"context"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

type responsesInputCompatibilityKey struct{}

type responsesInputCompatibility struct {
	original string
	prepared string
}

// WithResponsesInputCompatibility records only the unconditional handler repair.
// Explicit client features have already run. The selected OAuth policy can undo
// this one repair before translation without replacing other fields or hooks.
func WithResponsesInputCompatibility(ctx context.Context, original, prepared string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, responsesInputCompatibilityKey{}, responsesInputCompatibility{
		original: strings.Clone(original), prepared: strings.Clone(prepared),
	})
}

// RestoreCodexReferenceInput preserves later interceptor edits. The caller must
// resolve the selected authentication policy before restoring an input.
func RestoreCodexReferenceInput(ctx context.Context, raw []byte) ([]byte, error) {
	if ctx == nil {
		return raw, nil
	}
	value, ok := ctx.Value(responsesInputCompatibilityKey{}).(responsesInputCompatibility)
	if !ok || value.original == value.prepared || ojson.GetBytesNoCopy(raw, "input").Raw != value.prepared {
		return raw, nil
	}
	doc := ojson.NewDoc(raw)
	var err error
	if value.original == "" {
		err = doc.Delete("input")
	} else {
		err = doc.SetRaw("input", value.original)
	}
	if err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

// WithoutResponsesInputCompatibility prevents derived internal requests from
// inheriting the public request's repair provenance. Retry parents remain intact.
func WithoutResponsesInputCompatibility(ctx context.Context) context.Context {
	if ctx == nil || ctx.Value(responsesInputCompatibilityKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, responsesInputCompatibilityKey{}, responsesInputCompatibility{})
}

// CopyResponsesInputCompatibility carries only this provenance into execution
// contexts that intentionally use a different cancellation parent.
func CopyResponsesInputCompatibility(target, source context.Context) context.Context {
	if source == nil {
		return target
	}
	value, ok := source.Value(responsesInputCompatibilityKey{}).(responsesInputCompatibility)
	if !ok {
		return target
	}
	return context.WithValue(target, responsesInputCompatibilityKey{}, value)
}

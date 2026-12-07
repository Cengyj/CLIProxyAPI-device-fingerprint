package codexrequest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
)

type multipartSourceKey struct{}
type deferredImageValidationKey struct{}

// IsImageUploadField matches the device image bridge's upload field family.
// Bracket labels are opaque: their spelling does not order or deduplicate files.
func IsImageUploadField(name string) bool {
	return name == "image" || strings.HasPrefix(name, "image[")
}

// IsImageFileIDFormField identifies stored references that select the direct Images endpoint.
func IsImageFileIDFormField(name string) bool {
	name = strings.TrimSpace(name)
	return name == "mask[file_id]" || name == "mask.file_id" || strings.HasPrefix(name, "images.") && strings.HasSuffix(name, ".file_id")
}

// IsImageModelFamily identifies the Codex hosted image family after routing.
func IsImageModelFamily(model string) bool {
	model = strings.TrimSpace(model)
	if separator := strings.LastIndexByte(model, '/'); separator >= 0 {
		model = strings.TrimSpace(model[separator+1:])
	}
	return strings.HasPrefix(strings.ToLower(model), "gpt-image-")
}

// WithDeferredImageValidation preserves the legacy ingress rejection until the
// actual credential is known. It is independent of source restoration: a plugin
// cannot opt an excluded credential into the device-only ingress capability.
func WithDeferredImageValidation(ctx context.Context, message string) context.Context {
	if ctx.Value(deferredImageValidationKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, deferredImageValidationKey{}, deferredImageValidationError{message: message})
}

// WithDeferredImageModelValidation also requires the selected target to be an image model.
func WithDeferredImageModelValidation(ctx context.Context, message string) context.Context {
	return context.WithValue(ctx, deferredImageValidationKey{}, deferredImageValidationError{message: message, imageModel: true})
}

func CheckDeferredImageModelValidation(ctx context.Context, model string) error {
	if ctx != nil {
		if err, ok := ctx.Value(deferredImageValidationKey{}).(deferredImageValidationError); ok && err.imageModel && !IsImageModelFamily(model) {
			return err
		}
	}
	return nil
}

// CheckDeferredImageValidation never caches the selected credential's policy.
func CheckDeferredImageValidation(ctx context.Context, device bool) error {
	if ctx != nil && !device {
		if err, ok := ctx.Value(deferredImageValidationKey{}).(deferredImageValidationError); ok {
			return err
		}
	}
	return nil
}

type deferredImageValidationError struct {
	message    string
	imageModel bool
}

// NewImageValidationError reports a local input failure before a model send.
// It shares the deferred ingress error's request ownership and stop semantics.
func NewImageValidationError(message string) error {
	return deferredImageValidationError{message: message}
}

// IsImageValidationError distinguishes local input validation from an upstream
// rejection whose configured handling may legitimately cool a credential.
func IsImageValidationError(err error) bool {
	var validation deferredImageValidationError
	return errors.As(err, &validation)
}

func (e deferredImageValidationError) Error() string                { return e.message }
func (deferredImageValidationError) StatusCode() int                { return http.StatusBadRequest }
func (deferredImageValidationError) IsRequestScoped() bool          { return true }
func (deferredImageValidationError) IsRequestStop() bool            { return true }
func (deferredImageValidationError) IsLocalRequestValidation() bool { return true }

type multipartSource struct {
	raw                 []byte
	contentType         string
	preparedDigest      [32]byte
	preparedContentType string
}

// WithMultipartSource preserves the ingress order before a generic form rebuild.
// The immutable source is usable only for the exact prepared request it replaces.
func WithMultipartSource(ctx context.Context, raw []byte, contentType string, prepared []byte, preparedContentType string) context.Context {
	if len(raw) == 0 || len(prepared) == 0 {
		return ctx
	}
	return context.WithValue(ctx, multipartSourceKey{}, &multipartSource{
		raw: bytes.Clone(raw), contentType: contentType,
		preparedDigest: sha256.Sum256(prepared), preparedContentType: preparedContentType,
	})
}

// CopyMultipartSource carries this provenance into the selected execution context.
func CopyMultipartSource(target, source context.Context) context.Context {
	if source != nil {
		if err, ok := source.Value(deferredImageValidationKey{}).(deferredImageValidationError); ok {
			target = context.WithValue(target, deferredImageValidationKey{}, err)
		}
		if value, ok := source.Value(multipartSourceKey{}).(*multipartSource); ok {
			return context.WithValue(target, multipartSourceKey{}, value)
		}
	}
	return target
}

// RestoreMultipartSource returns owned bytes so retries cannot mutate provenance.
// A plugin's changed body or content type remains authoritative and is not reset.
func RestoreMultipartSource(ctx context.Context, prepared []byte, contentType string) ([]byte, string, bool) {
	if ctx == nil {
		return nil, "", false
	}
	value, ok := ctx.Value(multipartSourceKey{}).(*multipartSource)
	if !ok || value.preparedContentType != contentType || value.preparedDigest != sha256.Sum256(prepared) {
		return nil, "", false
	}
	return bytes.Clone(value.raw), value.contentType, true
}

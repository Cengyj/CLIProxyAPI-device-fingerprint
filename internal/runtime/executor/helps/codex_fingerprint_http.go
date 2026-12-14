package helps

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexFingerprintHTTPRequestKey struct{}

// codexFingerprintHTTPRequestState belongs to one prepared arbitrary request.
// It captures original headers once and keeps one turn across the SDK's
// prepare-then-send contract. It never reads, rewrites, or buffers request body.
type codexFingerprintHTTPRequestState struct {
	original  http.Header
	operation *cliproxyexecutor.CodexFingerprintOperation
	sent      atomic.Bool
}

// CodexFingerprintOriginalHTTPRequestHeaders returns detached original headers
// for credential/protocol selection. A convergence profile must not influence
// the existing SIWC partition decision on repeated preparation.
func CodexFingerprintOriginalHTTPRequestHeaders(req *http.Request) http.Header {
	if req == nil {
		return nil
	}
	if state, _ := req.Context().Value(codexFingerprintHTTPRequestKey{}).(*codexFingerprintHTTPRequestState); state != nil {
		return state.original.Clone()
	}
	return req.Header
}

// InheritCodexFingerprintHTTPRequest carries only Codex request-owned state when
// an SDK caller supplies a fresh cancellation/auth-refresh context for sending a
// request that was already prepared. The caller's context remains authoritative.
func InheritCodexFingerprintHTTPRequest(ctx, prepared context.Context) context.Context {
	if prepared == nil {
		return ctx
	}
	state, _ := prepared.Value(codexFingerprintHTTPRequestKey{}).(*codexFingerprintHTTPRequestState)
	if state == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if existing, _ := ctx.Value(codexFingerprintHTTPRequestKey{}).(*codexFingerprintHTTPRequestState); existing == state {
		return ctx
	}
	if state.sent.Load() && cliproxyexecutor.CodexFingerprintOperationFromContext(ctx) != state.operation {
		// A fresh external execution context after the prior send starts a new
		// logical request. An explicit matching operation (or req.Context())
		// instead identifies a retry of the existing turn.
		state = &codexFingerprintHTTPRequestState{original: state.original}
	}
	return context.WithValue(ctx, codexFingerprintHTTPRequestKey{}, state)
}

// MarkCodexFingerprintHTTPRequestSent closes the one-time prepare-then-send
// handoff. It changes no headers/body and allocates no state on the off path.
func MarkCodexFingerprintHTTPRequestSent(ctx context.Context) {
	if ctx == nil {
		return
	}
	if state, _ := ctx.Value(codexFingerprintHTTPRequestKey{}).(*codexFingerprintHTTPRequestState); state != nil {
		state.sent.Store(true)
	}
}

// PrepareCodexFingerprintHTTPRequest augments the existing arbitrary HTTP
// credential-preparation contract. First-use off/API-key/other-provider paths
// return before creating a state object or operation registry. Repreparation
// restores only managed carriers from captured originals, so credential changes
// cannot inherit rewritten identity or consume previous output as new input.
func PrepareCodexFingerprintHTTPRequest(req *http.Request, cfg *config.Config, auth *cliproxyauth.Auth) error {
	if req == nil {
		return nil
	}
	ctx := req.Context()
	state, _ := ctx.Value(codexFingerprintHTTPRequestKey{}).(*codexFingerprintHTTPRequestState)
	if state == nil {
		mode, errMode := cliproxyauth.ResolveCodexFingerprintMode(cfg, auth)
		if errMode != nil {
			return errMode
		}
		if !mode.Capabilities().Enabled {
			if fingerprintView(ctx) != nil {
				prepared, errPrepare := PrepareCodexFingerprint(ctx, cfg, auth, cliproxyexecutor.Request{}, cliproxyexecutor.Options{Headers: req.Header})
				if errPrepare != nil {
					return errPrepare
				}
				*req = *req.WithContext(prepared)
				if fingerprintView(prepared) != nil {
					if err := ApplyCodexFingerprintHeaders(prepared, req.Header); err != nil {
						return err
					}
					GuardCodexFingerprintTurnState(prepared, auth, req.Header)
					return nil
				}
			}
			return nil
		}
		operation := cliproxyexecutor.CodexFingerprintOperationFromContext(ctx)
		if operation == nil {
			operation = &cliproxyexecutor.CodexFingerprintOperation{}
		}
		state = &codexFingerprintHTTPRequestState{original: req.Header.Clone(), operation: operation}
		ctx = context.WithValue(ctx, codexFingerprintHTTPRequestKey{}, state)
	} else {
		restoreCodexFingerprintHTTPHeaders(req.Header, state.original)
		// The caller can start a new operation on a previously prepared
		// request. Retain the original inputs and honor that operation for
		// both the first send and subsequent retries.
		if operation := cliproxyexecutor.CodexFingerprintOperationFromContext(ctx); operation != nil && operation != state.operation {
			state = &codexFingerprintHTTPRequestState{original: state.original, operation: operation}
			ctx = context.WithValue(ctx, codexFingerprintHTTPRequestKey{}, state)
		}
	}
	if state.operation == nil {
		mode, errMode := cliproxyauth.ResolveCodexFingerprintMode(cfg, auth)
		if errMode != nil {
			return errMode
		}
		if !mode.Capabilities().Enabled {
			prepared, errPrepare := PrepareCodexFingerprint(ctx, cfg, auth, cliproxyexecutor.Request{}, cliproxyexecutor.Options{Headers: state.original})
			if errPrepare != nil {
				return errPrepare
			}
			*req = *req.WithContext(prepared)
			if fingerprintView(prepared) != nil {
				if err := ApplyCodexFingerprintHeaders(prepared, req.Header); err != nil {
					return err
				}
				GuardCodexFingerprintTurnState(prepared, auth, req.Header)
				return nil
			}
			return nil
		}
		state = &codexFingerprintHTTPRequestState{original: state.original, operation: &cliproxyexecutor.CodexFingerprintOperation{}}
		ctx = context.WithValue(ctx, codexFingerprintHTTPRequestKey{}, state)
	}
	ctx = cliproxyexecutor.WithCodexFingerprintOperation(ctx, state.operation)
	prepared, errPrepare := PrepareCodexFingerprint(ctx, cfg, auth, cliproxyexecutor.Request{}, cliproxyexecutor.Options{Headers: state.original})
	if errPrepare != nil {
		return errPrepare
	}
	*req = *req.WithContext(prepared)
	if fingerprintView(prepared) != nil {
		if req.Header == nil {
			req.Header = make(http.Header)
		}
		if err := ApplyCodexFingerprintHeaders(prepared, req.Header); err != nil {
			return err
		}
		GuardCodexFingerprintTurnState(prepared, auth, req.Header)
		return nil
	}
	return nil
}

func restoreCodexFingerprintHTTPHeaders(headers, original http.Header) {
	if headers == nil {
		return
	}
	names := []string{"User-Agent", "Originator", "Version", "X-Codex-Turn-Metadata", "X-Codex-Turn-State", "conversation_id"}
	for _, field := range codexFingerprintFields {
		names = append(names, field.Headers...)
	}
	for _, name := range names {
		for key := range headers {
			if strings.EqualFold(key, name) {
				delete(headers, key)
			}
		}
		for key, values := range original {
			if strings.EqualFold(key, name) {
				headers[key] = append([]string(nil), values...)
			}
		}
	}
}

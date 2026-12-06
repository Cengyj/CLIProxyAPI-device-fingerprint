package management

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// codexConvergenceFileDeletion applies to the physical file that can serve the
// ordinary OAuth branch. A nested SIWC grant does not exclude that branch; a
// management request's user agent cannot select a model authentication branch.
func codexConvergenceFileDeletion(cfg *config.Config, auth *coreauth.Auth) (config.CodexConvergenceMode, string, bool) {
	mode, source := coreauth.CodexConvergencePolicy(cfg, auth, false)
	if mode == config.CodexConvergenceOff || auth == nil || auth.AuthKind() != coreauth.AuthKindOAuth || auth.AuthSourceKind() != coreauth.AuthSourceFile || coreauth.IsPluginVirtualAuth(auth) {
		return mode, source, false
	}
	for _, key := range []string{"access_token", "refresh_token"} {
		if value, ok := auth.Metadata[key].(string); ok && strings.TrimSpace(value) != "" {
			return mode, source, true
		}
	}
	return mode, source, false
}

func codexConvergenceSourcePath(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	path := strings.TrimSpace(auth.Attributes[coreauth.AttributePath])
	if path == "" {
		path = strings.TrimSpace(auth.Attributes[coreauth.AttributeSource])
	}
	if path == "" {
		return ""
	}
	return canonicalV8AuthFilePath(path)
}

// deleteConvergedCodexFileV8 waits for earlier runtime saves before deleting
// disk and runtime state under the existing credential mutation gate. The
// snapshot check also rejects a replaced source instead of deleting its new
// contents. The caller holds the existing v8 file-mutation gate.
func (h *Handler) deleteConvergedCodexFileV8(ctx context.Context, path, resolvedPath string, selected *coreauth.Auth) (handled bool, status int, err error) {
	if !isV8AuthFileMutation(ctx) || h == nil || h.authManager == nil {
		return false, 0, nil
	}
	cfg := h.configSnapshot()
	mode, source, eligible := codexConvergenceFileDeletion(cfg, selected)
	if !eligible {
		return false, 0, nil
	}
	status = http.StatusConflict
	conflict := func() error {
		status = http.StatusConflict
		return fmt.Errorf("Codex credential changed while waiting for deletion; reload the credential and retry")
	}
	if codexConvergenceSourcePath(selected) != resolvedPath || canonicalV8AuthFilePath(path) != resolvedPath {
		return true, status, conflict()
	}
	sharedSource := func() error {
		for _, candidate := range h.authManager.List() {
			if candidate != nil && candidate.ID != selected.ID && isReconcilableV8FileAuth(candidate) && h.authMatchesV8SourcePath(candidate, path, resolvedPath) {
				status = http.StatusConflict
				return fmt.Errorf("Codex credential source is shared by multiple runtime entries; reload credentials or resolve the duplicate source before deleting")
			}
		}
		return nil
	}
	if errShared := sharedSource(); errShared != nil {
		return true, status, errShared
	}
	before, errRead := os.ReadFile(path)
	if errRead != nil {
		if os.IsNotExist(errRead) {
			return true, http.StatusNotFound, errAuthFileNotFound
		}
		return true, http.StatusInternalServerError, fmt.Errorf("failed to read credential before deletion: %w", errRead)
	}
	digest := sha256.Sum256(before)
	deleted := false
	h.authManager.RemoveIf(ctx, selected.ID, func(current *coreauth.Auth) bool {
		if current != nil {
			currentMode, currentSource, currentEligible := codexConvergenceFileDeletion(cfg, current)
			if !currentEligible || currentMode != mode || currentSource != source || current.RegistrationEpoch != selected.RegistrationEpoch || current.CredentialVersion != selected.CredentialVersion || codexConvergenceSourcePath(current) != resolvedPath {
				err = conflict()
				return false
			}
		}
		if errShared := sharedSource(); errShared != nil {
			err = errShared
			return false
		}
		// Refresh executors also write under this file lock before publishing
		// through the manager. They must finish before the final source check.
		status = http.StatusInternalServerError
		err = codex.WithFileLock(path, func() error {
			if canonicalV8AuthFilePath(path) != resolvedPath {
				return conflict()
			}
			latest, errLatest := os.ReadFile(path)
			if errLatest != nil {
				if os.IsNotExist(errLatest) {
					status = http.StatusNotFound
					return errAuthFileNotFound
				}
				status = http.StatusInternalServerError
				return fmt.Errorf("failed to recheck credential before deletion: %w", errLatest)
			}
			if sha256.Sum256(latest) != digest {
				return conflict()
			}
			if errRemove := os.Remove(path); errRemove != nil {
				status = http.StatusInternalServerError
				if os.IsNotExist(errRemove) {
					status = http.StatusNotFound
					return errAuthFileNotFound
				}
				return fmt.Errorf("failed to remove file: %w", errRemove)
			}
			if errDelete := h.deleteTokenRecord(ctx, path); errDelete != nil {
				status = http.StatusInternalServerError
				return errDelete
			}
			deleted = true
			registry.GetGlobalRegistry().UnregisterClient(selected.ID)
			return nil
		})
		return err == nil && deleted
	})
	if err != nil {
		return true, status, err
	}
	if !deleted {
		return true, http.StatusConflict, conflict()
	}
	// RemoveIf returns false when the runtime entry is already absent, even
	// after its predicate deleted the file. Disk success is tracked separately.
	// A newly registered credential may now use the same ID. Never repeat an
	// ID-only removal after releasing its mutation gate. Ordinary file loading
	// publishes one Codex auth per source; ambiguous SDK aliases are rejected
	// before deletion rather than coordinating multiple credential gates.
	return true, http.StatusOK, nil
}

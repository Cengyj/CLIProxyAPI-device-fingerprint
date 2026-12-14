package auth

import (
	"context"
	"fmt"
	"maps"
	"os"
	"reflect"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

type codexRuntimeSaveContextKey struct{}

func withCodexRuntimeSaveContext(ctx context.Context, auth *Auth) context.Context {
	if !IsCodexFingerprintOAuth(auth) {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, codexRuntimeSaveContextKey{}, true)
}

func isCodexRuntimeSaveContext(ctx context.Context) bool {
	return ctx != nil && ctx.Value(codexRuntimeSaveContextKey{}) == true
}

// IsCodexAuthRecord reports whether auth represents a Codex credential record.
func IsCodexAuthRecord(auth *Auth) bool {
	if auth == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		return true
	}
	if auth.Metadata != nil {
		if t, ok := auth.Metadata["type"].(string); ok && strings.EqualFold(strings.TrimSpace(t), "codex") {
			return true
		}
	}
	if _, ok := auth.Storage.(*codex.CodexTokenStorage); ok {
		return true
	}
	return false
}

// PersistCodexAuthFile persists a Codex auth record to path using inter-process file locking,
// read-before-write merging, and scoped refresh patches when present.
// It returns handled=false when auth is not a Codex credential record.
func PersistCodexAuthFile(ctx context.Context, path string, auth *Auth) (bool, error) {
	handled, err := StageCodexAuthFile(ctx, path, auth)
	if handled && err == nil {
		auth.CommitCodexRefresh()
	}
	return handled, err
}

// CommitCodexRefresh releases the saved snapshot and acknowledges the rotation
// to other clones only if the authoritative store accepted those credentials.
func (a *Auth) CommitCodexRefresh() {
	if a == nil || a.CodexRefreshPatch == nil {
		return
	}
	a.CodexRefreshPatch.RecordPersistence(a.Metadata)
	a.CodexRefreshPatch = nil
	a.Storage = nil
}

func decodeCodexAuthFile(data []byte) (map[string]any, error) {
	var metadata map[string]any
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, fmt.Errorf("auth filestore: invalid Codex credential JSON: %w", err)
	}
	if metadata == nil {
		return nil, fmt.Errorf("auth filestore: expected a Codex credential JSON object")
	}
	return metadata, nil
}

// StageCodexAuthFile writes a local mirror without acknowledging a pending
// rotation. Remote stores must call CommitCodexRefresh after committing it.
func StageCodexAuthFile(ctx context.Context, path string, auth *Auth) (bool, error) {
	if !IsCodexAuthRecord(auth) {
		return false, nil
	}
	if !isCodexRuntimeSaveContext(ctx) {
		if errFingerprint := ValidateCodexFingerprintMetadata(auth); errFingerprint != nil {
			return true, fmt.Errorf("auth filestore: %w", errFingerprint)
		}
	}

	if edit := codex.FingerprintFileEdit(ctx); edit != nil {
		return true, edit.Save(path, auth.Metadata)
	}

	type metadataSetter interface {
		SetMetadata(map[string]any)
	}

	switch {
	case auth.CodexRefreshPatch != nil:
		errRefresh := codex.WithFileLock(path, func() error {
			existing, errRead := os.ReadFile(path)
			if errRead != nil {
				if os.IsNotExist(errRead) {
					if auth.Metadata == nil {
						auth.Metadata = make(map[string]any)
					}
					auth.Metadata["disabled"] = auth.Disabled
					NormalizeCredentialMetadata(auth.Metadata)
					return codex.WriteJSONFileAtomic(path, auth.Metadata)
				}
				return fmt.Errorf("auth filestore: read refresh source failed: %w", errRead)
			}
			diskMap, errDecode := decodeCodexAuthFile(existing)
			if errDecode != nil {
				return errDecode
			}
			if isCodexRuntimeSaveContext(ctx) {
				if errPreserve := codex.PreserveFingerprintRuntimeConfiguration(diskMap, auth.Metadata); errPreserve != nil {
					return errPreserve
				}
			}
			merged := auth.CodexRefreshPatch.Apply(diskMap)
			NormalizeCredentialMetadata(merged)
			if errWrite := codex.WriteJSONFileAtomic(path, codex.FingerprintSaveValues(existing, diskMap, merged)); errWrite != nil {
				return errWrite
			}
			auth.Metadata = merged
			return nil
		})
		if errRefresh != nil {
			return true, errRefresh
		}
		if disabled, ok := auth.Metadata["disabled"].(bool); ok {
			auth.Disabled = disabled
		}
		return true, nil

	case auth.Storage != nil:
		if auth.Metadata == nil {
			auth.Metadata = make(map[string]any)
		}
		auth.Metadata["disabled"] = auth.Disabled
		if storage, ok := auth.Storage.(*codex.CodexTokenStorage); ok && storage != nil {
			clonedStorage := *storage
			clonedStorage.ReplaceCredentials = HasAuthCreationIntent(ctx)
			clonedStorage.PreserveFingerprintConfiguration = isCodexRuntimeSaveContext(ctx)
			auth.Storage = &clonedStorage
		}
		if setter, ok := auth.Storage.(metadataSetter); ok {
			setter.SetMetadata(auth.Metadata)
		}
		if errSave := auth.Storage.SaveTokenToFile(path); errSave != nil {
			return true, errSave
		}
		persistedBytes, errRead := os.ReadFile(path)
		if errRead != nil {
			return true, fmt.Errorf("auth filestore: read saved Codex credentials: %w", errRead)
		}
		diskMap, errDecode := decodeCodexAuthFile(persistedBytes)
		if errDecode != nil {
			return true, errDecode
		}
		if isCodexRuntimeSaveContext(ctx) {
			if errPreserve := codex.PreserveFingerprintRuntimeConfiguration(diskMap, auth.Metadata); errPreserve != nil {
				return true, errPreserve
			}
		}
		auth.Metadata = codex.MergeCodexCredentialsFromDisk(diskMap, auth.Metadata)
		NormalizeCredentialMetadata(auth.Metadata)
		return true, nil

	case auth.Metadata != nil:
		auth.Metadata["disabled"] = auth.Disabled
		errLock := codex.WithFileLock(path, func() error {
			toWrite := auth.Metadata
			existing, errRead := os.ReadFile(path)
			if errRead == nil {
				diskMap, errDecode := decodeCodexAuthFile(existing)
				if errDecode != nil {
					return errDecode
				}
				if isCodexRuntimeSaveContext(ctx) {
					if errPreserve := codex.PreserveFingerprintRuntimeConfiguration(diskMap, auth.Metadata); errPreserve != nil {
						return errPreserve
					}
				}
				if !HasAuthCreationIntent(ctx) {
					auth.Metadata = codex.MergeCodexCredentialsFromDisk(diskMap, auth.Metadata)
				}
				auth.Metadata["disabled"] = auth.Disabled
				NormalizeCredentialMetadata(auth.Metadata)
				// Compare against the locked file before projecting exact numbers.
				if _, configured := diskMap[codex.FingerprintMetadataKey]; configured && isCodexRuntimeSaveContext(ctx) &&
					maps.EqualFunc(diskMap, auth.Metadata, sameCodexRuntimeField) {
					return nil
				}
				toWrite = codex.FingerprintSaveValues(existing, diskMap, auth.Metadata)
				raw, errMarshal := json.Marshal(toWrite)
				if errMarshal != nil {
					return fmt.Errorf("auth filestore: encode Codex credentials: %w", errMarshal)
				}
				if string(existing) == string(raw) {
					return nil
				}
			} else if !os.IsNotExist(errRead) {
				return fmt.Errorf("auth filestore: read existing failed: %w", errRead)
			}
			return codex.WriteJSONFileAtomic(path, toWrite)
		})
		if errLock != nil {
			return true, errLock
		}
		return true, nil

	default:
		return false, nil
	}
}

// Compare the ordinary one-level settings without allocating reflection
// entries for each key. Leave arrays and deeper extensions to DeepEqual.
func sameCodexRuntimeField(disk, merged any) bool {
	if obj, ok := disk.(map[string]any); ok {
		next, ok := merged.(map[string]any)
		return ok && (obj == nil) == (next == nil) && maps.EqualFunc(obj, next, reflect.DeepEqual)
	}
	return reflect.DeepEqual(disk, merged)
}

package management

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const codexModeField = codex.FingerprintMetadataKey + ".mode"

var errCodexPanelConflict = codex.ErrFingerprintFileChanged

// Only file-backed OAuth grants can be edited here. A mode, a model name or an
// email alone is not evidence of a grant. SIWC can carry its own OAuth grant.
func editableCodexFile(fields map[string]any) bool {
	provider, _ := fields["type"].(string)
	if !coreauth.IsCodexFingerprintOAuth(&coreauth.Auth{Provider: provider, Metadata: fields}) {
		return false
	}
	for _, key := range []string{"api_key", "api-key", "auth_kind"} {
		if fields[key] == nil {
			continue
		}
		text, ok := fields[key].(string)
		if !ok {
			return false
		}
		text = strings.TrimSpace(text)
		if text != "" && (key != "auth_kind" || !(strings.EqualFold(text, "oauth") || strings.EqualFold(text, "oauth2"))) {
			return false
		}
	}
	siwc, _ := fields["siwc"].(map[string]any)
	for _, part := range []map[string]any{fields, siwc} {
		for _, key := range []string{"access_token", "refresh_token", "id_token"} {
			if value, _ := part[key].(string); strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

// Check decoded keys before a map can hide duplicate writes, including escaped
// spellings. Only the fields endpoint treats dots as path separators.
func unambiguousCodexFields(data []byte, patch bool) bool {
	seen := make(map[string]bool)
	valid := true
	ojson.GetBytesNoCopy(data, "@this").ForEach(func(key, value ojson.Result) bool {
		field := key.String()
		if patch {
			parts := strings.Split(field, ".")
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			field = strings.Join(parts, ".")
		}
		if seen[field] || (!patch && strings.HasPrefix(field, codex.FingerprintMetadataKey+".")) {
			valid = false
			return false
		}
		seen[field] = true
		if !patch && field == codex.FingerprintMetadataKey && value.Type != ojson.Null && !value.IsObject() {
			valid = false
			return false
		}
		if field == codex.FingerprintMetadataKey && value.IsObject() {
			keys := make(map[string]bool)
			value.ForEach(func(child, _ ojson.Result) bool {
				name := child.String()
				valid = !keys[name] && !strings.HasPrefix(name, "mode.")
				keys[name] = true
				return valid
			})
		}
		return valid
	})
	return valid
}

// A file replacement can become visible to a download before the watcher has
// published it. A field edit persists a clone of the live record, so checking
// just the file's ETag would still risk overwriting an unrelated new value.
func codexFileVersion(data []byte, current *coreauth.Auth) string {
	if !strings.EqualFold(strings.TrimSpace(ojson.GetBytesNoCopy(data, "type").String()), "codex") || !json.Valid(data) || !unambiguousCodexFields(data, false) {
		return ""
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil || !editableCodexFile(fields) {
		return ""
	}
	if current != nil {
		if !coreauth.IsCodexFingerprintOAuth(current) || strings.TrimSpace(current.Attributes[coreauth.AttributeAPIKey]) != "" {
			return ""
		}
		live := maps.Clone(current.Metadata)
		if live == nil {
			return ""
		}
		coreauth.NormalizeCredentialMetadata(fields)
		coreauth.NormalizeCredentialMetadata(live)
		live["disabled"] = current.Disabled
		if _, hasDisabled := fields["disabled"]; !hasDisabled {
			fields["disabled"] = false
		}
		// Compare the same projection as the watcher. The strong tag and
		// the locked leaf edit below always use the original file bytes.
		diskJSON, errDisk := json.Marshal(fields)
		liveJSON, errLive := json.Marshal(live)
		if errDisk != nil || errLive != nil || !bytes.Equal(diskJSON, liveJSON) {
			return ""
		}
	}
	return codex.FingerprintFileVersion(data)
}

type codexPanelPatchError struct{ message string }

func (e *codexPanelPatchError) Error() string { return e.message }

func isCodexFingerprintPath(path string) bool {
	root, _, _ := strings.Cut(path, ".")
	return root == codex.FingerprintMetadataKey
}

// Bind the panel version to exactly one credential. Other clients can still
// send unversioned updates through the original fields contract.
func codexPanelEditContext(ctx context.Context, dir, name string, match []string, paths []string) (context.Context, error) {
	if len(match) != 1 || isUnsafeAuthFileName(name) || dir == "" {
		return ctx, errCodexPanelConflict
	}
	tag := strings.TrimSpace(match[0])
	if !strings.HasPrefix(tag, `"codex-fp-`) || !strings.HasSuffix(tag, `"`) {
		return ctx, errCodexPanelConflict
	}
	fields := make([]string, 0, len(paths))
	for _, field := range paths {
		switch field {
		case codexModeField:
		case "request_retry", "prefix", "proxy_url", "priority", "weight", "disable_cooling", "note", "excluded_models", "websockets", "using_api", "use_siwc", "headers", "model_aliases", "request_scoped_errors":
			fields = append(fields, field)
		default:
			return ctx, &codexPanelPatchError{message: "unsupported field in versioned mode edit"}
		}
	}
	// Normalizing the metadata removes only known aliases. An edited field
	// must not uncover a stale alias or delete an unrelated extension.
	for _, field := range fields {
		alias := strings.ReplaceAll(field, "_", "-")
		if alias != field && coreauth.CanonicalCredentialMetadataKey(alias) == field {
			fields = append(fields, alias)
		}
	}
	return codex.WithFingerprintFileEdit(ctx, filepath.Join(dir, name), tag[1:len(tag)-1], fields), nil
}

// Called inside Manager.Modify's per-credential mutation gate.
func checkCodexFileVersion(dir, name string, match []string, current *coreauth.Auth) error {
	if dir == "" || isUnsafeAuthFileName(name) || !strings.HasSuffix(strings.ToLower(name), ".json") {
		return errCodexPanelConflict
	}
	path := filepath.Join(dir, name)
	if livePath := current.Attributes[coreauth.AttributePath]; livePath != "" && !sameAuthFilePath(path, livePath) {
		return errCodexPanelConflict
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return errCodexPanelConflict
	}
	if version := codexFileVersion(data, current); version == "" || strings.TrimSpace(match[0]) != configV8ETag(version) {
		return errCodexPanelConflict
	}
	return nil
}

// The panel only patches a leaf. Existing unconditioned clients can still
// upload a complete configuration, subject to the credential validator.
func applyCodexFileFields(current *coreauth.Auth, raw []byte, patch *sdkAuth.CredentialFieldPatch, conditional bool) error {
	touchesFingerprint := false
	for _, field := range patch.Paths() {
		if !isCodexFingerprintPath(field) {
			continue
		}
		touchesFingerprint = true
		if strings.HasPrefix(field, codexModeField+".") {
			return &codexPanelPatchError{message: "ambiguous codex_fingerprint.mode patch"}
		}
	}
	if touchesFingerprint && !unambiguousCodexFields(raw, true) {
		return &codexPanelPatchError{message: "duplicate credential fields"}
	}
	patch.Apply(current)
	current.UpdatedAt = time.Now()
	if conditional && !editableCodexFile(current.Metadata) {
		return errCodexPanelConflict
	}
	if touchesFingerprint {
		if err := codex.ValidateFingerprintMetadata(current.Metadata); err != nil {
			return &codexPanelPatchError{message: err.Error()}
		}
	}
	return nil
}

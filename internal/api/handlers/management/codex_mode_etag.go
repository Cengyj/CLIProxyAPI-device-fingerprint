package management

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

var errCodexCredentialChanged = errors.New("codex credential changed")

// An outer OAuth grant can use the ordinary channel even if SIWC is also present.
func hasCodexModeGrant(provider string, metadata map[string]any) bool {
	text := func(key string) string {
		raw, _ := metadata[key].(string)
		return strings.TrimSpace(raw)
	}
	if !strings.EqualFold(strings.TrimSpace(provider), "codex") || text("api_key") != "" || text("api-key") != "" {
		return false
	}
	switch strings.ToLower(text("auth_kind")) {
	case "", "oauth", "oauth2":
		return text("access_token") != "" || text("refresh_token") != ""
	default:
		return false
	}
}

func editableCodexGrant(current *coreauth.Auth) bool {
	return hasCodexModeGrant(current.Provider, current.Metadata) && !coreauth.CodexAuthUsesAPIKey(current)
}

// Inspect decoded top-level keys before a map can hide duplicate mode writes.
// Credential files use literal keys. Only the fields endpoint accepts dotted paths.
func validateCodexModeWrite(data []byte, patch bool) error {
	seen, seenName := false, false
	var errMode error
	ojson.GetBytesNoCopy(data, "@this").ForEach(func(key, value ojson.Result) bool {
		field := key.String()
		if patch {
			if field == "name" {
				if seenName {
					errMode = &authFileFieldPatchError{message: "duplicate name"}
					return false
				}
				seenName = true
			}
			field = strings.TrimSpace(field)
			if rootAuthFileField(field) == config.CodexConvergenceMetadataKey && field != config.CodexConvergenceMetadataKey {
				errMode = &authFileFieldPatchError{message: "codex_convergence_mode does not support nested fields"}
				return false
			}
		}
		if field != config.CodexConvergenceMetadataKey {
			return true
		}
		if seen {
			errMode = &authFileFieldPatchError{message: "duplicate codex_convergence_mode"}
			return false
		}
		seen = true
		if value.Type == ojson.Null {
			return true
		}
		if value.Type == ojson.String {
			if _, err := config.ParseCodexConvergenceMode(value.String()); err == nil {
				return true
			}
		}
		errMode = &authFileFieldPatchError{message: "codex_convergence_mode must be off, device, an empty string or null"}
		return false
	})
	return errMode
}

// A new ETag can reach the editor before the watcher loads the file. A mode
// edit persists the in-memory record, so comparing only its owner can lose
// unrelated fields, including a newly written disabled flag.
func codexModeFileMatches(file map[string]any, current *coreauth.Auth) bool {
	if !editableCodexGrant(current) {
		return false
	}
	live := maps.Clone(current.Metadata)
	coreauth.NormalizeCredentialMetadata(live)
	coreauth.NormalizeCredentialMetadata(file)
	live["disabled"] = current.Disabled
	if _, present := file["disabled"]; !present {
		file["disabled"] = false
	}
	diskJSON, errDisk := json.Marshal(file)
	liveJSON, errLive := json.Marshal(live)
	if errDisk != nil || errLive != nil {
		return false
	}
	if bytes.Equal(diskJSON, liveJSON) {
		return true
	}
	// The watcher may spell 1.0 as 1. Compare numbers exactly so a rounded
	// integer in an unrelated extension can never silently pass the guard.
	disk, memory := json.NewDecoder(bytes.NewReader(diskJSON)), json.NewDecoder(bytes.NewReader(liveJSON))
	disk.UseNumber()
	memory.UseNumber()
	for {
		a, errA := disk.Token()
		b, errB := memory.Token()
		if errA != nil || errB != nil {
			return errA == io.EOF && errB == io.EOF
		}
		if a == b {
			continue
		}
		x, okX := a.(json.Number)
		y, okY := b.(json.Number)
		if !okX || !okY {
			return false
		}
		left, okLeft := new(big.Rat).SetString(x.String())
		right, okRight := new(big.Rat).SetString(y.String())
		if !okLeft || !okRight || left.Cmp(right) != 0 {
			return false
		}
	}
}

func codexModeVersion(data []byte, current *coreauth.Auth) string {
	if !strings.EqualFold(strings.TrimSpace(ojson.GetBytesNoCopy(data, "type").String()), "codex") {
		return ""
	}
	var file map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&file); err != nil {
		return ""
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ""
	}
	provider, _ := file["type"].(string)
	if _, ok := file["auth_kind"].(string); !ok && file["auth_kind"] != nil {
		return ""
	}
	if !hasCodexModeGrant(provider, file) || (current != nil && !codexModeFileMatches(file, current)) {
		return ""
	}
	return fmt.Sprintf("codex-%x", sha256.Sum256(data))
}

func checkCodexModeVersion(dir, name string, match []string, current *coreauth.Auth) error {
	if isUnsafeAuthFileName(name) || !strings.HasSuffix(strings.ToLower(name), ".json") {
		return errCodexCredentialChanged
	}
	data, errRead := os.ReadFile(filepath.Join(dir, name))
	if errRead != nil {
		if os.IsNotExist(errRead) {
			return errCodexCredentialChanged
		}
		return errors.New("could not verify credential version")
	}
	if version := codexModeVersion(data, current); version == "" || !ifMatchSatisfied(match, version) {
		return errCodexCredentialChanged
	}
	return nil
}

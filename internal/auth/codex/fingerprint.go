package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

const FingerprintMetadataKey = "codex_fingerprint"
const FingerprintAlgorithmVersion = 1

// ErrFingerprintSeedRequired means that an enabled identity is not ready to send.
var ErrFingerprintSeedRequired = errors.New("Codex fingerprint seed is not provisioned")

var fingerprintNewSeed = uuid.NewRandom

// FingerprintSettings is a value snapshot. Seed must never be logged or exposed
// through diagnostics; Generation is a one-way identity compatibility tag.
type FingerprintSettings struct {
	Mode             config.CodexFingerprintMode
	IdentityProfile  string
	Seed             uuid.UUID
	InstallationID   string
	AlgorithmVersion int
	Generation       string
}

// ResolveFingerprintMode reads only mode settings. In particular, off does not
// validate, generate, repair, or otherwise maintain identity material.
func ResolveFingerprintMode(defaultMode config.CodexFingerprintMode, metadata map[string]any) (config.CodexFingerprintMode, error) {
	mode := config.CodexFingerprintOff
	if defaultMode != "" {
		parsed, errMode := config.ParseCodexFingerprintMode(string(defaultMode))
		if errMode != nil {
			return "", errMode
		}
		mode = parsed
	}
	raw, present := metadata[FingerprintMetadataKey]
	if !present || raw == nil {
		return mode, nil
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return "", fmt.Errorf("codex_fingerprint must be an object or null")
	}
	rawMode, present := object["mode"]
	if !present || rawMode == nil {
		return mode, nil
	}
	text, ok := rawMode.(string)
	if !ok {
		return "", fmt.Errorf("codex_fingerprint.mode must be a string or null")
	}
	return config.ParseCodexFingerprintMode(text)
}

// ResolveFingerprintSettings resolves a previously committed credential identity.
// This function performs no filesystem access and never invokes a random source.
func ResolveFingerprintSettings(defaultMode config.CodexFingerprintMode, metadata map[string]any) (FingerprintSettings, error) {
	mode, errMode := ResolveFingerprintMode(defaultMode, metadata)
	settings := FingerprintSettings{Mode: mode}
	if errMode != nil || !mode.Capabilities().Enabled {
		return settings, errMode
	}
	settings.AlgorithmVersion = FingerprintAlgorithmVersion
	object, _ := metadata[FingerprintMetadataKey].(map[string]any)
	if object == nil {
		return settings, ErrFingerprintSeedRequired
	}
	if raw, present := object["identity_profile"]; present {
		profile, ok := raw.(string)
		if !ok {
			return settings, fmt.Errorf("codex_fingerprint.identity_profile must be a string")
		}
		if err := config.ValidateCodexIdentityProfile(profile); err != nil {
			return settings, err
		}
		settings.IdentityProfile = profile
	}
	if rawVersion, present := object["algorithm_version"]; present {
		version, errVersion := fingerprintAlgorithmVersion(rawVersion)
		if errVersion != nil {
			return settings, errVersion
		}
		settings.AlgorithmVersion = version
	}
	if rawInstallation, present := object["installation_id"]; present {
		installation, ok := rawInstallation.(string)
		if !ok || !validFingerprintInstallationID(installation) {
			return settings, fmt.Errorf("codex_fingerprint.installation_id must be 1 to 256 visible ASCII header characters without surrounding whitespace")
		}
		settings.InstallationID = installation
	}
	rawSeed, present := object["seed"]
	if !present {
		return settings, ErrFingerprintSeedRequired
	}
	seed, ok := rawSeed.(string)
	if !ok {
		return settings, fmt.Errorf("codex_fingerprint.seed must be a canonical nonzero UUID string")
	}
	parsed, errSeed := uuid.Parse(seed)
	if errSeed != nil || parsed == uuid.Nil || parsed.String() != seed {
		return settings, fmt.Errorf("codex_fingerprint.seed must be a canonical lowercase nonzero UUID")
	}
	settings.Seed = parsed
	generation := sha256.New()
	_, _ = generation.Write([]byte("cliproxyapi:codex-fingerprint:identity:v1\x00"))
	_, _ = generation.Write(parsed[:])
	_, _ = generation.Write([]byte(settings.InstallationID))
	settings.Generation = hex.EncodeToString(generation.Sum(nil)[:16])
	return settings, nil
}

// ValidateFingerprintMetadata validates an explicitly written configuration,
// including dormant identity fields. Missing seeds are allowed for subsequent
// atomic initialization; execution's off fast path never calls this validator.
func ValidateFingerprintMetadata(metadata map[string]any) error {
	raw, present := metadata[FingerprintMetadataKey]
	if !present || raw == nil {
		return nil
	}
	if _, errMode := ResolveFingerprintMode(config.CodexFingerprintOff, metadata); errMode != nil {
		return errMode
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("codex_fingerprint must be an object or null")
	}
	validationObject := cloneStringAnyMap(object)
	validationObject["mode"] = "device"
	_, errValidate := ResolveFingerprintSettings(config.CodexFingerprintDevice, map[string]any{FingerprintMetadataKey: validationObject})
	if errors.Is(errValidate, ErrFingerprintSeedRequired) {
		return nil
	}
	return errValidate
}

func fingerprintAlgorithmVersion(raw any) (int, error) {
	valid := false
	switch value := raw.(type) {
	case int:
		valid = value == FingerprintAlgorithmVersion
	case int64:
		valid = value == FingerprintAlgorithmVersion
	case float64:
		valid = value == FingerprintAlgorithmVersion
	case json.Number:
		valid = value.String() == "1"
	}
	if !valid {
		return 0, fmt.Errorf("codex_fingerprint.algorithm_version must be integer 1")
	}
	return FingerprintAlgorithmVersion, nil
}

func validFingerprintInstallationID(value string) bool {
	if len(value) == 0 || len(value) > 256 || strings.TrimSpace(value) != value {
		return false
	}
	for _, c := range []byte(value) {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// InitializeFingerprintFile commits at most one identity under the same local
// process/file locks used for OAuth refresh. Remote stores must provision seed
// before publishing a credential; this file transaction is not distributed CAS.
func InitializeFingerprintFile(ctx context.Context, path string, defaultMode config.CodexFingerprintMode) (map[string]any, error) {
	var committed map[string]any
	errInitialize := WithFileLock(path, func() error {
		if ctx != nil {
			if errContext := ctx.Err(); errContext != nil {
				return errContext
			}
		}
		raw, errRead := os.ReadFile(path)
		if errRead != nil {
			return fmt.Errorf("read Codex fingerprint credential: %w", errRead)
		}
		var metadata map[string]any
		if errDecode := json.Unmarshal(raw, &metadata); errDecode != nil || metadata == nil {
			return fmt.Errorf("Codex fingerprint credential must be a JSON object")
		}
		if errCredential := validateFingerprintOAuthFile(metadata); errCredential != nil {
			return errCredential
		}
		_, errResolve := ResolveFingerprintSettings(defaultMode, metadata)
		if errResolve == nil {
			committed = metadata
			return nil
		}
		if !errors.Is(errResolve, ErrFingerprintSeedRequired) {
			return errResolve
		}
		info, errStat := os.Stat(path)
		if errStat != nil {
			return fmt.Errorf("stat Codex fingerprint credential: %w", errStat)
		}
		if info.Mode().Perm()&0o222 == 0 {
			return fmt.Errorf("Codex fingerprint credential is read-only; provision a canonical seed and algorithm_version=1 before enabling")
		}
		seed, errRandom := fingerprintNewSeed()
		if errRandom != nil {
			return fmt.Errorf("generate Codex fingerprint seed: %w", errRandom)
		}
		doc := ojson.NewDoc(raw)
		if errSet := doc.Set(FingerprintMetadataKey+".seed", seed.String()); errSet != nil {
			return fmt.Errorf("set Codex fingerprint seed: %w", errSet)
		}
		if errSet := doc.Set(FingerprintMetadataKey+".algorithm_version", FingerprintAlgorithmVersion); errSet != nil {
			return fmt.Errorf("set Codex fingerprint algorithm version: %w", errSet)
		}
		serialized := doc.Bytes()
		if errWrite := writeCredentialBytesAtomic(path, serialized); errWrite != nil {
			return fmt.Errorf("persist Codex fingerprint seed before sending: %w", errWrite)
		}
		if errDecode := json.Unmarshal(serialized, &committed); errDecode != nil {
			return fmt.Errorf("read committed Codex fingerprint identity: %w", errDecode)
		}
		return nil
	})
	return committed, errInitialize
}

// ResetFingerprintFile is the explicit local-file identity reset operation.
// A stale refresh or ordinary save cannot undo the committed new identity.
func ResetFingerprintFile(ctx context.Context, path string) error {
	return resetFingerprintFile(ctx, path, "")
}

// ResetFingerprintFileIfGeneration performs an operator reset only if the
// currently committed identity still matches the reviewed generation tag.
func ResetFingerprintFileIfGeneration(ctx context.Context, path, expectedGeneration string) error {
	if strings.TrimSpace(expectedGeneration) == "" {
		return fmt.Errorf("Codex fingerprint reset requires the expected identity generation")
	}
	return resetFingerprintFile(ctx, path, expectedGeneration)
}

// ReadFingerprintFileIdentity is an explicit operator inspection. It resolves
// dormant identity for reset review without changing mode or initializing seed.
func ReadFingerprintFileIdentity(path string) (FingerprintSettings, error) {
	raw, errRead := os.ReadFile(path)
	if errRead != nil {
		return FingerprintSettings{}, fmt.Errorf("read Codex fingerprint identity: %w", errRead)
	}
	var metadata map[string]any
	if errDecode := json.Unmarshal(raw, &metadata); errDecode != nil || metadata == nil {
		return FingerprintSettings{}, fmt.Errorf("Codex fingerprint credential must be a JSON object")
	}
	return fingerprintIdentityForInspection(metadata)
}

func fingerprintIdentityForInspection(metadata map[string]any) (FingerprintSettings, error) {
	if errCredential := validateFingerprintOAuthFile(metadata); errCredential != nil {
		return FingerprintSettings{}, errCredential
	}
	if errValidate := ValidateFingerprintMetadata(metadata); errValidate != nil {
		return FingerprintSettings{}, errValidate
	}
	mode, errMode := ResolveFingerprintMode(config.CodexFingerprintOff, metadata)
	if errMode != nil {
		return FingerprintSettings{}, errMode
	}
	object, _ := metadata[FingerprintMetadataKey].(map[string]any)
	activeObject := cloneStringAnyMap(object)
	if activeObject == nil {
		return FingerprintSettings{Mode: mode}, ErrFingerprintSeedRequired
	}
	activeObject["mode"] = "device"
	settings, errResolve := ResolveFingerprintSettings(config.CodexFingerprintDevice, map[string]any{FingerprintMetadataKey: activeObject})
	settings.Mode = mode
	return settings, errResolve
}

func validateFingerprintOAuthFile(metadata map[string]any) error {
	if provider, _ := metadata["type"].(string); !strings.EqualFold(strings.TrimSpace(provider), "codex") {
		return fmt.Errorf("Codex fingerprint identity requires a Codex OAuth credential file")
	}
	kind, _ := metadata["auth_kind"].(string)
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "apikey" || kind == "api_key" || kind == "api-key" {
		return fmt.Errorf("Codex fingerprint identity is not available for API-key credentials")
	}
	for _, key := range []string{"access_token", "refresh_token", "id_token"} {
		if value, _ := metadata[key].(string); strings.TrimSpace(value) != "" {
			return nil
		}
	}
	if siwc, _ := metadata["siwc"].(map[string]any); len(siwc) > 0 {
		return nil
	}
	return fmt.Errorf("Codex fingerprint identity requires OAuth credential material; provider=codex alone does not authorize API-key identity")
}

func resetFingerprintFile(ctx context.Context, path, expectedGeneration string) error {
	return WithFileLock(path, func() error {
		if ctx != nil {
			if errContext := ctx.Err(); errContext != nil {
				return errContext
			}
		}
		raw, errRead := os.ReadFile(path)
		if errRead != nil {
			return fmt.Errorf("read Codex fingerprint credential for reset: %w", errRead)
		}
		var metadata map[string]any
		if errDecode := json.Unmarshal(raw, &metadata); errDecode != nil || metadata == nil {
			return fmt.Errorf("Codex fingerprint credential must be a JSON object")
		}
		if errCredential := validateFingerprintOAuthFile(metadata); errCredential != nil {
			return errCredential
		}
		if expectedGeneration != "" {
			identity, errResolve := fingerprintIdentityForInspection(metadata)
			if errResolve != nil {
				return errResolve
			}
			if identity.Generation != expectedGeneration {
				return fmt.Errorf("Codex fingerprint identity changed; inspect the current generation before resetting")
			}
		}
		info, errStat := os.Stat(path)
		if errStat != nil {
			return fmt.Errorf("stat Codex fingerprint credential for reset: %w", errStat)
		}
		if info.Mode().Perm()&0o222 == 0 {
			return fmt.Errorf("Codex fingerprint reset requires a writable credential file")
		}
		seed, errRandom := fingerprintNewSeed()
		if errRandom != nil {
			return fmt.Errorf("generate replacement Codex fingerprint seed: %w", errRandom)
		}
		doc := ojson.NewDoc(raw)
		if errSet := doc.Set(FingerprintMetadataKey+".seed", seed.String()); errSet != nil {
			return errSet
		}
		if errSet := doc.Set(FingerprintMetadataKey+".algorithm_version", FingerprintAlgorithmVersion); errSet != nil {
			return errSet
		}
		return writeCredentialBytesAtomic(path, doc.Bytes())
	})
}

// preserveFingerprintSeed keeps identity material owned by the committed file.
// Ordinary saves may edit mode/installation settings, but seed rotation is an
// explicit locked reset operation, never an effect of a stale Auth snapshot.
func preserveFingerprintSeed(diskMap, incomingMap map[string]any) {
	disk, ok := diskMap[FingerprintMetadataKey].(map[string]any)
	if !ok {
		return
	}
	if _, present := disk["seed"]; !present {
		return
	}
	incomingValue, specified := incomingMap[FingerprintMetadataKey]
	if !specified {
		// A pre-feature or stale runtime snapshot has no configuration intent.
		// An explicit null/object still permits the documented inheritance reset.
		incomingMap[FingerprintMetadataKey] = cloneStringAnyMap(disk)
		return
	}
	incoming, _ := incomingValue.(map[string]any)
	merged := cloneStringAnyMap(incoming)
	if merged == nil {
		merged = make(map[string]any)
	}
	for _, key := range []string{"seed", "algorithm_version"} {
		if value, present := disk[key]; present {
			merged[key] = value
		} else {
			delete(merged, key)
		}
	}
	incomingMap[FingerprintMetadataKey] = merged
}

// PreserveFingerprintRuntimeConfiguration keeps operator configuration from
// disk when a request result or credential refresh saves an older snapshot.
// Configuration saves deliberately do not call this function. Credentials that
// have never configured fingerprinting retain their existing persistence path.
func PreserveFingerprintRuntimeConfiguration(diskMap, incomingMap map[string]any) error {
	_, onDisk := diskMap[FingerprintMetadataKey]
	_, incoming := incomingMap[FingerprintMetadataKey]
	if !onDisk && !incoming {
		return nil
	}
	if incomingMap == nil {
		return fmt.Errorf("Codex runtime persistence requires credential metadata")
	}
	if !unchangedFingerprintRuntimeConfiguration(diskMap[FingerprintMetadataKey], incomingMap[FingerprintMetadataKey]) {
		if errValidate := ValidateFingerprintMetadata(diskMap); errValidate != nil {
			return fmt.Errorf("preserve operator Codex fingerprint configuration: %w", errValidate)
		}
	}
	for _, key := range []string{FingerprintMetadataKey, "headers"} {
		if value, present := diskMap[key]; present {
			if object, ok := value.(map[string]any); ok {
				incomingMap[key] = cloneStringAnyMap(object)
			} else {
				incomingMap[key] = value
			}
		} else {
			delete(incomingMap, key)
		}
	}
	return nil
}

func unchangedFingerprintRuntimeConfiguration(disk, incoming any) bool {
	if reflect.DeepEqual(disk, incoming) {
		return true
	}
	diskObject, diskOK := disk.(map[string]any)
	incomingObject, incomingOK := incoming.(map[string]any)
	if !diskOK || !incomingOK || len(diskObject) != len(incomingObject) {
		return false
	}
	for key, diskValue := range diskObject {
		incomingValue, present := incomingObject[key]
		if !present {
			return false
		}
		if reflect.DeepEqual(diskValue, incomingValue) {
			continue
		}
		// JSON decoding and SDK construction can represent the same version
		// with different numeric types. No seed parsing or derivation is needed.
		if key == "algorithm_version" {
			_, errDisk := fingerprintAlgorithmVersion(diskValue)
			_, errIncoming := fingerprintAlgorithmVersion(incomingValue)
			if errDisk == nil && errIncoming == nil {
				continue
			}
		}
		return false
	}
	return true
}

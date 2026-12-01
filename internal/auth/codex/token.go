// Package codex provides authentication and token management functionality
// for OpenAI's Codex AI services. It handles OAuth2 token storage, serialization,
// and retrieval for maintaining authenticated sessions with the Codex API.
package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/MoeForge/moego/json"
	baseauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/misc"
	log "github.com/sirupsen/logrus"
)

// Entries are retained only while a transaction holds or waits for its lock.
// Credential paths may be short lived, so a process-wide cache would retain
// every deleted credential for the lifetime of the process.
var codexFileLocks = struct {
	sync.Mutex
	entries map[string]*codexFileLock
}{entries: make(map[string]*codexFileLock)}

type codexFileLock struct {
	mu   sync.Mutex
	refs int
}

func lockForFilePath(authFilePath string) func() {
	cleaned := canonicalLockPath(authFilePath)
	codexFileLocks.Lock()
	entry := codexFileLocks.entries[cleaned]
	if entry == nil {
		entry = &codexFileLock{}
		codexFileLocks.entries[cleaned] = entry
	}
	// Count waiting callers before releasing the table lock. The final release
	// cannot remove an entry which a caller has found but not yet locked.
	entry.refs++
	codexFileLocks.Unlock()
	entry.mu.Lock()
	return func() {
		codexFileLocks.Lock()
		entry.mu.Unlock()
		entry.refs--
		if entry.refs == 0 {
			delete(codexFileLocks.entries, cleaned)
		}
		codexFileLocks.Unlock()
	}
}

func canonicalLockPath(authFilePath string) string {
	cleaned := filepath.Clean(strings.TrimSpace(authFilePath))
	if abs, errAbs := filepath.Abs(cleaned); errAbs == nil && strings.TrimSpace(abs) != "" {
		cleaned = filepath.Clean(abs)
	}
	if real, errEval := filepath.EvalSymlinks(cleaned); errEval == nil && strings.TrimSpace(real) != "" {
		cleaned = filepath.Clean(real)
	} else if parent, errParent := filepath.EvalSymlinks(filepath.Dir(cleaned)); errParent == nil && strings.TrimSpace(parent) != "" {
		cleaned = filepath.Clean(filepath.Join(parent, filepath.Base(cleaned)))
	}
	return cleaned
}

// WithFileLock executes fn while holding both an in-process mutex and an inter-process lockfile for authFilePath.
func WithFileLock(authFilePath string, fn func() error) error {
	release := lockForFilePath(authFilePath)
	defer release()

	if errDir := os.MkdirAll(filepath.Dir(authFilePath), 0o700); errDir != nil {
		return fmt.Errorf("failed to create credential directory: %w", errDir)
	}
	releaseLockFile, errLock := acquireInterProcessLockFile(authFilePath)
	if errLock != nil {
		return errLock
	}
	defer releaseLockFile()

	return fn()
}

var syncTempCredentialFile = func(tmpFile *os.File) error {
	return tmpFile.Sync()
}

// WriteJSONFileAtomic writes data as JSON to authFilePath atomically via a temporary file in the same directory.
func WriteJSONFileAtomic(authFilePath string, data map[string]any) error {
	dir := filepath.Dir(authFilePath)
	tmpFile, errTmp := os.CreateTemp(dir, filepath.Base(authFilePath)+".tmp.*")
	if errTmp != nil {
		return fmt.Errorf("failed to create temp credential file: %w", errTmp)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if errChmod := tmpFile.Chmod(0o600); errChmod != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to chmod temp credential file: %w", errChmod)
	}
	raw, errMarshal := json.Marshal(data)
	if errMarshal != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to marshal token data: %w", errMarshal)
	}
	if _, errWrite := tmpFile.Write(raw); errWrite != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to write token to temp file: %w", errWrite)
	}
	if errSync := syncTempCredentialFile(tmpFile); errSync != nil {
		if errClose := tmpFile.Close(); errClose != nil {
			log.Errorf("codex token storage: close temp token file after sync error: %v", errClose)
		}
		return fmt.Errorf("failed to sync temp credential file: %w", errSync)
	}
	if errClose := tmpFile.Close(); errClose != nil {
		log.Errorf("codex token storage: close temp token file error: %v", errClose)
		return fmt.Errorf("failed to close temp credential file: %w", errClose)
	}
	if errRename := os.Rename(tmpPath, authFilePath); errRename != nil {
		return fmt.Errorf("failed to replace credential file: %w", errRename)
	}
	cleanupTmp = false
	return nil
}

var codexOuterCredentialKeys = append([]string{
	"id_token",
	"access_token",
	"refresh_token",
	"account_id",
	"chatgpt_user_id",
	"chatgpt_plan_type",
	"last_refresh",
	"lastRefresh",
	"last_refreshed_at",
	"lastRefreshedAt",
	"email",
	"plan_type",
	"plan_type_defaulted",
}, baseauth.CredentialExpirationMetadataKeys()...)

func cloneStringAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		switch typed := v.(type) {
		case map[string]any:
			dst[k] = cloneStringAnyMap(typed)
		case []string:
			s := make([]string, len(typed))
			copy(s, typed)
			dst[k] = s
		case []any:
			s := make([]any, len(typed))
			copy(s, typed)
			dst[k] = s
		default:
			dst[k] = v
		}
	}
	return dst
}

// MergeWithDiskMap preserves disk credentials when saving a non-refresh snapshot.
// Explicit login replacements and refresh patches are handled separately.
func MergeWithDiskMap(diskMap, incomingMap map[string]any) map[string]any {
	merged := cloneStringAnyMap(diskMap)
	if merged == nil {
		merged = make(map[string]any)
	}
	for key, value := range incomingMap {
		if value == nil {
			continue
		}
		if key == "siwc" || key == "use_siwc" {
			if _, exists := diskMap[key]; exists {
				continue
			}
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			if _, exists := diskMap[key]; exists {
				continue
			}
		}
		merged[key] = value
	}
	if len(diskMap) > 0 {
		replaceOuterCredential(merged, diskMap)
	}
	if _, exists := diskMap["siwc"]; !exists && len(diskMap) > 0 {
		delete(merged, "siwc")
	}
	return merged
}

func replaceOuterCredential(target, source map[string]any) {
	for _, key := range codexOuterCredentialKeys {
		if value, exists := source[key]; exists {
			target[key] = value
		} else {
			delete(target, key)
		}
	}
	ReplaceExpirationFields(target, source)
}

func hasDiskOAuthOuter(diskMap map[string]any) bool {
	if len(diskMap) == 0 {
		return false
	}
	if rt, ok := diskMap["refresh_token"].(string); ok && strings.TrimSpace(rt) != "" {
		return true
	}
	// Historically any nonblank canonical string marks a disk-owned grant.
	if stamp, _ := diskMap["last_refresh"].(string); strings.TrimSpace(stamp) != "" {
		return true
	}
	for _, key := range RefreshTimeMetadataKeys() {
		if ts, known := baseauth.ParseCredentialTime(diskMap[key]); known {
			return !ts.IsZero()
		}
	}
	return false
}

// MergeCodexCredentialsFromDisk protects disk credentials during configuration
// saves while allowing intentional changes or deletions of non-credential settings.
func MergeCodexCredentialsFromDisk(diskMap, incomingMetadata map[string]any) map[string]any {
	return mergeCodexSettings(diskMap, incomingMetadata, hasDiskOAuthOuter(diskMap))
}

func mergeCodexSettings(diskMap, incomingMetadata map[string]any, keepDiskOuter bool) map[string]any {
	merged := cloneStringAnyMap(incomingMetadata)
	if merged == nil {
		merged = make(map[string]any)
	}
	if keepDiskOuter {
		replaceOuterCredential(merged, diskMap)
	} else {
		mergeAccessOnlyOuter(merged, diskMap)
	}
	if value, exists := diskMap["siwc"]; exists {
		if siwcMap, ok := value.(map[string]any); ok {
			merged["siwc"] = cloneStringAnyMap(siwcMap)
		} else {
			merged["siwc"] = value
		}
	} else if len(diskMap) > 0 {
		delete(merged, "siwc")
	}
	if value, exists := diskMap["use_siwc"]; exists {
		if _, specified := incomingMetadata["use_siwc"]; !specified {
			merged["use_siwc"] = value
		}
	}
	return merged
}

// Legacy metadata-only saves can replace an access-only grant. Sparse settings
// updates can borrow its fields while the selected bearer and subject agree.
func mergeAccessOnlyOuter(incoming, disk map[string]any) {
	text := func(value any) string {
		s, _ := value.(string)
		return strings.TrimSpace(s)
	}
	access, diskAccess := text(incoming["access_token"]), text(disk["access_token"])
	firstBearer := access != "" && diskAccess == ""
	replaceBearer := access != "" && diskAccess != "" && access != diskAccess
	rawAccount, hasAccount := incoming["account_id"]
	account := text(rawAccount)
	token, member := text(incoming["id_token"]), text(incoming["chatgpt_user_id"])
	diskAccount, diskToken := text(disk["account_id"]), text(disk["id_token"])
	var bearer JWTSubject
	if firstBearer || token != "" && (replaceBearer || token != diskToken) {
		chosenAccess := access
		if chosenAccess == "" {
			chosenAccess = diskAccess
		}
		bearer, _ = ParseJWTSubject(chosenAccess)
	}
	conflicts := func(account, member string) bool {
		return bearer.Account != "" && account != "" && bearer.Account != account ||
			bearer.User != "" && member != "" && bearer.User != member
	}
	// A first bearer can complete a partially populated legacy file. Keep
	// its existing hints only while their known account and member agree.
	var displacedDisk bool
	if firstBearer && (bearer.Account != "" || bearer.User != "") {
		displacedDisk = conflicts(diskAccount, text(disk["chatgpt_user_id"]))
		if !displacedDisk && diskToken != "" {
			previous, _ := ParseJWTSubject(diskToken)
			displacedDisk = conflicts(previous.Account, previous.User)
		}
	}
	plan, hasPlan := incoming["plan_type"]
	claimPlan, hasClaimPlan := incoming["chatgpt_plan_type"]
	planSupplied := hasPlan || hasClaimPlan
	if !hasPlan {
		plan = claimPlan
		if explicit := text(plan); explicit != "" {
			incoming["plan_type"] = explicit
		}
	}
	replaceIdentity := replaceBearer || displacedDisk ||
		(hasAccount && (account == "" || account != diskAccount)) ||
		(token != "" && token != diskToken) ||
		(member != "" && member != text(disk["chatgpt_user_id"]))
	if !replaceBearer {
		for _, key := range codexOuterCredentialKeys {
			old, exists := disk[key]
			if !exists {
				continue
			}
			current, present := incoming[key]
			switch key {
			case "plan_type", "chatgpt_plan_type", "plan_type_defaulted":
				// A plan, its claim alias and its provenance belong to one update.
				if !present && !replaceIdentity && !planSupplied {
					incoming[key] = old
				}
			case "id_token", "account_id", "chatgpt_user_id":
				if !present && !replaceIdentity {
					incoming[key] = old
				}
			default:
				s, isString := current.(string)
				if current == nil || (isString && strings.TrimSpace(s) == "") {
					incoming[key] = old
				}
			}
		}
	}
	if !replaceIdentity {
		if planSupplied && text(plan) == "" {
			// An explicit clear must survive a cold load with the same old ID token.
			incoming["plan_type"] = DefaultPlanType
			incoming["plan_type_defaulted"] = true
			incoming["chatgpt_plan_type"] = ""
		}
		return
	}
	_, hadAccount := disk["account_id"]
	_, hadMember := disk["chatgpt_user_id"]
	_, hadToken := disk["id_token"]
	hadIdentity := hadAccount || hadMember || hadToken
	claimAccount, claimMember := "", ""
	if token != "" && (hadIdentity || bearer.Account != "" || bearer.User != "") {
		if claims, err := ParseJWTToken(token); err == nil {
			claimAccount = strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID)
			claimMember = strings.TrimSpace(claims.CodexAuthInfo.ChatgptUserID)
		}
		repeated := token == diskToken
		displaced := false
		if hasAccount && account == "" {
			// A reissued ID token can still name the explicitly cleared workspace.
			previousAccount := diskAccount
			if previousAccount == "" && !repeated {
				previous, _ := ParseJWTSubject(diskToken)
				previousAccount = previous.Account
			}
			displaced = repeated || claimAccount != "" && claimAccount == previousAccount
		}
		// A reissued ID token may still describe the previous member. A
		// newly selected pair can be checked even if the file had no hints.
		if displaced || conflicts(claimAccount, claimMember) {
			incoming["id_token"] = nil
			claimAccount, claimMember = "", ""
		}
	}
	// Emit missing-field markers only when the record has identity history
	// that a warm resolver could recover.
	if !hadIdentity {
		return
	}
	if !hasAccount && claimAccount != "" && claimAccount == diskAccount {
		// Preserve an established account header confirmed by the new token.
		incoming["account_id"] = claimAccount
	}
	if account == "" && claimAccount == "" {
		if !hasAccount {
			incoming["account_id"] = nil
		}
		if _, present := incoming["id_token"]; !present {
			incoming["id_token"] = nil
		}
	}
	foreignToken := account != "" && claimAccount != "" && claimAccount != account
	if _, present := incoming["chatgpt_user_id"]; !present && (claimMember == "" || foreignToken) {
		incoming["chatgpt_user_id"] = nil
	}
}

// CodexTokenStorage stores OAuth2 token information for OpenAI Codex API authentication.
// It maintains compatibility with the existing auth system while adding Codex-specific fields
// for managing access tokens, refresh tokens, and user account information.
type CodexTokenStorage struct {
	// IDToken is the JWT ID token containing user claims and identity information.
	IDToken string `json:"id_token"`
	// AccessToken is the OAuth2 access token used for authenticating API requests.
	AccessToken string `json:"access_token"`
	// RefreshToken is used to obtain new access tokens when the current one expires.
	RefreshToken string `json:"refresh_token"`
	// AccountID is the OpenAI account identifier associated with this token.
	AccountID string `json:"account_id"`
	// LastRefresh is the timestamp of the last token refresh operation.
	LastRefresh string `json:"last_refresh"`
	// Email is the OpenAI account email address associated with this token.
	Email string `json:"email"`
	// Type indicates the authentication provider type, always "codex" for this storage.
	Type string `json:"type"`
	// Expire is the timestamp when the current access token expires.
	Expire string `json:"expired"`
	// PlanType indicates the ChatGPT subscription plan type, defaults to "free" if not present.
	PlanType string `json:"plan_type,omitempty"`
	// PlanTypeDefaulted distinguishes an absent claim from an explicit free plan.
	PlanTypeDefaulted bool `json:"plan_type_defaulted"`
	// UseSIWC controls whether API requests use the Sign in with ChatGPT (SIWC) credential section.
	UseSIWC *bool `json:"use_siwc,omitempty"`
	// SIWC holds the Sign in with ChatGPT OAuth credential fields.
	SIWC map[string]any `json:"siwc,omitempty"`

	// ReplaceCredentials permits an explicit login to replace existing outer tokens.
	ReplaceCredentials bool `json:"-"`
	// RefreshPatch updates only refreshed partitions during a direct storage save.
	RefreshPatch *CredentialRefreshPatch `json:"-"`
	// ExistingFilePath protects the original source while allowing explicit copies.
	ExistingFilePath string `json:"-"`

	// Metadata holds arbitrary key-value pairs injected via hooks.
	// It is not exported to JSON directly to allow flattening during serialization.
	Metadata map[string]any `json:"-"`
}

// SetMetadata allows external callers to inject metadata into the storage before saving.
func (ts *CodexTokenStorage) SetMetadata(meta map[string]any) {
	ts.Metadata = meta
}

// WithMetadataSnapshot returns independent storage for an accepted credential
// snapshot, including explicit clears and legacy fields carried in metadata.
func (ts *CodexTokenStorage) WithMetadataSnapshot(metadata map[string]any) *CodexTokenStorage {
	if ts == nil {
		return nil
	}
	metadata = cloneStringAnyMap(metadata)
	text := func(key string) string {
		value, _ := metadata[key].(string)
		return value
	}
	snapshot := &CodexTokenStorage{
		IDToken: text("id_token"), AccessToken: text("access_token"), RefreshToken: text("refresh_token"),
		AccountID: text("account_id"), LastRefresh: text("last_refresh"), Email: text("email"),
		Type: text("type"), Expire: text("expired"), PlanType: text("plan_type"),
		ReplaceCredentials: ts.ReplaceCredentials, RefreshPatch: ts.RefreshPatch,
		ExistingFilePath: ts.ExistingFilePath, Metadata: metadata,
	}
	snapshot.PlanTypeDefaulted, _ = metadata["plan_type_defaulted"].(bool)
	if useSIWC, ok := metadata["use_siwc"].(bool); ok {
		snapshot.UseSIWC = &useSIWC
	}
	if siwc, ok := metadata["siwc"].(map[string]any); ok {
		snapshot.SIWC = cloneStringAnyMap(siwc)
	}
	return snapshot
}

// SaveTokenToFile serializes the Codex token storage to a JSON file under a per-file and inter-process lock,
// reading and merging any existing JSON on disk before atomically replacing the file.
func (ts *CodexTokenStorage) SaveTokenToFile(authFilePath string) error {
	misc.LogSavingCredentials(authFilePath)
	ts.Type = "codex"

	return WithFileLock(authFilePath, func() error {
		requireExisting := ts.ExistingFilePath != "" && canonicalLockPath(ts.ExistingFilePath) == canonicalLockPath(authFilePath)
		encoded, errEncode := json.Marshal(ts)
		if errEncode != nil {
			return fmt.Errorf("failed to encode credential metadata: %w", errEncode)
		}
		data, errDecode := DecodeFileMetadata(encoded)
		if errDecode != nil {
			return fmt.Errorf("failed to decode credential metadata: %w", errDecode)
		}
		for key, value := range ts.Metadata {
			data[key] = value
		}

		existingBytes, errRead := os.ReadFile(authFilePath)
		if errRead != nil && !os.IsNotExist(errRead) {
			return fmt.Errorf("failed to read existing credentials: %w", errRead)
		}
		if os.IsNotExist(errRead) && (requireExisting || ts.RefreshPatch.RequiresExistingFile(authFilePath)) {
			return fmt.Errorf("credential source removed: %w", errRead)
		}
		if errRead == nil {
			diskMap, errUnmarshal := DecodeFileMetadata(existingBytes)
			if errUnmarshal != nil || diskMap == nil {
				return fmt.Errorf("invalid existing credential JSON")
			}
			if requireExisting && len(diskMap) == 0 {
				return fmt.Errorf("empty existing credential JSON")
			}
			if ts.RefreshPatch != nil {
				return WriteJSONFileAtomic(authFilePath, ts.RefreshPatch.Apply(diskMap))
			}
			if ts.Metadata != nil && !ts.ReplaceCredentials && len(diskMap) > 0 {
				// Typed configuration saves take deletions from memory and the entire outer grant from disk.
				data = mergeCodexSettings(diskMap, data, true)
			} else {
				merged := MergeWithDiskMap(diskMap, data)
				if ts.ReplaceCredentials {
					replaceOuterCredential(merged, data)
				}
				data = merged
			}
		}

		return WriteJSONFileAtomic(authFilePath, data)
	})
}

package auth

import (
	"reflect"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// BindCodexFileSource records a Codex OAuth file observed by the credential
// loader. Data must be the bytes read or explicitly imported at that boundary.
// A serialized Auth, a filename, and a generic Store.Save do not convey this
// provenance. Only new observations can establish it.
func (a *Auth) BindCodexFileSource(path string, data []byte) {
	if a == nil || a.codexFileDone != nil {
		return
	}
	a.codexFileSource = false
	if strings.TrimSpace(path) == "" || !a.codexFileOAuth() || !ojson.ValidBytes(data) {
		return
	}
	source := ojson.ParseBytes(data)
	// Walk the actual file members. A map or path lookup can hide another
	// occurrence of a credential field, including an escaped spelling.
	seen := make(map[string]bool)
	valid, grant := true, false
	source.ForEach(func(key, value ojson.Result) bool {
		name := key.Str
		switch name {
		case "type":
			valid = strings.EqualFold(strings.TrimSpace(value.Str), "codex")
		case AttributeAPIKey, "api-key":
			valid = strings.TrimSpace(value.String()) == ""
		case AttributeAuthKind, "auth-kind":
			kind := strings.TrimSpace(value.String())
			valid = kind == "" || normalizeAuthKind(kind) == AuthKindOAuth
		case "access_token", "id_token", "refresh_token":
			grant = grant || strings.TrimSpace(value.Str) != ""
		case "siwc":
			var foundAccess bool
			value.ForEach(func(field, token ojson.Result) bool {
				if field.Str == "access_token" {
					valid = !foundAccess
					foundAccess = true
					grant = grant || strings.TrimSpace(token.Str) != ""
				}
				return valid
			})
		default:
			return true
		}
		valid = valid && !seen[name]
		seen[name] = true
		return valid
	})
	a.codexFileSource = valid && seen["type"] && grant
}

func (a *Auth) codexFileOAuth() bool {
	if a == nil || !strings.EqualFold(strings.TrimSpace(a.Provider), "codex") {
		return false
	}
	if provider := authMetadataString(a, "type"); provider != "" && !strings.EqualFold(provider, "codex") {
		return false
	}
	switch a.AuthSourceKind() {
	case AuthSourceConfig, AuthSourceMemory:
		return false
	}
	source := authAttribute(a, AttributeSource)
	sourcePrefix, _, _ := strings.Cut(source, ":")
	if strings.EqualFold(sourcePrefix, AuthSourceConfig) || strings.EqualFold(source, AuthSourceMemory) ||
		strings.EqualFold(source, "runtime") || strings.EqualFold(source, "runtime_only") {
		return false
	}
	for _, key := range [...]string{AttributeAPIKey, "api-key"} {
		if authAttribute(a, key) != "" || authMetadataString(a, key) != "" {
			return false
		}
	}
	// AuthKind gives active SIWC priority. An explicit conflicting key kind
	// still excludes the record even when it also carries a nested SIWC grant.
	for _, key := range [...]string{AttributeAuthKind, "auth-kind"} {
		for _, kind := range [...]string{authAttribute(a, key), authMetadataString(a, key)} {
			if kind != "" && normalizeAuthKind(kind) != AuthKindOAuth {
				return false
			}
		}
	}
	if a.AuthKind() != AuthKindOAuth {
		return false
	}
	for _, key := range [...]string{"access_token", "id_token", "refresh_token"} {
		if authMetadataString(a, key) != "" {
			return true
		}
	}
	siwc, _ := a.Metadata["siwc"].(map[string]any)
	bearer, _ := siwc["access_token"].(string)
	return strings.TrimSpace(bearer) != ""
}

// IsActiveCodexFileCredential gates Codex fingerprint processing. Clones of
// file-backed credentials share revocation with their published registration.
func (a *Auth) IsActiveCodexFileCredential() bool {
	if a == nil || !a.codexFileSource || a.Disabled || a.Status == StatusDisabled || a.codexFileRetired() {
		return false
	}
	disabled, _ := a.Metadata["disabled"].(bool)
	return !disabled && a.codexFileOAuth()
}

// CodexFileCredentialDone closes when a published file credential is retired.
// A fresh file observation has no manager registration and returns nil.
func (a *Auth) CodexFileCredentialDone() <-chan struct{} {
	if a == nil || !a.codexFileSource {
		return nil
	}
	return a.codexFileDone
}

// CodexFileCredentialScope identifies one published file lifetime for private
// cache ownership. It is never persisted or used as a public fingerprint.
func (a *Auth) CodexFileCredentialScope() string {
	if a == nil || !a.codexFileSource {
		return ""
	}
	return a.codexFileScope
}

// CodexFileCredentialRegistrationScope namespaces installation hint recovery
// across Managers while allowing partial updates within one registration.
func (a *Auth) CodexFileCredentialRegistrationScope() string {
	if a == nil || !a.codexFileSource || a.codexFileRegistration == nil {
		return ""
	}
	return *a.codexFileRegistration
}

// IsRetiredCodexFileCredential reports that a manager withdrew this snapshot.
func (a *Auth) IsRetiredCodexFileCredential() bool {
	return a != nil && a.codexFileSource && a.codexFileRetired() && a.codexFileOAuth()
}

func (a *Auth) codexFileRetired() bool {
	select {
	case <-a.codexFileDone:
		return true
	default:
		return false
	}
}

// A refresh belongs to the file lifetime that selected it. Callers without a
// published file snapshot retain their previous behavior.
func matchesCodexFileLifetime(expected, current *Auth) bool {
	return expected == nil || !expected.codexFileSource || expected.codexFileDone == nil ||
		current != nil && current.codexFileDone == expected.codexFileDone && !expected.codexFileRetired()
}

func isStaleCodexFileResult(result Result, current *Auth) bool {
	return result.codexFileDone != nil && current != nil &&
		(result.codexFileDone != current.CodexFileCredentialDone() || current.codexFileRetired())
}

func codexFileSettingsChanged(previous, next *Auth) bool {
	if !previous.codexFileSource || !next.codexFileSource {
		return false
	}
	if previous.CredentialVersion != next.CredentialVersion || codexFileIdentityChanged(previous, next) {
		return true
	}
	return codexFileFieldsChanged(previous, next, "codex_device_fingerprint", "codex_installation_id")
}

func codexFileIdentityChanged(previous, next *Auth) bool {
	return codexFileFieldsChanged(previous, next, "account_id", "chatgpt_user_id", "plan_type", "chatgpt_plan_type", "plan_type_defaulted", "use_siwc")
}

func codexFileFieldsChanged(previous, next *Auth, keys ...string) bool {
	for _, key := range keys {
		if !reflect.DeepEqual(previous.Metadata[key], next.Metadata[key]) ||
			codexFileAttributeOverride(previous, key) != codexFileAttributeOverride(next, key) {
			return true
		}
	}
	return false
}

// A completed token rotation must survive a concurrent mode or disabled-state
// edit. It may merge only while the registration and selected grant identity
// still match; this does not authorize retrying the retired request.
func canMergeCodexFileRefresh(expected, current *Auth) bool {
	return sameCodexFileRegistration(expected, current) &&
		expected.CredentialVersion == current.CredentialVersion && !CredentialsChanged(expected, current) &&
		!codexFileIdentityChanged(expected, current)
}

func sameCodexFileRegistration(expected, current *Auth) bool {
	return expected != nil && current != nil && expected.codexFileRegistration != nil &&
		expected.codexFileRegistration == current.codexFileRegistration && current.codexFileSource &&
		current.codexFileOAuth() && !current.codexFileRetired()
}

// Retain independently valid token rotations after the other partition changed.
// The old refresh's other state (including errors, disabled status and runtime
// data) cannot be copied to the replacement identity. The filtered patch also
// travels through the file store so a later save cannot reapply dropped fields.
func mergeableCodexFileRefresh(expected, current, updated *Auth) *Auth {
	if !sameCodexFileRegistration(expected, current) || updated == nil || updated.CodexRefreshPatch == nil {
		return nil
	}
	patch := updated.CodexRefreshPatch
	outerIdentityMatches := !codexFileFieldsChanged(expected, current, "account_id", "chatgpt_user_id", "plan_type", "chatgpt_plan_type", "plan_type_defaulted")
	outer := outerIdentityMatches && patch.CanApplyOuterTo(current.Metadata)
	siwc := patch.CanApplySIWCTo(current.Metadata)
	if !outer && !siwc {
		return nil
	}
	expectedSIWC, _ := expected.Metadata["siwc"].(map[string]any)
	currentSIWC, _ := current.Metadata["siwc"].(map[string]any)
	// A failed partition is still meaningful only if its complete original
	// credential identity remains current, even when token text is unchanged.
	retainOuter := outer || outerIdentityMatches && codex.SameOuterCredentialSnapshot(expected.Metadata, current.Metadata)
	retainSIWC := siwc || codex.SameSIWCCredentialSnapshot(expectedSIWC, currentSIWC)
	filtered := current.Clone()
	filtered.CodexRefreshPatch = patch.RetainPartitions(retainOuter, retainSIWC)
	filtered.Metadata = filtered.CodexRefreshPatch.Apply(current.Metadata)
	if updated.LastRefreshedAt.After(filtered.LastRefreshedAt) {
		filtered.LastRefreshedAt = updated.LastRefreshedAt
	}
	return filtered
}

// The file-store reader, post-save synchronization and watcher project
// different subsets of canonical identity metadata into Attributes. A copy of
// the same file field does not replace the subject of an existing socket.
func codexFileAttributeOverride(a *Auth, key string) string {
	value := authAttribute(a, key)
	if value == "" {
		return ""
	}
	switch key {
	case "account_id", "chatgpt_user_id":
		// Canonical metadata, including an explicit clear, owns these fields.
		if _, present := a.Metadata[key]; present {
			return ""
		}
	case "plan_type", "chatgpt_plan_type":
		if value == authMetadataString(a, key) {
			// The plan's default marker belongs to its source. An explicit
			// free override can differ from defaulted free in metadata.
			defaulted, _ := a.Metadata["plan_type_defaulted"].(bool)
			if key != "plan_type" || !strings.EqualFold(value, "free") ||
				defaulted == strings.EqualFold(authAttribute(a, "plan_type_defaulted"), "true") {
				return ""
			}
		}
	case "plan_type_defaulted":
		defaulted, _ := a.Metadata[key].(bool)
		if defaulted == strings.EqualFold(value, "true") {
			return ""
		}
	}
	return value
}

// Called under the owning manager's mutation lock. Closing the channel frees
// the manager immediately; a late snapshot or socket retains no manager/token.
func (a *Auth) retireCodexFileCredential() {
	if a != nil && a.codexFileDone != nil && !a.codexFileRetired() {
		close(a.codexFileDone)
	}
}

// publishCodexFileCredential attaches a fresh lifetime for a new registration
// or replacement. A retired snapshot cannot establish a new lifetime.
func (a *Auth) publishCodexFileCredential(previous *Auth, replace, register bool) {
	if !a.codexFileSource || !a.codexFileOAuth() {
		previous.retireCodexFileCredential()
		a.codexFileSource = false
		a.codexFileDone = nil
		a.codexFileRegistration = nil
		a.codexFileScope = ""
		// An API key can replace file OAuth without advancing the epoch.
		// Retain the old closed handle solely for scoped socket cleanup.
		// Execution eligibility and CodexFileCredentialDone exclude it.
		if previous != nil && previous.codexFileDone != nil && previous.RegistrationEpoch == a.RegistrationEpoch && strings.EqualFold(strings.TrimSpace(a.Provider), "codex") {
			a.codexFileDone = previous.codexFileDone
		}
		return
	}
	if a.codexFileRetired() {
		previous.retireCodexFileCredential()
		return
	}
	if !replace && previous != nil && previous.codexFileDone != nil && !previous.codexFileRetired() &&
		previous.IsActiveCodexFileCredential() == a.IsActiveCodexFileCredential() {
		a.codexFileDone = previous.codexFileDone
		a.codexFileRegistration = previous.codexFileRegistration
		a.codexFileScope = previous.codexFileScope
		return
	}
	previous.retireCodexFileCredential()
	a.codexFileDone = make(chan struct{})
	a.codexFileScope = uuid.NewString()
	if register || previous == nil || previous.codexFileRegistration == nil {
		scope := a.codexFileScope
		a.codexFileRegistration = &scope
	} else {
		a.codexFileRegistration = previous.codexFileRegistration
	}
}

// CodexDeviceFingerprintMode resolves the shared runtime policy before projection
// or lifetime invalidation. Invalid values remain inactive without rewriting them.
func CodexDeviceFingerprintMode(cfg *config.Config, a *Auth) (string, bool) {
	const key = "codex_device_fingerprint"
	raw := ""
	if a != nil {
		raw = strings.TrimSpace(a.Attributes[key])
		if raw == "" {
			if value, present := a.Metadata[key]; present && value != nil {
				mode, ok := value.(string)
				if !ok {
					return "off", false
				}
				raw = strings.TrimSpace(mode)
			}
		}
	}
	if raw == "" && cfg != nil {
		raw = cfg.Codex.DeviceFingerprintMode
	}
	return config.ParseCodexDeviceFingerprintMode(raw)
}

// Called with the whole-store mutation barrier and m.mu held. Mode edits revoke
// dispatch rights, but preserve registration and grant versions for late saves.
func (m *Manager) renewCodexConfigLifetimesLocked(before, after *config.Config) {
	for id, current := range m.auths {
		if !current.IsActiveCodexFileCredential() {
			continue
		}
		oldMode, _ := CodexDeviceFingerprintMode(before, current)
		newMode, _ := CodexDeviceFingerprintMode(after, current)
		if oldMode == newMode {
			continue
		}
		next := current.Clone()
		next.codexFileDone = nil
		next.publishCodexFileCredential(current, true, false)
		next.Generation++
		m.auths[id] = next
		m.notifyAuthChangeLocked(id)
		if m.scheduler != nil {
			m.scheduler.upsertAuth(next.Clone())
		}
	}
}

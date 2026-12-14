package store

import cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"

// CodexFingerprintSourceKind keeps the authoritative backend distinct from
// the local mirror used by file watchers. It does not assert distributed CAS.
func (*PostgresStore) CodexFingerprintSourceKind() string {
	return cliproxyauth.AuthSourcePostgres
}

// CodexFingerprintSourceKind requires a preprovisioned identity for Git stores.
func (*GitTokenStore) CodexFingerprintSourceKind() string {
	return cliproxyauth.AuthSourceGit
}

// CodexFingerprintSourceKind requires a preprovisioned identity for object stores.
func (*ObjectTokenStore) CodexFingerprintSourceKind() string {
	return cliproxyauth.AuthSourceObjectStore
}

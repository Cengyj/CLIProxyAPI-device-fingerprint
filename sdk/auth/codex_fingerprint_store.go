package auth

import cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"

// CodexFingerprintSourceKind opts the authoritative local store into locked
// file initialization. Remote mirrors must not advertise this capability.
func (*FileTokenStore) CodexFingerprintSourceKind() string {
	return cliproxyauth.AuthSourceFile
}

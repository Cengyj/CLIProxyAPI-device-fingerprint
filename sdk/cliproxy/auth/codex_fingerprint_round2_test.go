package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFingerprintRound2VerificationScopeGates(t *testing.T) {
	for _, test := range []struct {
		name string
		mode config.CodexFingerprintMode
		edit func(*Auth)
	}{
		{name: "default-off"},
		{name: "explicit-off", mode: config.CodexFingerprintOff},
		{name: "credential-off-with-dormant-identity", mode: config.CodexFingerprintFull, edit: func(auth *Auth) {
			auth.Metadata["codex_fingerprint"] = map[string]any{"mode": "off", "seed": "malformed-dormant-seed"}
		}},
		{name: "api-key", mode: config.CodexFingerprintFull, edit: func(auth *Auth) {
			auth.Attributes[AttributeAuthKind] = AuthKindAPIKey
			auth.Attributes[AttributeAPIKey] = "synthetic-key"
		}},
		{name: "other-provider", mode: config.CodexFingerprintFull, edit: func(auth *Auth) { auth.Provider = "claude" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager := NewManager(nil, nil, nil)
			manager.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: test.mode}}})
			auth := codexFingerprintSDKAuth("")
			if test.edit != nil {
				test.edit(auth)
			}
			original := t.Context()
			if got := manager.withIsolatedCodexFingerprintExecution(original, auth); got != original || core.CodexFingerprintOperationFromContext(got) != nil {
				t.Fatal("disabled verification allocated fingerprint operation state")
			}
			previous := core.WithCodexFingerprintOperation(original, &core.CodexFingerprintOperation{})
			if got := manager.withIsolatedCodexFingerprintExecution(previous, auth); core.CodexFingerprintOperationFromContext(got) != nil {
				t.Fatal("disabled verification retained a caller's prior active operation")
			}
		})
	}
}

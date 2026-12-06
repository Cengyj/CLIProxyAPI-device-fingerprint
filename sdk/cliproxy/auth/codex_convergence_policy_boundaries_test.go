package auth

import (
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConvergenceCredentialPolicyAtManagerBoundaries(t *testing.T) {
	for _, tc := range []struct {
		value  string
		mode   config.CodexConvergenceMode
		source string
	}{
		{"off", config.CodexConvergenceOff, "credential"},
		{" DEVICE ", config.CodexConvergenceDevice, "credential"},
		{"session", config.CodexConvergenceOff, "invalid_credential_policy"},
		{" FULL ", config.CodexConvergenceOff, "invalid_credential_policy"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			manager := NewManager(nil, nil, nil)
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
			manager.SetConfig(cfg)
			original := &Auth{ID: "same-file.json", Provider: "codex", Metadata: map[string]any{
				"account_id": "account-a", "chatgpt_user_id": "user-a", "access_token": "token-a",
				"client_id": "client-a", "priority": 7, "weight": 3, config.CodexConvergenceMetadataKey: tc.value,
			}}
			before := original.Clone()
			registered, err := manager.Register(WithSkipPersist(t.Context()), original)
			if err != nil {
				t.Fatal(err)
			}
			assertPolicy := func(auth *Auth) {
				t.Helper()
				mode, source := CodexConvergencePolicy(cfg, auth, false)
				if mode != tc.mode || source != tc.source || auth.Metadata[config.CodexConvergenceMetadataKey] != tc.value {
					t.Fatalf("policy mode=%s source=%s raw=%v", mode, source, auth.Metadata[config.CodexConvergenceMetadataKey])
				}
				for _, key := range []string{"account_id", "chatgpt_user_id", "client_id", "priority", "weight"} {
					if !reflect.DeepEqual(auth.Metadata[key], before.Metadata[key]) {
						t.Errorf("manager changed %s", key)
					}
				}
				if auth.ID != before.ID {
					t.Fatal("manager changed the internal credential owner")
				}
			}
			assertPolicy(registered)
			reloaded := registered.Clone()
			reloaded.Metadata["access_token"] = "token-b"
			updated, err := manager.Update(WithSkipPersist(t.Context()), reloaded)
			if err != nil {
				t.Fatal(err)
			}
			assertPolicy(updated)
			if updated.Index != registered.Index || updated.Metadata["access_token"] != "token-b" {
				t.Fatal("reload changed the credential index or lost the fresh token")
			}
			if mode, source := CodexConvergencePolicy(cfg, updated, true); mode != config.CodexConvergenceOff || source != "outside_scope" {
				t.Fatal("credential policy enabled the actual SIWC request branch")
			}
			key := updated.Clone()
			key.Attributes = map[string]string{"api_key": "synthetic-key"}
			if mode, source := CodexConvergencePolicy(cfg, key, false); mode != config.CodexConvergenceOff || source != "outside_scope" {
				t.Fatal("credential policy enabled an API-key request")
			}
		})
	}
}

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexFingerprintConfigScopeAndRoundTrip(t *testing.T) {
	for _, mode := range []CodexFingerprintMode{CodexFingerprintOff, CodexFingerprintDevice, CodexFingerprintSession, CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			raw := []byte("oauth:\n  providers:\n    codex:\n      fingerprint:\n        mode: ' " + string(mode) + " '\n        identity-profile: isolated-v2\n")
			if errValidate := ValidateV8Config(raw); errValidate != nil {
				t.Fatal(errValidate)
			}
			cfg, errParse := ParseConfigBytes(raw)
			if errParse != nil || cfg.Codex.Fingerprint.Mode != mode || cfg.Codex.Fingerprint.IdentityProfile != "isolated-v2" {
				t.Fatalf("parse: config=%v error=%v", cfg, errParse)
			}
			if cfg.ForAPIKey().Codex.Fingerprint.Mode != "" || cfg.ForAPIKey().Codex.Fingerprint.IdentityProfile != "" {
				t.Fatal("OAuth-only fingerprint setting leaked into API-key config")
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if errWrite := os.WriteFile(path, raw, 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			if errSave := SaveConfigPreserveComments(path, cfg); errSave != nil {
				t.Fatal(errSave)
			}
			loaded, errLoad := LoadConfig(path)
			if errLoad != nil || loaded.Codex.Fingerprint.Mode != mode || loaded.ForAPIKey().Codex.Fingerprint.Mode != "" {
				t.Fatalf("round-trip error=%v", errLoad)
			}
		})
	}
}

func TestCodexFingerprintConfigRejectsInvalidModeAndTypes(t *testing.T) {
	for _, value := range []string{"OFF", "invalid", "''", "null", "false", "123", "[]", "{}"} {
		t.Run(value, func(t *testing.T) {
			raw := []byte("oauth:\n  providers:\n    codex:\n      fingerprint:\n        mode: " + value + "\n")
			if _, errParse := ParseConfigBytes(raw); errParse == nil {
				t.Fatal("accepted invalid fingerprint mode")
			}
			if errValidate := ValidateV8Config(raw); errValidate == nil {
				t.Fatal("v8 write accepted invalid fingerprint mode")
			}
		})
	}
	for _, value := range []string{"123", "[]", "false", "'{mode: full}'", "{tls: true}"} {
		t.Run("object_"+value, func(t *testing.T) {
			raw := []byte("oauth:\n  providers:\n    codex:\n      fingerprint: " + value + "\n")
			if _, errParse := ParseConfigBytes(raw); errParse == nil {
				t.Fatal("accepted invalid fingerprint object")
			}
		})
	}
}

func TestCodexFingerprintConfigAmbiguousPaths(t *testing.T) {
	for _, fields := range []string{
		"fingerprint: {mode: off, mode: full}",
		"fingerprint: {mode: device, 'mode': device}",
		"fingerprint: {mode: session, identity-profile: legacy-v1, identity-profile: isolated-v2}",
		"fingerprint: {mode: session}\n      fingerprint: {mode: device}",
		"fingerprint.mode: full",
		"fingerprint: {mode: session}\n      fingerprint.mode: full",
	} {
		raw := []byte("oauth:\n  providers:\n    codex:\n      " + fields + "\n")
		if _, err := ParseConfigBytes(raw); err == nil {
			t.Errorf("loaded ambiguous configuration %s", fields)
		}
		if err := ValidateV8Config(raw); err == nil {
			t.Errorf("accepted ambiguous v8 write %s", fields)
		}
	}
}

func TestCodexFingerprintConfigRejectsDottedParents(t *testing.T) {
	for _, raw := range []string{
		"oauth.providers: {codex: {fingerprint: {mode: full}}}",
		"oauth: {providers.codex: {fingerprint: {mode: full}}}",
		"oauth: {providers: {codex.fingerprint: {mode: session}}}",
		"oauth.providers.codex.fingerprint: {mode: device}",
		"oauth: {providers: {codex: {fingerprint: {mode: off}}, codex.fingerprint: {mode: session}}}",
	} {
		if _, err := ParseConfigBytes([]byte(raw)); err == nil {
			t.Errorf("ignored dotted path %s", raw)
		}
		if err := ValidateV8Config([]byte(raw)); err == nil {
			t.Errorf("accepted dotted v8 write %s", raw)
		}
	}
}

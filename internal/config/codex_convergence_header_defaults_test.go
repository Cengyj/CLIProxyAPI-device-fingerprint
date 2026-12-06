package config

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCodexConvergenceHeaderDefaultsRoundTrip(t *testing.T) {
	raw := []byte(`config-version: 8
server: {port: 8317}
upstream: {codex: {disable-codex-cloaking: true}}
oauth:
  providers:
    codex:
      header-defaults:
        user-agent: "  existing-agent/1.0  "
        beta-features: "  existing-beta  "
        version: "  0.114.0  "
        originator: "  configured-origin  "
`)
	if err := ValidateV8Config(raw); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	want := CodexHeaderDefaults{UserAgent: "existing-agent/1.0", BetaFeatures: "existing-beta", Version: "0.114.0", Originator: "configured-origin"}
	assertView := func(cfg *Config) {
		t.Helper()
		if cfg.CodexHeaderDefaults != want {
			t.Fatalf("header defaults = %+v, want %+v", cfg.CodexHeaderDefaults, want)
		}
		if cfg.Codex.IdentityConvergence.Mode != "" {
			t.Fatal("client bundle values enabled convergence")
		}
		if api := cfg.ForAPIKey(); api.CodexHeaderDefaults != (CodexHeaderDefaults{}) || !api.Codex.DisableCodexCloaking {
			t.Fatal("API-key view leaked OAuth headers or lost shared cloaking")
		}
		if cfg.CodexHeaderDefaults != want {
			t.Fatal("API-key view mutated the OAuth snapshot")
		}
	}
	cfg, err := LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	assertView(cfg)
	snapshot, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := ParseConfigBytes(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	assertView(reparsed)
	if err := SaveConfigPreserveComments(file, cfg, false); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	assertView(loaded)
}

func TestCodexConvergenceHeaderDefaultsEmptyAndTypes(t *testing.T) {
	for _, value := range []string{"{}", "{version: null, originator: null}", `{version: "", originator: "  "}`} {
		t.Run(value, func(t *testing.T) {
			raw := []byte("oauth: {providers: {codex: {header-defaults: " + value + "}}}\n")
			if err := ValidateV8Config(raw); err != nil {
				t.Fatal(err)
			}
			cfg, err := ParseConfigBytes(raw)
			if err != nil || cfg.CodexHeaderDefaults != (CodexHeaderDefaults{}) || cfg.Codex.IdentityConvergence.Mode != "" {
				t.Fatalf("empty optional defaults changed zero values: config=%v error=%v", cfg, err)
			}
		})
	}
	for _, field := range []string{"version", "originator"} {
		for _, value := range []string{"[]", "{}"} {
			t.Run(field+"_"+value, func(t *testing.T) {
				raw := []byte("oauth: {providers: {codex: {header-defaults: {" + field + ": " + value + "}}}}\n")
				if err := ValidateV8Config(raw); err == nil {
					t.Fatal("v8 accepted a non-string header default")
				}
			})
		}
		for _, value := range []string{"true", "12"} {
			t.Run(field+"_scalar_"+value, func(t *testing.T) {
				raw := []byte("oauth: {providers: {codex: {header-defaults: {" + field + ": " + value + "}}}}\n")
				cfg, err := ParseConfigBytes(raw)
				if err != nil || cfg.Codex.IdentityConvergence.Mode != "" {
					t.Fatalf("existing YAML scalar conversion changed: %v", err)
				}
				got := cfg.CodexHeaderDefaults.Version
				if field == "originator" {
					got = cfg.CodexHeaderDefaults.Originator
				}
				if got != value {
					t.Fatalf("scalar conversion = %q, want %q", got, value)
				}
			})
		}
	}
	legacy, err := ParseConfigBytes([]byte("codex-header-defaults: {user-agent: legacy-agent, beta-features: legacy-beta}\n"))
	if err != nil || legacy.CodexHeaderDefaults.UserAgent != "legacy-agent" || legacy.CodexHeaderDefaults.BetaFeatures != "legacy-beta" || legacy.CodexHeaderDefaults.Version != "" || legacy.CodexHeaderDefaults.Originator != "" {
		t.Fatal("existing legacy UA and beta settings changed")
	}
	var nilConfig *Config
	nilConfig.SanitizeCodexHeaderDefaults()
}

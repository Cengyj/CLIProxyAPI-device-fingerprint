package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCodexIdentityV8(t *testing.T) {
	const prefix = "oauth:\n  providers:\n    codex:\n      identity-convergence:\n        mode: "
	for _, mode := range []string{"nope", "true", "123", "[]", "{}"} {
		if _, err := ParseConfigBytes([]byte(prefix + mode)); err == nil || !strings.Contains(err.Error(), "mode") {
			t.Errorf("mode %q: %v", mode, err)
		}
	}
	for _, mode := range []string{"off", "null", `"  "`, ""} {
		cfg, err := ParseConfigBytes([]byte(prefix + mode + "\n        installation-id: value\n"))
		if err != nil || cfg.Codex.IdentityConvergence.Mode == CodexConvergenceDevice {
			t.Fatalf("inactive %q: %v", mode, err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(prefix+"\" DeViCe \"\n        installation-id: ' pin ' # keep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	want := CodexIdentityConvergenceConfig{Mode: CodexConvergenceDevice, InstallationID: "pin"}
	check := func(c *Config) {
		t.Helper()
		if c.Codex.IdentityConvergence != want || c.ForAPIKey().Codex.IdentityConvergence != (CodexIdentityConvergenceConfig{}) {
			t.Fatal("lost OAuth setting or leaked to API key scope")
		}
	}
	check(cfg)
	snapshot, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var restored Config
	if err = yaml.Unmarshal(snapshot, &restored); err != nil {
		t.Fatal(err)
	}
	check(&restored)
	want.Mode = CodexConvergenceOff
	cfg.Codex.IdentityConvergence = want
	if err = SaveConfigPreserveComments(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(saved), "# keep") {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	check(reloaded)
	want.InstallationID = ""
	reloaded.Codex.IdentityConvergence = want
	if err = SaveConfigPreserveComments(path, reloaded); err != nil {
		t.Fatal(err)
	}
	cleared, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	check(cleared)
	want = CodexIdentityConvergenceConfig{}
	cleared.Codex.IdentityConvergence = want
	if err = SaveConfigPreserveComments(path, cleared); err != nil {
		t.Fatal(err)
	}
	reset, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	check(reset)
}

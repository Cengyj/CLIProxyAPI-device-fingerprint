package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCodexIdentityInstallationV8Parse(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want, errorPart string
	}{
		{name: "null", raw: "null"},
		{name: "empty", raw: "''"},
		{name: "whitespace", raw: "'  '"},
		{name: "trim", raw: "'  pinned-device-A  '", want: "pinned-device-A"},
		{name: "opaque", raw: "'device:Workspace/A'", want: "device:Workspace/A"},
		{name: "unicode", raw: "'  设备-A  '", want: "设备-A"},
		{name: "uppercase_uuid", raw: "'E8BD1FCE-3D81-4E40-9589-17B8709159EB'", want: "E8BD1FCE-3D81-4E40-9589-17B8709159EB"},
		{name: "mode_word_is_identity", raw: "'device'", want: "device"},
		{name: "quoted_number", raw: "'123'", want: "123"},
		{name: "quoted_boolean", raw: "'true'", want: "true"},
		{name: "boolean", raw: "true", errorPart: "installation-id must be a string or null"},
		{name: "integer", raw: "123", errorPart: "installation-id must be a string or null"},
		{name: "float", raw: "1.25", errorPart: "installation-id must be a string or null"},
		{name: "sequence", raw: "[device]", errorPart: "installation-id must be a string or null"},
		{name: "mapping", raw: "{value: device}", errorPart: "installation-id must be a string or null"},
		{name: "duplicate", raw: "'first', installation-id: 'second'", errorPart: "already defined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte("config-version: 8\noauth: {providers: {codex: {identity-convergence: {installation-id: " + tc.raw + "}}}}\n")
			cfg, errParse := ParseConfigBytes(raw)
			errValidate := ValidateV8Config(raw)
			if tc.errorPart != "" {
				if errParse == nil || !strings.Contains(errParse.Error(), tc.errorPart) || errValidate == nil || !strings.Contains(errValidate.Error(), tc.errorPart) {
					t.Fatalf("parse=%v validate=%v, want %q", errParse, errValidate, tc.errorPart)
				}
				return
			}
			if errParse != nil || errValidate != nil {
				t.Fatalf("parse=%v validate=%v", errParse, errValidate)
			}
			if got := cfg.Codex.IdentityConvergence.InstallationID; string(got) != tc.want {
				t.Errorf("installation-id=%q, want %q", got, tc.want)
			}
			if cfg.Codex.IdentityConvergence.Mode != "" {
				t.Fatal("installation-id implicitly enabled convergence")
			}
			if cfg.ForAPIKey().Codex.IdentityConvergence.InstallationID != "" {
				t.Fatal("OAuth installation-id leaked into API-key view")
			}
		})
	}
	for _, raw := range []string{"config-version: 8\n", "config-version: 8\noauth: {providers: {codex: {identity-convergence: {mode: off}}}}\n"} {
		cfg, errParse := ParseConfigBytes([]byte(raw))
		if errParse != nil || cfg.Codex.IdentityConvergence.InstallationID != "" {
			t.Fatalf("missing installation-id did not remain optional: cfg=%v err=%v", cfg, errParse)
		}
	}
}

func TestCodexIdentityInstallationOAuthScopeRoundTrip(t *testing.T) {
	for _, mode := range []CodexConvergenceMode{"", CodexConvergenceOff, CodexConvergenceDevice} {
		name := string(mode)
		if name == "" {
			name = "mode_missing"
		}
		t.Run(name, func(t *testing.T) {
			modeLine := ""
			if mode != "" {
				modeLine = "        mode: " + string(mode) + "\n"
			}
			source := []byte("config-version: 8\noauth:\n  providers:\n    codex:\n      identity-convergence:\n" + modeLine + "        installation-id: '  Pinned-device:A  ' # operator device\n      header-defaults:\n        user-agent: oauth-test-agent\nupstream:\n  codex:\n    disable-codex-cloaking: true\n")
			cfg, errParse := ParseConfigBytes(source)
			if errParse != nil {
				t.Fatal(errParse)
			}
			serialized, errMarshal := yaml.Marshal(cfg)
			if errMarshal != nil {
				t.Fatal(errMarshal)
			}
			var tree yaml.Node
			if errDecode := yaml.Unmarshal(serialized, &tree); errDecode != nil {
				t.Fatal(errDecode)
			}
			leaf := yamlPath(tree.Content[0], "oauth.providers.codex.identity-convergence.installation-id")
			if leaf == nil || leaf.Value != "Pinned-device:A" || yamlPath(tree.Content[0], "codex.identity-convergence.installation-id") != nil {
				t.Fatalf("snapshot lost the canonical OAuth installation-id: %s", serialized)
			}
			decoded, errDecode := ParseConfigBytes(serialized)
			if errDecode != nil {
				t.Fatal(errDecode)
			}
			for name, value := range map[string]*Config{"parsed": cfg, "runtime_clone": cfg.CloneForRuntime(), "yaml_snapshot": decoded} {
				t.Run(name, func(t *testing.T) {
					if value.Codex.IdentityConvergence.InstallationID != "Pinned-device:A" || value.Codex.IdentityConvergence.Mode != mode || !value.OAuthOnlyFields["codex.identity-convergence.installation-id"] {
						t.Fatalf("installation-id or OAuth scope lost: %+v", value.Codex.IdentityConvergence)
					}
					api := value.ForAPIKey()
					if api.Codex.IdentityConvergence.InstallationID != "" || api.Codex.IdentityConvergence.Mode != "" || api.CodexHeaderDefaults.UserAgent != "" || !api.Codex.DisableCodexCloaking {
						t.Fatal("API-key view did not preserve the OAuth/shared boundary")
					}
					if value.Codex.IdentityConvergence.InstallationID != "Pinned-device:A" || value.Codex.IdentityConvergence.Mode != mode {
						t.Fatal("API-key view mutated the original policy")
					}
				})
			}
			cloned := cfg.CloneForRuntime()
			cloned.Codex.IdentityConvergence.InstallationID = "mutated-clone"
			delete(cloned.OAuthOnlyFields, "codex.identity-convergence.installation-id")
			if cfg.Codex.IdentityConvergence.InstallationID != "Pinned-device:A" || !cfg.OAuthOnlyFields["codex.identity-convergence.installation-id"] {
				t.Fatal("runtime clone shared mutable policy state")
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if errWrite := os.WriteFile(path, source, 0o600); errWrite != nil {
				t.Fatal(errWrite)
			}
			cfg.Codex.IdentityConvergence.InstallationID = "replacement-device"
			if errSave := SaveConfigPreserveComments(path, cfg); errSave != nil {
				t.Fatal(errSave)
			}
			loaded, errLoad := LoadConfig(path)
			if errLoad != nil || loaded.Codex.IdentityConvergence.InstallationID != "replacement-device" || loaded.Codex.IdentityConvergence.Mode != mode || loaded.ForAPIKey().Codex.IdentityConvergence.InstallationID != "" {
				t.Fatalf("save/load lost installation-id, mode, or OAuth scope: cfg=%v err=%v", loaded, errLoad)
			}
			saved, errRead := os.ReadFile(path)
			if errRead != nil || !strings.Contains(string(saved), "operator device") {
				t.Fatalf("save lost the installation-id comment: err=%v", errRead)
			}
		})
	}
}

func TestCodexIdentityInstallationCanonicalPresenceAndLegacy(t *testing.T) {
	legacy := "codex: {identity-convergence: {installation-id: legacy-device}}\n"
	cfg, errParse := ParseConfigBytes([]byte(legacy))
	if errParse != nil || cfg.Codex.IdentityConvergence.InstallationID != "legacy-device" || cfg.ForAPIKey().Codex.IdentityConvergence.InstallationID != "legacy-device" {
		t.Fatalf("legacy runtime scope changed: cfg=%v err=%v", cfg, errParse)
	}
	if errValidate := ValidateV8Config([]byte(legacy)); errValidate == nil {
		t.Fatal("v8 management accepted the legacy installation-id path")
	}
	for _, leaf := range []string{"null", "''", "canonical-device"} {
		raw := []byte(legacy + "oauth: {providers: {codex: {identity-convergence: {installation-id: " + leaf + "}}}}\n")
		cfg, errParse := ParseConfigBytes(raw)
		want := ""
		if leaf == "canonical-device" {
			want = leaf
		}
		if errParse != nil || string(cfg.Codex.IdentityConvergence.InstallationID) != want || cfg.ForAPIKey().Codex.IdentityConvergence.InstallationID != "" || cfg.Codex.IdentityConvergence.Mode != "" {
			t.Fatalf("canonical presence did not win for %s: cfg=%v err=%v", leaf, cfg, errParse)
		}
	}
}

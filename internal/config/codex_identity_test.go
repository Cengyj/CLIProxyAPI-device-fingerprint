package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCodexIdentityModeV8ParseAndValidate(t *testing.T) {
	tests := []struct {
		name, body string
		want       CodexConvergenceMode
		errorPart  string
	}{
		{name: "missing", body: "config-version: 8\n"},
		{name: "empty_container", body: "oauth: {providers: {codex: {identity-convergence: {}}}}\n"},
		{name: "empty_string", body: "oauth: {providers: {codex: {identity-convergence: {mode: ''}}}}\n"},
		{name: "whitespace", body: "oauth: {providers: {codex: {identity-convergence: {mode: '  '}}}}\n"},
		{name: "null_leaf", body: "oauth: {providers: {codex: {identity-convergence: {mode: null}}}}\n"},
		{name: "off", body: "oauth: {providers: {codex: {identity-convergence: {mode: off}}}}\n", want: CodexConvergenceOff},
		{name: "device", body: "oauth: {providers: {codex: {identity-convergence: {mode: device}}}}\n", want: CodexConvergenceDevice},
		{name: "normalize", body: "oauth: {providers: {codex: {identity-convergence: {mode: ' DeViCe '}}}}\n", want: CodexConvergenceDevice},
		{name: "boolean", body: "oauth: {providers: {codex: {identity-convergence: {mode: true}}}}\n", errorPart: "string or null"},
		{name: "number", body: "oauth: {providers: {codex: {identity-convergence: {mode: 1}}}}\n", errorPart: "string or null"},
		{name: "sequence", body: "oauth: {providers: {codex: {identity-convergence: {mode: [device]}}}}\n", errorPart: "string or null"},
		{name: "mapping", body: "oauth: {providers: {codex: {identity-convergence: {mode: {value: device}}}}}\n", errorPart: "string or null"},
		{name: "unknown", body: "oauth: {providers: {codex: {identity-convergence: {mode: unknown}}}}\n", errorPart: "invalid codex identity"},
		{name: "session", body: "oauth: {providers: {codex: {identity-convergence: {mode: session}}}}\n", errorPart: "invalid codex identity"},
		{name: "full", body: "oauth: {providers: {codex: {identity-convergence: {mode: ' FULL '}}}}\n", errorPart: "invalid codex identity"},
		{name: "null_parent", body: "oauth: {providers: {codex: {identity-convergence: null}}}\n", errorPart: "must be a mapping"},
		{name: "null_codex", body: "oauth: {providers: {codex: null}}\n", errorPart: "must be a mapping"},
		{name: "scalar_parent", body: "oauth: {providers: {codex: {identity-convergence: device}}}\n", errorPart: "must be a mapping"},
		{name: "duplicate_mode", body: "oauth: {providers: {codex: {identity-convergence: {mode: off, mode: device}}}}\n", errorPart: "already defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := ParseConfigBytes([]byte(tt.body))
			validationErr := ValidateV8Config([]byte(tt.body))
			if tt.errorPart != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errorPart) {
					t.Fatalf("ParseConfigBytes error = %v, want %q", err, tt.errorPart)
				}
				if validationErr == nil || !strings.Contains(validationErr.Error(), tt.errorPart) {
					t.Fatalf("ValidateV8Config error = %v, want %q", validationErr, tt.errorPart)
				}
				return
			}
			if err != nil || validationErr != nil {
				t.Fatalf("parse=%v validation=%v", err, validationErr)
			}
			if got := cfg.Codex.IdentityConvergence.Mode; got != tt.want {
				t.Fatalf("mode = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCodexIdentityModeOAuthScopeRoundTrip(t *testing.T) {
	for _, mode := range []CodexConvergenceMode{CodexConvergenceOff, CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			source := []byte("config-version: 8\noauth:\n  providers:\n    codex:\n      identity-convergence:\n        mode: " + string(mode) + "\n      header-defaults:\n        user-agent: oauth-test-agent\nupstream:\n  codex:\n    disable-codex-cloaking: true\n")
			cfg, err := ParseConfigBytes(source)
			if err != nil {
				t.Fatal(err)
			}
			serialized, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var tree yaml.Node
			if err = yaml.Unmarshal(serialized, &tree); err != nil {
				t.Fatal(err)
			}
			modeNode := yamlPath(tree.Content[0], "oauth.providers.codex.identity-convergence.mode")
			if modeNode == nil || modeNode.Value != string(mode) {
				t.Fatal("snapshot lost canonical OAuth mode path")
			}
			if yamlPath(tree.Content[0], "codex.identity-convergence.mode") != nil {
				t.Fatal("snapshot duplicated mode under legacy path")
			}
			decoded, err := ParseConfigBytes(serialized)
			if err != nil {
				t.Fatal(err)
			}
			for name, value := range map[string]*Config{"parsed": cfg, "runtime_clone": cfg.CloneForRuntime(), "serialized": decoded} {
				t.Run(name, func(t *testing.T) {
					if !value.OAuthOnlyFields["codex.identity-convergence.mode"] {
						t.Fatal("mode leaf missing OAuth-only scope marker")
					}
					api := value.ForAPIKey()
					if api.Codex.IdentityConvergence.Mode != "" {
						t.Fatalf("API-key view inherited mode %q", api.Codex.IdentityConvergence.Mode)
					}
					if value.Codex.IdentityConvergence.Mode != mode {
						t.Fatal("API-key view mutated original mode")
					}
					if !api.Codex.DisableCodexCloaking {
						t.Fatal("API-key view lost shared cloaking setting")
					}
					if api.CodexHeaderDefaults.UserAgent != "" {
						t.Fatal("API-key view inherited OAuth header defaults")
					}
					if api.OAuthOnlyFields != nil {
						t.Fatal("API-key view retained scope markers")
					}
				})
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err = os.WriteFile(path, source, 0600); err != nil {
				t.Fatal(err)
			}
			if err = SaveConfigPreserveComments(path, cfg); err != nil {
				t.Fatal(err)
			}
			saved, err := LoadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Codex.IdentityConvergence.Mode != mode || saved.ForAPIKey().Codex.IdentityConvergence.Mode != "" {
				t.Fatal("save/load lost mode or OAuth-only scope")
			}

		})
	}
}

func TestCodexIdentityModeOverrideParser(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value any
		want  CodexConvergenceMode
		bad   bool
	}{
		{name: "nil"}, {name: "empty", value: ""}, {name: "spaces", value: "  "},
		{name: "off", value: " OFF ", want: CodexConvergenceOff},
		{name: "device", value: " DeViCe ", want: CodexConvergenceDevice},
		{name: "typed", value: CodexConvergenceDevice, want: CodexConvergenceDevice},
		{name: "bool", value: false, bad: true}, {name: "integer", value: 0, bad: true},
		{name: "list", value: []string{"device"}, bad: true}, {name: "map", value: map[string]any{"mode": "device"}, bad: true},
		{name: "unknown", value: "enabled", bad: true},
		{name: "session", value: "session", bad: true},
		{name: "full", value: CodexConvergenceMode(" FULL "), bad: true},
		{name: "invalid_suffix", value: "device-extra", bad: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseCodexConvergenceMode(tt.value)
			if (err != nil) != tt.bad || got != tt.want {
				t.Fatalf("mode=%q err=%v; want mode=%q bad=%t", got, err, tt.want, tt.bad)
			}
		})
	}
}

func TestCodexIdentityModeZeroAndLegacyScopes(t *testing.T) {
	var cfg Config
	if cfg.Codex.IdentityConvergence.Mode != "" || cfg.ForAPIKey().Codex.IdentityConvergence.Mode != "" {
		t.Fatal("zero configuration is not off")
	}
	var nilConfig *Config
	if nilConfig.ForAPIKey() != nil {
		t.Fatal("nil config changed")
	}
	for _, mode := range []CodexConvergenceMode{CodexConvergenceOff, CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			raw := []byte("codex: {identity-convergence: {mode: " + string(mode) + "}}\n")
			legacy, err := ParseConfigBytes(raw)
			if err != nil {
				t.Fatal(err)
			}
			// Legacy globals retain the pre-existing ForAPIKey contract; the runtime guard must exclude API keys.
			if legacy.ForAPIKey().Codex.IdentityConvergence.Mode != mode {
				t.Fatal("legacy scope semantics changed")
			}
			if err = ValidateV8Config(raw); err == nil {
				t.Fatal("v8 management accepted legacy mode path")
			}
		})
	}
}

func TestCodexIdentityInvalidModeDoesNotRewriteConfig(t *testing.T) {
	for _, mode := range []string{"session", " FULL "} {
		for _, layout := range []string{"v8", "legacy", "alias"} {
			t.Run(strings.TrimSpace(mode)+"/"+layout, func(t *testing.T) {
				body := "codex: {identity-convergence: {mode: '" + mode + "'}}\n"
				if layout == "v8" {
					body = "oauth: {providers: {codex: {identity-convergence: {mode: '" + mode + "'}}}}\n"
				} else if layout == "alias" {
					body = "seed: &policy {mode: '" + mode + "'}\noauth: {providers: {codex: {identity-convergence: *policy}}}\nother: *policy\n"
				}
				path := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "invalid codex identity") {
					t.Fatalf("invalid mode load error = %v", err)
				}
				assertUnchanged := func() {
					t.Helper()
					saved, err := os.ReadFile(path)
					if err != nil || string(saved) != body {
						t.Fatalf("invalid mode changed configuration: %v", err)
					}
				}
				assertUnchanged()
				var cfg Config
				cfg.Codex.IdentityConvergence.Mode = CodexConvergenceMode(mode)
				if err := SaveConfigPreserveComments(path, &cfg); err == nil {
					t.Fatal("save accepted an invalid mode")
				}
				assertUnchanged()
			})
		}
	}
}

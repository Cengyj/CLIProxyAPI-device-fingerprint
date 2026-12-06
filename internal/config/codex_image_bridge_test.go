package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCodexImageBridgeRetiredConfigMigration(t *testing.T) {
	for _, mode := range []string{"", "off", "device"} {
		for _, legacy := range []string{"{enabled: true, model: gpt-image-2.5}", "{enabled: false}", "{enabled: 'dirty', model: 42}", "null", "[]"} {
			t.Run(mode+"/"+legacy, func(t *testing.T) {
				modeLine := ""
				if mode != "" {
					modeLine = "      identity-convergence: {mode: " + mode + "}\n"
				}
				raw := []byte("config-version: 8\nupstream: {codex: {disable-codex-cloaking: true}}\noauth:\n  providers:\n    codex:\n      image-generation-bridge: " + legacy + "\n      header-defaults: {user-agent: preserved-agent}\n" + modeLine)
				cfg, err := ParseConfigBytes(raw)
				if err != nil {
					t.Fatalf("retired config must remain an ignored existing field: %v", err)
				}
				if err := ValidateV8Config(raw); err == nil {
					t.Fatal("new v8 writes still expose the retired bridge group")
				}
				projected, _, archived, err := NormalizeConfigLayoutSilent(raw, true)
				if err != nil || len(archived) != 1 || archived[0].Section != "oauth.providers.codex.image-generation-bridge" {
					t.Fatalf("retired group was not archived: %#v, %v", archived, err)
				}
				if err := ValidateV8Config(projected); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := SaveConfigPreserveComments(path, cfg); err != nil {
					t.Fatal(err)
				}
				saved, err := LoadConfig(path)
				if err != nil {
					t.Fatal(err)
				}
				snapshot, err := yaml.Marshal(cfg)
				if err != nil || strings.Contains(string(snapshot), "image-generation-bridge") {
					t.Fatalf("retired group escaped into runtime snapshot: %v", err)
				}
				reloaded, err := ParseConfigBytes(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				for name, view := range map[string]*Config{"parsed": cfg, "saved": saved, "snapshot": reloaded, "clone": cfg.CloneForRuntime()} {
					if view.Codex.IdentityConvergence.Mode != CodexConvergenceMode(mode) || view.CodexHeaderDefaults.UserAgent != "preserved-agent" || !view.Codex.DisableCodexCloaking {
						t.Fatalf("%s changed mode or original header/cloaking settings", name)
					}
					api := view.ForAPIKey()
					if api.Codex.IdentityConvergence.Mode != "" || !api.Codex.DisableCodexCloaking {
						t.Fatalf("%s incorrectly scoped mode or original upstream settings", name)
					}
				}
			})
		}
	}
}

func TestCodexImageBridgeOptionalModelSelector(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{nil, ""}, {"", ""}, {"  ", ""}, {" GPT-IMAGE-2.5 ", "gpt-image-2.5"}, {"gpt-image-2", "gpt-image-2"},
	} {
		if got, err := ParseCodexImageBridgeModel(tc.value); err != nil || got != tc.want {
			t.Fatalf("selector %v: got=%q err=%v", tc.value, got, err)
		}
	}
	for _, value := range []any{true, 42, []any{}, map[string]any{}, "unknown-image", "grok-imagine-image"} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			if _, err := ParseCodexImageBridgeModel(value); err == nil {
				t.Fatal("invalid model selector accepted")
			}
		})
	}
}

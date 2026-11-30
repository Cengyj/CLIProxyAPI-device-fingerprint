package diff

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexDeviceFingerprintConfigDiff(t *testing.T) {
	oldCfg := &config.Config{}
	newCfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: " DeViCe "}}
	changes := BuildConfigChangeDetails(oldCfg, newCfg)
	if len(changes) != 1 || changes[0] != "oauth.providers.codex.device-fingerprint-mode: off -> device" {
		t.Fatalf("unexpected device mode change: %v", changes)
	}
	oldCfg = newCfg.CloneForRuntime()
	newCfg.Codex.DeviceFingerprintMode = "off"
	changes = BuildConfigChangeDetails(oldCfg, newCfg)
	if len(changes) != 1 || changes[0] != "oauth.providers.codex.device-fingerprint-mode: device -> off" {
		t.Fatalf("unexpected mode rollback: %v", changes)
	}
	if got := BuildConfigChangeDetails(newCfg, newCfg.CloneForRuntime()); len(got) != 0 {
		t.Fatalf("identical snapshot reported changes: %v", got)
	}
}

func TestCodexDeviceFingerprintConfigDiffRedactsUnknownMode(t *testing.T) {
	oldCfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
	newCfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "secret-account-or-token\ninjected log"}}
	changes := strings.Join(BuildConfigChangeDetails(oldCfg, newCfg), "\n")
	if !strings.Contains(changes, "device-fingerprint-mode: device -> off (invalid)") || strings.Contains(changes, "secret-account") || strings.Contains(changes, "injected log") {
		t.Fatalf("unknown mode must be visible without logging its contents: %q", changes)
	}
}

package auth

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConvergenceIngressFollowsModeSwitch(t *testing.T) {
	manager := NewManager(nil, nil, nil)
	for _, mode := range []config.CodexConvergenceMode{"", "off", "device", "off", "device", "off"} {
		cfg := &config.Config{}
		cfg.Codex.IdentityConvergence.Mode = mode
		manager.SetConfig(cfg)
		if got, want := manager.MayUseCodexConvergence(), mode != "" && mode != "off"; got != want {
			t.Fatalf("mode %q: ingress deferral=%t, want %t", mode, got, want)
		}
	}
	for _, tc := range []struct {
		name, provider, override, key string
		want                          bool
	}{
		{"device", "codex", "device", "", true},
		{"off", "codex", "off", "", false},
		{"inherit_off", "codex", "", "", false},
		{"invalid", "codex", "invalid", "", false},
		{"api_key", "codex", "device", "synthetic", false},
		{"other_provider", "claude", "device", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager.auths = map[string]*Auth{"test": {
				ID: "test", Provider: tc.provider,
				Metadata:   map[string]any{config.CodexConvergenceMetadataKey: tc.override},
				Attributes: map[string]string{"api_key": tc.key},
			}}
			if got := manager.MayUseCodexConvergence(); got != tc.want {
				t.Fatalf("credential ingress deferral=%t, want %t", got, tc.want)
			}
		})
	}
}

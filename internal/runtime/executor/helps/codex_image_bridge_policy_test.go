package helps

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexConvergenceImageModelIgnoresRemovedEnableFlag(t *testing.T) {
	for _, tc := range []struct {
		name  string
		meta  map[string]any
		model string
	}{
		{"default", nil, "gpt-image-2"},
		{"old_disabled", map[string]any{config.CodexImageBridgeMetadataKey: false}, "gpt-image-2"},
		{"old_enabled", map[string]any{config.CodexImageBridgeMetadataKey: true}, "gpt-image-2"},
		{"old_dirty", map[string]any{config.CodexImageBridgeMetadataKey: "no"}, "gpt-image-2"},
		{"pinned", map[string]any{config.CodexImageModelMetadataKey: " GPT-IMAGE-2.5-FLARE "}, "gpt-image-2.5-flare"},
		{"unknown", map[string]any{config.CodexImageModelMetadataKey: "unknown"}, "gpt-image-2"},
		{"dirty", map[string]any{config.CodexImageModelMetadataKey: 42}, "gpt-image-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CodexConvergenceImageModel(&cliproxyauth.Auth{Metadata: tc.meta}); got != tc.model {
				t.Fatalf("model=%q want=%q", got, tc.model)
			}
		})
	}
	if CodexConvergenceImageModel(nil) != "gpt-image-2" {
		t.Fatal("missing auth changed default")
	}
}

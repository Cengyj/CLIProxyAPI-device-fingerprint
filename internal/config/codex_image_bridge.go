package config

import (
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

const (
	// CodexImageBridgeMetadataKey is retained only to diagnose and remove legacy metadata.
	// It is not an activation switch; identity-convergence.mode owns activation.
	CodexImageBridgeMetadataKey = "codex_image_generation_bridge"
	CodexImageModelMetadataKey  = "codex_image_generation_model"
)

// ParseCodexImageBridgeModel validates the optional credential model selector.
// An empty selector uses the built-in default when convergence is enabled.
func ParseCodexImageBridgeModel(value any) (string, error) {
	if value == nil {
		return "", nil
	}
	model, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("codex_image_generation_model must be a string or null")
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return "", nil
	}
	for _, supported := range registry.WithCodexBuiltins(nil) {
		if strings.EqualFold(supported.ID, model) {
			return supported.ID, nil
		}
	}
	return "", fmt.Errorf("codex_image_generation_model must name a supported Codex image model")
}

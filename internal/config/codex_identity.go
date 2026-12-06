package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// CodexConvergenceMode is an opt-in outbound OAuth identity policy.
type CodexConvergenceMode string

const (
	CodexConvergenceOff         CodexConvergenceMode = "off"
	CodexConvergenceDevice      CodexConvergenceMode = "device"
	CodexConvergenceMetadataKey                      = "codex_convergence_mode"
)

// CodexIdentityConvergenceConfig belongs to the v8 OAuth configuration scope.
type CodexIdentityConvergenceConfig struct {
	Mode           CodexConvergenceMode `yaml:"mode,omitempty" json:"mode,omitempty"`
	InstallationID CodexInstallationID  `yaml:"installation-id,omitempty" json:"installation-id,omitempty"`
}

// CodexInstallationID is an optional operator-pinned device identity. Empty
// values retain account derivation; this setting never enables convergence.
type CodexInstallationID string

func (id *CodexInstallationID) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag == "!!null" {
		*id = ""
		return nil
	}
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("codex identity installation-id must be a string or null")
	}
	*id = CodexInstallationID(strings.TrimSpace(node.Value))
	return nil
}

// ParseCodexConvergenceMode preserves empty as inheritance for credential overrides.
func ParseCodexConvergenceMode(value any) (CodexConvergenceMode, error) {
	if value == nil {
		return "", nil
	}
	var raw string
	switch v := value.(type) {
	case string:
		raw = v
	case CodexConvergenceMode:
		raw = string(v)
	default:
		return "", fmt.Errorf("codex identity convergence mode must be a string or null")
	}
	mode := CodexConvergenceMode(strings.ToLower(strings.TrimSpace(raw)))
	switch mode {
	case "", CodexConvergenceOff, CodexConvergenceDevice:
		return mode, nil
	default:
		return "", fmt.Errorf("invalid codex identity convergence mode")
	}
}

// UnmarshalYAML applies the same mode validation as credential overrides.
func (m *CodexConvergenceMode) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag == "!!null" {
		*m = ""
		return nil
	}
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("codex identity convergence mode must be a string or null")
	}
	mode, err := ParseCodexConvergenceMode(node.Value)
	if err != nil {
		return err
	}
	*m = mode
	return nil
}

// MarshalYAML keeps persisted snapshots canonical, including imported configs.
func (m CodexConvergenceMode) MarshalYAML() (any, error) {
	mode, err := ParseCodexConvergenceMode(m)
	return string(mode), err
}

func validateCodexConvergenceModeEdits(root *yaml.Node) error {
	for _, path := range [][]string{
		{"oauth", "providers", "codex", "identity-convergence", "mode"},
		{"codex", "identity-convergence", "mode"},
	} {
		node := effectiveConfigValue(root, path...)
		if node == nil || node.Tag == "!!null" {
			continue
		}
		var value any
		if err := node.Decode(&value); err != nil {
			return err
		}
		if _, err := ParseCodexConvergenceMode(value); err != nil {
			return err
		}
	}
	return nil
}

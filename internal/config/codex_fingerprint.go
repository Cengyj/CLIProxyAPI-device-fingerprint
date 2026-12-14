package config

import (
	"fmt"
	"strings"

	"github.com/MoeForge/moego/json"
	"gopkg.in/yaml.v3"
)

// CodexFingerprintMode selects OAuth-only outbound identity convergence.
type CodexFingerprintMode string

const (
	CodexFingerprintOff     CodexFingerprintMode = "off"
	CodexFingerprintDevice  CodexFingerprintMode = "device"
	CodexFingerprintSession CodexFingerprintMode = "session"
	CodexFingerprintFull    CodexFingerprintMode = "full"
)

// CodexFingerprintCapabilities is the single mode capability table.
type CodexFingerprintCapabilities struct {
	Enabled        bool
	Device         bool
	Session        bool
	Thread         bool
	Turn           bool
	CollapseThread bool
}

var codexFingerprintCapabilities = map[CodexFingerprintMode]CodexFingerprintCapabilities{
	CodexFingerprintOff:     {},
	CodexFingerprintDevice:  {Enabled: true, Device: true},
	CodexFingerprintSession: {Enabled: true, Device: true, Session: true, Thread: true, Turn: true},
	CodexFingerprintFull:    {Enabled: true, Device: true, Session: true, Thread: true, Turn: true, CollapseThread: true},
}

// Capabilities returns the immutable capabilities of a validated mode.
func (m CodexFingerprintMode) Capabilities() CodexFingerprintCapabilities {
	return codexFingerprintCapabilities[m]
}

// ParseCodexFingerprintMode accepts only the documented lowercase spellings.
func ParseCodexFingerprintMode(raw string) (CodexFingerprintMode, error) {
	mode := CodexFingerprintMode(strings.TrimSpace(raw))
	if _, ok := codexFingerprintCapabilities[mode]; !ok {
		return "", fmt.Errorf("invalid Codex fingerprint mode (expected off, device, session, or full)")
	}
	return mode, nil
}

func (m *CodexFingerprintMode) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
		return fmt.Errorf("Codex fingerprint mode must be a string")
	}
	mode, errMode := ParseCodexFingerprintMode(value.Value)
	if errMode != nil {
		return errMode
	}
	*m = mode
	return nil
}

func (m *CodexFingerprintMode) UnmarshalJSON(raw []byte) error {
	var value any
	if errDecode := json.Unmarshal(raw, &value); errDecode != nil {
		return fmt.Errorf("decode Codex fingerprint mode: %w", errDecode)
	}
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("Codex fingerprint mode must be a string")
	}
	mode, errMode := ParseCodexFingerprintMode(text)
	if errMode != nil {
		return errMode
	}
	*m = mode
	return nil
}

// CodexFingerprintConfig is intentionally scoped to oauth.providers.codex.
// Empty Mode means the default, off; explicit input is validated at decoding.
type CodexFingerprintConfig struct {
	Mode            CodexFingerprintMode `yaml:"mode,omitempty" json:"mode,omitempty"`
	IdentityProfile string               `yaml:"identity-profile,omitempty" json:"identity-profile,omitempty"`
}

func (c *CodexFingerprintConfig) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || value.Kind != yaml.MappingNode {
		return fmt.Errorf("Codex fingerprint configuration must be an object")
	}
	*c = CodexFingerprintConfig{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		if value.Content[i].Value == "identity-profile" {
			if err := value.Content[i+1].Decode(&c.IdentityProfile); err != nil {
				return err
			}
			if err := ValidateCodexIdentityProfile(c.IdentityProfile); err != nil {
				return err
			}
			continue
		}
		if value.Content[i].Value != "mode" {
			return fmt.Errorf("unknown Codex fingerprint configuration field %q", value.Content[i].Value)
		}
		if errMode := c.Mode.UnmarshalYAML(value.Content[i+1]); errMode != nil {
			return errMode
		}
	}
	return nil
}

// Validate also checks programmatically constructed configuration snapshots.
func (c CodexFingerprintConfig) Validate() error {
	if err := ValidateCodexIdentityProfile(c.IdentityProfile); err != nil {
		return err
	}
	if c.Mode == "" {
		return nil
	}
	_, errMode := ParseCodexFingerprintMode(string(c.Mode))
	return errMode
}

// ValidateCodexIdentityProfile validates the projection independently of seed v1.
func ValidateCodexIdentityProfile(profile string) error {
	switch profile {
	case "", "isolated-v2", "legacy-v1":
		return nil
	default:
		return fmt.Errorf("Codex fingerprint identity-profile must be isolated-v2 or legacy-v1")
	}
}

func validateCodexFingerprintConfigNode(root *yaml.Node) error {
	for _, path := range []string{"oauth.providers.codex.fingerprint", "codex.fingerprint"} {
		// A literal dotted key would otherwise be silently ignored on reload,
		// even though the same setting is rejected by the v8 editor.
		node := root
		parts := strings.Split(path+".mode", ".")
		for i, key := range parts[:len(parts)-1] {
			if node == nil {
				break
			}
			for end := i + 2; end <= len(parts); end++ {
				if findMapKeyIndex(node, strings.Join(parts[i:end], ".")) >= 0 {
					return fmt.Errorf("%s.mode must use nested YAML keys", path)
				}
			}
			node = yamlPath(node, key)
		}
		if node == nil || node.Tag == "!!null" {
			continue
		}
		var parsed CodexFingerprintConfig
		if errDecode := parsed.UnmarshalYAML(node); errDecode != nil {
			return fmt.Errorf("%s: %w", path, errDecode)
		}
	}
	return nil
}

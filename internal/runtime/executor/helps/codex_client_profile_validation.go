package helps

import (
	"strings"

	"github.com/MoeForge/moego/regexp"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Classification and rewriting must select the same product and numeric span.
// A desktop browser marker carries no replaceable product version: its browser
// version must never be rewritten as if it were the Codex client version.
var codexProfileProduct = regexp.MustCompile(`(?i)\b(codex\s+desktop|[a-z0-9_.-]*codex[a-z0-9_.-]*)/([^\s();]+)`)
var codexProfileVersion = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)*(?:-[a-zA-Z0-9_.-]+)?(?:\+[a-zA-Z0-9_.-]+)?$`)

type codexProductAgent struct {
	key          string
	versionStart int
	versionEnd   int
}

func parseCodexProductAgent(agent string) (codexProductAgent, bool) {
	parsed := codexProductAgent{versionStart: -1, versionEnd: -1}
	if !codexProductHeaderValid(agent) {
		return parsed, false
	}
	matches := codexProfileProduct.FindAllStringSubmatchIndex(agent, 2)
	marker := strings.Contains(strings.ToLower(agent), "(codex desktop;")
	if len(matches) == 0 && marker {
		parsed.key = "codex_desktop"
		return parsed, true
	}
	// Multiple client product tokens are ambiguous even if one happens to match
	// Originator. A coherent builtin fallback preserves request availability.
	if len(matches) != 1 {
		return parsed, false
	}
	match := matches[0]
	parsed.key = codexStaticProductKey(agent[match[2]:match[3]])
	version := agent[match[4]:match[5]]
	if parsed.key == "" || !codexProfileVersion.MatchString(version) || (marker && parsed.key != "codex_desktop") {
		return parsed, false
	}
	parsed.versionStart = match[4]
	parsed.versionEnd = parsed.versionStart
	for parsed.versionEnd < match[5] {
		c := agent[parsed.versionEnd]
		if (c < '0' || c > '9') && c != '.' {
			break
		}
		parsed.versionEnd++
	}
	return parsed, true
}

func codexProductHeaderValid(value string) bool {
	for _, char := range value {
		if (char < ' ' && char != '\t') || char == 0x7f {
			return false
		}
	}
	return true
}

func defaultCodexStaticClientProfile() config.CodexHeaderDefaults {
	return config.CodexHeaderDefaults{UserAgent: codexConvergenceUserAgent, Originator: "codex_cli_rs"}
}

// ResolveCodexStaticClientProfile completes one explicit product bundle. Empty
// products select the builtin CLI; a partial product selects its own missing
// partner. Invalid or conflicting products discard the entire bundle. Unlike
// learned observations, explicit presets need no platform plausibility filter.
func ResolveCodexStaticClientProfile(in config.CodexHeaderDefaults) config.CodexHeaderDefaults {
	profile, _ := resolveCodexStaticClientProfile(in)
	return profile
}

func resolveCodexStaticClientProfile(in config.CodexHeaderDefaults) (config.CodexHeaderDefaults, string) {
	in.UserAgent = strings.TrimSpace(in.UserAgent)
	in.Originator = strings.TrimSpace(in.Originator)
	in.Version = strings.TrimSpace(in.Version)
	in.BetaFeatures = strings.TrimSpace(in.BetaFeatures)
	key, valid := resolveCodexProductKey(in.UserAgent, in.Originator)
	if !codexProductHeaderValid(in.Version) || !codexProductHeaderValid(in.BetaFeatures) || !valid {
		return defaultCodexStaticClientProfile(), "invalid_product_fallback"
	}
	reason := "configured"
	if in.UserAgent == "" || in.Originator == "" {
		reason = "completed_product"
	}
	if in.UserAgent == "" && in.Originator == "" {
		reason = "builtin_product"
	}
	if key == "" {
		key = "codex_cli_rs"
	}
	if in.Originator == "" {
		in.Originator = codexProductName(key)
	}
	if in.UserAgent == "" {
		version := codexClientVersionFromUserAgent(codexConvergenceUserAgent)
		if codexProfileVersion.MatchString(in.Version) {
			version = in.Version
		}
		if key == "codex_cli_rs" {
			in.UserAgent = replaceCodexClientVersionInUserAgent(codexConvergenceUserAgent, version)
		} else {
			// No configured platform means there is none to preserve or invent.
			in.UserAgent = codexProductName(key) + "/" + version
		}
	}
	if in.UserAgent == "" || in.Originator == "" || !codexStaticProductPairValid(in.UserAgent, in.Originator) {
		return defaultCodexStaticClientProfile(), "invalid_product_fallback"
	}
	return in, reason
}

func codexStaticProductPairValid(agent, originator string) bool {
	_, valid := resolveCodexProductKey(agent, originator)
	return valid
}

func resolveCodexProductKey(agent, originator string) (string, bool) {
	agent, originator = strings.TrimSpace(agent), strings.TrimSpace(originator)
	if !codexProductHeaderValid(originator) {
		return "", false
	}
	agentKey := ""
	if agent != "" {
		parsed, valid := parseCodexProductAgent(agent)
		if !valid {
			return "", false
		}
		agentKey = parsed.key
	}
	originKey := codexStaticProductKey(originator)
	if originator != "" && originKey == "" {
		return "", false
	}
	if agentKey != "" && originKey != "" && agentKey != originKey {
		return "", false
	}
	if agentKey != "" {
		return agentKey, true
	}
	return originKey, true
}

func codexProductName(key string) string {
	if key == "codex_desktop" {
		return "Codex Desktop"
	}
	return key
}

func codexStaticProductKey(token string) string {
	switch token = strings.ToLower(strings.TrimSpace(token)); token {
	case "codex_cli_rs", "codex_exec", "codex_sdk_ts", "codex_vscode", "codex_app", "codex_chatgpt_desktop", "codex_atlas":
		return token
	case "codex-tui", "codex_tui":
		return "codex-tui"
	case "codex-cli":
		return "codex_cli_rs"
	case "codex desktop", "codex_desktop":
		return "codex_desktop"
	default:
		return ""
	}
}

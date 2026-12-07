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
	value        string
	key          string
	versionStart int
	versionEnd   int
}

// The builtin string is constant; its read-only analysis needs no invalidation.
// Configured products are analyzed within each business preparation instead.
var codexBuiltinProductAgent = parseCodexProductAgent(codexConvergenceUserAgent)

func parseCodexProductAgent(agent string) codexProductAgent {
	parsed := codexProductAgent{value: agent, versionStart: -1, versionEnd: -1}
	if !codexProductHeaderValid(agent) {
		return parsed
	}
	matches := codexProfileProduct.FindAllStringSubmatchIndex(agent, 2)
	marker := strings.Contains(strings.ToLower(agent), "(codex desktop;")
	if len(matches) == 0 && marker {
		parsed.key = "codex_desktop"
		return parsed
	}
	// Multiple client product tokens are ambiguous even if one happens to match
	// Originator. A coherent builtin fallback preserves request availability.
	if len(matches) != 1 {
		return parsed
	}
	match := matches[0]
	key := codexStaticProductKey(agent[match[2]:match[3]])
	version := agent[match[4]:match[5]]
	if key == "" || !codexProfileVersion.MatchString(version) || (marker && key != "codex_desktop") {
		return parsed
	}
	parsed.key = key
	parsed.versionStart = match[4]
	parsed.versionEnd = parsed.versionStart
	for parsed.versionEnd < match[5] {
		c := agent[parsed.versionEnd]
		if (c < '0' || c > '9') && c != '.' {
			break
		}
		parsed.versionEnd++
	}
	return parsed
}

// forValue returns analysis for exactly this string. Rewrites are reanalyzed;
// character offsets from an older product or version can never cross over.
func (p codexProductAgent) forValue(agent string) codexProductAgent {
	if p.value == agent {
		return p
	}
	return parseCodexProductAgent(agent)
}

func (p codexProductAgent) version() string {
	if p.key == "" || p.versionStart < 0 {
		return ""
	}
	return p.value[p.versionStart:p.versionEnd]
}

func (p codexProductAgent) replaceVersion(version string) string {
	if p.key == "" {
		return "codex_cli_rs/" + version
	}
	if p.versionStart < 0 || p.version() == version {
		return p.value
	}
	return p.value[:p.versionStart] + version + p.value[p.versionEnd:]
}

func codexProductHeaderValid(value string) bool {
	for _, char := range value {
		if (char < ' ' && char != '\t') || char == 0x7f {
			return false
		}
	}
	return true
}

// Product facts stay attached to the exact completed defaults. The snapshot is
// immutable and does not capture headers, credentials or discovery state.
type codexResolvedClientProfile struct {
	defaults config.CodexHeaderDefaults
	agent    codexProductAgent
	reason   string
}

func defaultCodexStaticClientProfile() codexResolvedClientProfile {
	return codexResolvedClientProfile{
		defaults: config.CodexHeaderDefaults{UserAgent: codexConvergenceUserAgent, Originator: "codex_cli_rs"},
		agent:    codexBuiltinProductAgent,
		reason:   "invalid_product_fallback",
	}
}

// ResolveCodexStaticClientProfile completes one explicit product bundle. Empty
// products select the builtin CLI; a partial product selects its own missing
// partner. Invalid or conflicting products discard the entire bundle. Unlike
// learned observations, explicit presets need no platform plausibility filter.
func ResolveCodexStaticClientProfile(in config.CodexHeaderDefaults) config.CodexHeaderDefaults {
	return resolveCodexStaticClientProfile(in).defaults
}

func resolveCodexStaticClientProfile(in config.CodexHeaderDefaults) codexResolvedClientProfile {
	in.UserAgent = strings.TrimSpace(in.UserAgent)
	in.Originator = strings.TrimSpace(in.Originator)
	in.Version = strings.TrimSpace(in.Version)
	in.BetaFeatures = strings.TrimSpace(in.BetaFeatures)
	agent := (codexProductAgent{}).forValue(in.UserAgent)
	key, valid := resolveCodexProductKey(agent, in.Originator)
	if !codexProductHeaderValid(in.Version) || !codexProductHeaderValid(in.BetaFeatures) || !valid {
		return defaultCodexStaticClientProfile()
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
		agent = codexBuiltinProductAgent
		version := agent.version()
		if codexProfileVersion.MatchString(in.Version) {
			version = in.Version
		}
		if key == "codex_cli_rs" {
			in.UserAgent = agent.replaceVersion(version)
		} else {
			// No configured platform means there is none to preserve or invent.
			in.UserAgent = codexProductName(key) + "/" + version
		}
		agent = agent.forValue(in.UserAgent)
	}
	if _, valid := resolveCodexProductKey(agent, in.Originator); in.UserAgent == "" || in.Originator == "" || !valid {
		return defaultCodexStaticClientProfile()
	}
	return codexResolvedClientProfile{defaults: in, agent: agent, reason: reason}
}

func resolveCodexProductKey(agent codexProductAgent, originator string) (string, bool) {
	originator = strings.TrimSpace(originator)
	if !codexProductHeaderValid(originator) {
		return "", false
	}
	agentKey := ""
	if agent.value != "" {
		if agent.key == "" {
			return "", false
		}
		agentKey = agent.key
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

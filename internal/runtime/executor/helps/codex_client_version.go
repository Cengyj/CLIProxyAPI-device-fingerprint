package helps

import (
	"net/http"
	"strconv"
	"strings"
)

const (
	// CodexClientVersionEmergencyFloor applies only while no official version is known.
	CodexClientVersionEmergencyFloor = "0.159.1"

	// CodexWebsocketTransportUserAgent is added by Request.Write when Gorilla's
	// handshake headers do not contain User-Agent. Deleting the header and setting
	// an empty value therefore have different effects on the wire.
	CodexWebsocketTransportUserAgent = "Go-http-client/1.1"
)

// CodexClientVersionResult describes this header projection, not an observed send.
type CodexClientVersionResult struct {
	Source                     string
	Reason                     string
	VersionRaised              bool
	UserAgentRewritten         bool
	WebsocketUserAgentRemoved  bool
	ExpectedWebsocketUserAgent string
}

// NormalizeCodexClientVersion accepts the release-tag and model-minimum shapes
// used by the reference. A source must provide nonempty numeric segments: a
// malformed release or manifest must not manufacture an invalid product UA.
func NormalizeCodexClientVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "alpha") || strings.Contains(lower, "beta") || strings.Contains(lower, "rc") {
		return ""
	}
	if index := strings.LastIndex(lower, "v"); index >= 0 {
		raw = raw[index+1:]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	for _, part := range strings.Split(raw, ".") {
		if part == "" {
			return ""
		}
		for _, char := range part {
			if char < '0' || char > '9' {
				return ""
			}
		}
	}
	return raw
}

// CompareCodexClientVersions compares normalized release and manifest versions.
// Presented header values use a different, leading-digit comparison below.
func CompareCodexClientVersions(a, b string) int {
	return compareCodexClientVersionParts(NormalizeCodexClientVersion(a), NormalizeCodexClientVersion(b), false)
}

// RequiredCodexClientVersion resolves a single immutable version-source snapshot.
// Callers own fetching, model-key selection and monotonic cache updates. A valid
// official version replaces the emergency floor even when it is lower.
func RequiredCodexClientVersion(official, modelMinimum string) string {
	base := NormalizeCodexClientVersion(official)
	minimum := NormalizeCodexClientVersion(modelMinimum)
	if base == "" {
		base = CodexClientVersionEmergencyFloor
	}
	if minimum == "" || CompareCodexClientVersions(base, minimum) >= 0 {
		return base
	}
	return minimum
}

// ApplyCodexClientVersionHeaders applies the reference's presented-version rule
// to a request-owned map. The caller must first resolve the actual OAuth branch
// and effective mode; off and excluded requests must not invoke this function.
// It performs no configuration reads, I/O, clock access or shared-state changes.
// The required value is a normalized snapshot from RequiredCodexClientVersion.
func ApplyCodexClientVersionHeaders(headers http.Header, required string, websocket bool) CodexClientVersionResult {
	result := CodexClientVersionResult{Source: "missing", Reason: "no_headers"}
	if headers == nil {
		return result
	}
	result.Reason = "no_requirement"
	if required != "" {
		current := strings.TrimSpace(headers.Get("Version"))
		if current != "" {
			result.Source = "version"
		} else {
			current = codexClientVersionFromUserAgent(headers.Get("User-Agent"))
			if current != "" {
				result.Source = "user_agent"
			}
		}
		if current != "" && compareCodexClientVersionParts(strings.TrimSpace(current), strings.TrimSpace(required), true) >= 0 {
			result.Reason = "current_sufficient"
		} else {
			headers.Set("Version", required)
			result.VersionRaised = true
			result.Reason = "raised"
			if agent := headers.Get("User-Agent"); agent != "" {
				replaced := replaceCodexClientVersionInUserAgent(agent, required)
				result.UserAgentRewritten = replaced != agent
				headers.Set("User-Agent", replaced)
			}
		}
	}
	if websocket {
		_, result.WebsocketUserAgentRemoved = headers[http.CanonicalHeaderKey("User-Agent")]
		headers.Del("User-Agent")
		result.ExpectedWebsocketUserAgent = CodexWebsocketTransportUserAgent
	}
	return result
}

func compareCodexClientVersionParts(a, b string, leadingDigits bool) int {
	ap, bp := strings.Split(a, "."), strings.Split(b, ".")
	count := len(ap)
	if len(bp) > count {
		count = len(bp)
	}
	for i := 0; i < count; i++ {
		ai, bi := codexClientVersionPart(ap, i, leadingDigits), codexClientVersionPart(bp, i, leadingDigits)
		if ai < bi {
			return -1
		}
		if ai > bi {
			return 1
		}
	}
	return 0
}

func codexClientVersionPart(parts []string, index int, leadingDigits bool) int {
	if index >= len(parts) {
		return 0
	}
	part := parts[index]
	if leadingDigits {
		part = strings.TrimSpace(part)
		end := 0
		for end < len(part) && part[end] >= '0' && part[end] <= '9' {
			end++
		}
		if end == 0 {
			return 0
		}
		part = part[:end]
	}
	value, errParse := strconv.Atoi(part)
	if errParse != nil {
		return 0
	}
	return value
}

func codexClientVersionFromUserAgent(agent string) string {
	agent = strings.TrimSpace(agent)
	start, end, ok := codexClientVersionUserAgentSpan(agent)
	if !ok {
		return ""
	}
	return agent[start:end]
}

func replaceCodexClientVersionInUserAgent(agent, version string) string {
	start, end, ok := codexClientVersionUserAgentSpan(agent)
	if !ok {
		if parsed, valid := parseCodexProductAgent(agent); valid && parsed.key == "codex_desktop" {
			return agent
		}
		return "codex_cli_rs/" + version
	}
	return agent[:start] + version + agent[end:]
}

func codexClientVersionUserAgentSpan(agent string) (start, end int, ok bool) {
	parsed, valid := parseCodexProductAgent(agent)
	if !valid || parsed.versionStart < 0 {
		return 0, 0, false
	}
	return parsed.versionStart, parsed.versionEnd, true
}

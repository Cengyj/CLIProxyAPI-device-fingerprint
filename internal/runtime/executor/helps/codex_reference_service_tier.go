package helps

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"golang.org/x/net/http/httpguts"
)

// ResolveCodexReferenceServiceTierPolicy reads a captured credential's existing
// tier metadata. Key priority takes precedence over attribute/metadata storage;
// an unknown non-empty value still wins and selects the default drop behavior.
// The caller owns the effective convergence mode and actual OAuth branch guard.
func ResolveCodexReferenceServiceTierPolicy(attributes map[string]string, metadata map[string]any) string {
	for _, key := range []string{"codex_service_tier", "service_tier", "codex-service-tier"} {
		if value := strings.ToLower(strings.TrimSpace(attributes[key])); value != "" {
			return value
		}
		if raw, ok := metadata[key].(string); ok {
			if value := strings.ToLower(strings.TrimSpace(raw)); value != "" {
				return value
			}
		}
	}
	return ""
}

// ApplyCodexReferenceServiceTierDoc applies the reference account policy before
// the final user payload rules. originalTier is read from the original client
// request, not its translated or already-configured body. An empty/null source
// falls back to the current document, while an unknown non-empty source drops.
// This helper does not decide mode, authentication, endpoint, or eligibility.
func ApplyCodexReferenceServiceTierDoc(doc *ojson.Doc, originalTier ojson.Result, policy string) error {
	if doc == nil {
		return nil
	}
	var tier string
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "priority", "fast":
		tier = "priority"
	case "ultrafast":
		tier = "ultrafast"
	case "flex":
		tier = "flex"
	case "pass":
		value := strings.ToLower(strings.TrimSpace(originalTier.String()))
		if value == "" {
			value = strings.ToLower(strings.TrimSpace(doc.Get("service_tier").String()))
		}
		switch value {
		case "priority", "fast":
			tier = "priority"
		case "ultrafast", "flex", "auto", "default", "scale":
			tier = value
		}
	}

	// Normal request validation rejects duplicate keys. Remove every occurrence
	// defensively so this focused rewrite cannot leave a hidden original tier.
	for doc.Get("service_tier").Exists() {
		if errDelete := doc.Delete("service_tier"); errDelete != nil {
			return fmt.Errorf("remove codex reference service tier: %w", errDelete)
		}
	}
	if tier != "" {
		if errSet := doc.Set("service_tier", tier); errSet != nil {
			return fmt.Errorf("set codex reference service tier: %w", errSet)
		}
	}
	return nil
}

// ApplyCodexReferenceRoutingHintDoc derives the gateway-owned hint from the
// final business document without changing it. Call only on enabled ordinary
// OAuth Responses paths, after auth/model headers and final user payload rules.
// Compact and dedicated image endpoints do not use this reference policy.
func ApplyCodexReferenceRoutingHintDoc(headers http.Header, finalDoc *ojson.Doc) {
	if headers == nil {
		return
	}
	const name = "X-Codex-Routing-Hint"
	for key := range headers {
		if strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
	if finalDoc == nil {
		return
	}
	model := strings.TrimSpace(finalDoc.Get("model").String())
	if model == "" || strings.ContainsAny(model, ";=") || !httpguts.ValidHeaderFieldValue(model) {
		return
	}
	hint := "model=" + model
	switch tier := finalDoc.Get("service_tier").String(); tier {
	case "priority", "ultrafast", "flex":
		hint += ";tier=" + tier
	}
	headers.Set(name, hint)
}

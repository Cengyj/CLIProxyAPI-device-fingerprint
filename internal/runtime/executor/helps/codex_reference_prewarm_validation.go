package helps

import "net/http"

// ValidateCodexReferencePrewarm checks local acknowledgements without deriving
// an outbound identity snapshot or evaluating business payload rules.
func ValidateCodexReferencePrewarm(payload []byte, headers http.Header) error {
	return codexIdentityCheckOriginalJSONKeys(payload, headers)
}

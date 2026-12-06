package auth

import "strings"

// CodexMetadataSubject reads the trusted credential metadata used by device
// identity and history ownership. Empty or non-string values fall through to
// the next alias. Token claims remain a separate authorization concern.
func CodexMetadataSubject(auth *Auth) (accountID, userID string) {
	if auth == nil {
		return "", ""
	}
	value := func(keys ...string) string {
		for _, key := range keys {
			if raw, ok := auth.Metadata[key].(string); ok {
				if trimmed := strings.TrimSpace(raw); trimmed != "" {
					return trimmed
				}
			}
		}
		return ""
	}
	return value("account_id", "accountId", "chatgpt_account_id"), value("chatgpt_user_id", "chatgptUserId")
}

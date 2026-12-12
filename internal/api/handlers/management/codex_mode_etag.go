package management

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

var errCodexCredentialChanged = errors.New("codex credential changed")

// A version covers the entire editable file, including other fields in the same draft.
// An outer OAuth grant can use the ordinary channel even if SIWC is also present.
func codexModeVersion(data []byte, current *coreauth.Auth) string {
	doc := ojson.GetBytesNoCopy(data, "@this")
	text := func(key string) string {
		value := doc.Get(key)
		if value.Type != ojson.String {
			return ""
		}
		return strings.TrimSpace(value.String())
	}
	if !strings.EqualFold(text("type"), "codex") || text("api_key") != "" || text("api-key") != "" {
		return ""
	}
	switch strings.ToLower(text("auth_kind")) {
	case "", "oauth", "oauth2":
	default:
		return ""
	}
	if text("access_token") == "" && text("refresh_token") == "" {
		return ""
	}
	if current != nil {
		// A file replacement can arrive before the watcher publishes the new grant.
		if !strings.EqualFold(current.Provider, "codex") || coreauth.CodexAuthUsesAPIKey(current) {
			return ""
		}
		for _, key := range []string{"access_token", "refresh_token", "account_id", "accountId", "chatgpt_account_id", "chatgpt_user_id", "chatgptUserId"} {
			value, _ := current.Metadata[key].(string)
			if text(key) != strings.TrimSpace(value) {
				return ""
			}
		}
	}
	return fmt.Sprintf("codex-%x", sha256.Sum256(data))
}

func checkCodexModeVersion(dir, name string, match []string, current *coreauth.Auth) error {
	if isUnsafeAuthFileName(name) || !strings.HasSuffix(strings.ToLower(name), ".json") {
		return errCodexCredentialChanged
	}
	data, errRead := os.ReadFile(filepath.Join(dir, name))
	if errRead != nil {
		if os.IsNotExist(errRead) {
			return errCodexCredentialChanged
		}
		return errors.New("could not verify credential version")
	}
	if version := codexModeVersion(data, current); version == "" || !ifMatchSatisfied(match, version) {
		return errCodexCredentialChanged
	}
	return nil
}

package helps

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

type codexIdentityHeadersKey struct{}

const (
	codexHeaderInstallation = iota
	codexHeaderSessionDash
	codexHeaderSessionUnderscore
	codexHeaderConversation
	codexHeaderThread
	codexHeaderWindow
	codexHeaderRequest
	codexHeaderTurn
	codexIdentityHeaderCount
)

var codexIdentityHeaderFields = [codexIdentityHeaderCount]struct{ key, kind string }{
	codexHeaderInstallation:      {"X-Codex-Installation-Id", "installation"},
	codexHeaderSessionDash:       {"Session-Id", "session"},
	codexHeaderSessionUnderscore: {"Session_id", "session"},
	codexHeaderConversation:      {"Conversation_id", "conversation"},
	codexHeaderThread:            {"Thread-Id", "thread"},
	codexHeaderWindow:            {"X-Codex-Window-Id", "window"},
	codexHeaderRequest:           {"X-Client-Request-Id", "request"},
	codexHeaderTurn:              {"X-Codex-Turn-Metadata", "turn"},
}

// Common wire spellings avoid allocation and repeated case-fold comparisons.
// The fallback retains EqualFold semantics for every other spelling.
func codexIdentityHeaderIndex(key string) int {
	switch key {
	case "X-Codex-Installation-Id", "x-codex-installation-id":
		return codexHeaderInstallation
	case "Session-Id", "session-id":
		return codexHeaderSessionDash
	case "Session_id", "session_id":
		return codexHeaderSessionUnderscore
	case "Conversation_id", "conversation_id":
		return codexHeaderConversation
	case "Thread-Id", "thread-id":
		return codexHeaderThread
	case "X-Codex-Window-Id", "x-codex-window-id":
		return codexHeaderWindow
	case "X-Client-Request-Id", "x-client-request-id":
		return codexHeaderRequest
	case "X-Codex-Turn-Metadata", "x-codex-turn-metadata":
		return codexHeaderTurn
	}
	if key == "" {
		return -1
	}
	for index, field := range codexIdentityHeaderFields {
		// ASCII initials only fold to their ASCII case counterpart. A Unicode
		// initial still takes the full EqualFold path, including long-s.
		if key[0] < 0x80 && key[0]|0x20 != field.key[0]|0x20 {
			continue
		}
		if strings.EqualFold(key, field.key) {
			return index
		}
	}
	return -1
}

func codexIdentityHeaderValues(headers http.Header, name string) []string {
	keys := make([]string, 0, 1)
	for key := range headers {
		if strings.EqualFold(key, name) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		out = append(out, headers[key]...)
	}
	return out
}

func codexIdentityHeaderValue(headers http.Header, name string) string {
	// Select the first spelling without copying values needed only by callers
	// that inspect every value. An empty first value still wins over later ones.
	var firstKey, value string
	found := false
	for key, values := range headers {
		if len(values) > 0 && strings.EqualFold(key, name) && (!found || key < firstKey) {
			firstKey, value, found = key, values[0], true
		}
	}
	return strings.TrimSpace(value)
}

func codexIdentitySetHeader(headers http.Header, name, value string) {
	for key := range headers {
		if strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
	headers.Set(name, value)
}

// Facts only describe an unchanged header map within one adapter call. The
// selected key distinguishes a blank first value from a missing value slice.
type codexIdentityHeaderFact struct {
	key, value string
}

func codexIdentityAnalyzeHeaders(headers http.Header) [codexIdentityHeaderCount]codexIdentityHeaderFact {
	var facts [codexIdentityHeaderCount]codexIdentityHeaderFact
	for key, values := range headers {
		if len(values) == 0 {
			continue
		}
		index := codexIdentityHeaderIndex(key)
		if index < 0 {
			continue
		}
		if facts[index].key == "" || key < facts[index].key {
			facts[index] = codexIdentityHeaderFact{key: key, value: strings.TrimSpace(values[0])}
		}
	}
	return facts
}

type codexIdentityHeaderMask uint16

func (m codexIdentityHeaderMask) has(index int) bool {
	return m&(1<<index) != 0
}

func codexIdentityExplicitHeaderMask(operator http.Header, overrides map[string]string) codexIdentityHeaderMask {
	var mask codexIdentityHeaderMask
	for key, values := range operator {
		if index := codexIdentityHeaderIndex(key); index >= 0 && len(values) > 0 {
			mask |= 1 << index
		}
	}
	for key := range overrides {
		// A model override remains explicit even when its value is empty.
		if index := codexIdentityHeaderIndex(key); index >= 0 {
			mask |= 1 << index
		}
	}
	return mask
}

func codexIdentityRestoreHeaders(headers, saved http.Header) {
	for key := range headers {
		if codexIdentityHeaderIndex(key) >= 0 {
			delete(headers, key)
		}
	}
	for key, values := range saved {
		if codexIdentityHeaderIndex(key) >= 0 {
			headers[key] = append([]string(nil), values...)
		}
	}
}

func codexIdentitySaveHeaders(headers http.Header) http.Header {
	saved := make(http.Header)
	for key, values := range headers {
		if codexIdentityHeaderIndex(key) >= 0 {
			saved[key] = append([]string(nil), values...)
		}
	}
	return saved
}

// ApplyCodexIdentityHeaders is the final identity header adapter. Explicit
// operator/model values retain precedence. Analysis, decisions and writes are
// local to this call; encoding retries restore the independently owned snapshot.
func ApplyCodexIdentityHeaders(request *http.Request, auth *coreauth.Auth, original http.Header, model string, body []byte) {
	if request == nil {
		return
	}
	snapshot, _ := request.Context().Value(codexIdentityContextKey{}).(*CodexIdentitySnapshot)
	if snapshot == nil || snapshot.validationOnly {
		return
	}
	if request.Header == nil {
		request.Header = make(http.Header)
	}
	if saved, ok := request.Context().Value(codexIdentityHeadersKey{}).(http.Header); ok {
		codexIdentityRestoreHeaders(request.Header, saved)
		return
	}
	operator := (&http.Request{Header: make(http.Header)}).WithContext(request.Context())
	if auth != nil {
		util.ApplyCustomHeadersFromAttrs(operator, auth.Attributes, original)
	}
	overrides := registry.ModelOverrideHeaders(model)
	current := codexIdentityAnalyzeHeaders(request.Header)
	source := codexIdentityAnalyzeHeaders(original)
	explicit := codexIdentityExplicitHeaderMask(operator.Header, overrides)
	var mapped [codexIdentityHeaderCount]string
	var replace codexIdentityHeaderMask
	// Diagnostic collection is independent of projection and retry snapshots.
	var partialFields map[string]bool
	if log.IsLevelEnabled(log.DebugLevel) {
		partialFields = make(map[string]bool)
	}
	for index, field := range codexIdentityHeaderFields {
		old := current[index].value
		add := source[index].value != "" && !(snapshot.websocket && field.kind == "turn")
		if old == "" && !add {
			continue
		}
		if explicit.has(index) {
			if partialFields != nil {
				partialFields[field.kind] = true
			}
			continue
		}
		value := snapshot.values[field.kind]
		if field.kind == "turn" {
			if old == "" {
				old = source[index].value
			}
			var err error
			value, _, err = snapshot.projectTurn(old)
			if err != nil {
				if partialFields != nil {
					partialFields[field.kind] = true
				}
				continue
			}
		} else if value == "" {
			continue
		}
		mapped[index] = value
		replace |= 1 << index
	}
	// Each field owns a disjoint case-fold group, so all decisions can precede
	// writes. Unknown headers and distinct dash/underscore aliases stay intact.
	if replace != 0 {
		for key := range request.Header {
			if index := codexIdentityHeaderIndex(key); index >= 0 && replace.has(index) {
				delete(request.Header, key)
			}
		}
		for index, field := range codexIdentityHeaderFields {
			if replace.has(index) {
				request.Header.Set(field.key, mapped[index])
			}
		}
	}
	if partialFields != nil {
		codexIdentityBodyPartialFields(snapshot, body, partialFields)
		logCodexIdentityPartial(request.Context(), snapshot, partialFields)
	}
	saved := codexIdentitySaveHeaders(request.Header)
	*request = *request.WithContext(context.WithValue(request.Context(), codexIdentityHeadersKey{}, saved))
}

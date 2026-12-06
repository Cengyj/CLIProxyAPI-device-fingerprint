package helps

import (
	"context"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

// CheckCodexIdentityFinalHeaders validates the actual late-written header set.
// Custom credential and model headers are checked after their normal precedence
// has been applied; validation never repairs or rewrites operator values.
func CheckCodexIdentityFinalHeaders(ctx context.Context, headers http.Header) error {
	if CodexIdentityFromContext(ctx) == nil {
		return nil
	}
	for _, value := range codexIdentityHeaderValues(headers, "X-Codex-Turn-Metadata") {
		if errKeys := codexIdentityCheckTurnJSONKeys(value); errKeys != nil {
			return errKeys
		}
	}
	return nil
}

func codexIdentitySubjectHasSeparator(parts ...string) bool {
	for _, part := range parts {
		if strings.ContainsRune(part, '\x1f') {
			return true
		}
	}
	return false
}

// Request objects are interpreted by several protocol and history consumers.
// Their decoded member names must be unique; ordinary text and tool argument
// strings retain their existing interpretation and are not re-parsed.
func codexIdentityCheckJSONKeys(raw []byte) error {
	if len(raw) == 0 || !ojson.ValidBytes(raw) {
		return nil
	}
	root := ojson.ParseBytes(raw)
	if errKeys := codexIdentityCheckJSONValueKeys(root); errKeys != nil {
		return errKeys
	}
	if turn := root.Get("client_metadata.x-codex-turn-metadata"); turn.Type == ojson.String {
		return codexIdentityCheckTurnJSONKeys(turn.String())
	}
	return nil
}

func codexIdentityCheckTurnJSONKeys(raw string) error {
	if !ojson.Valid(raw) {
		return nil
	}
	root := ojson.Parse(raw)
	if !root.IsObject() {
		return nil
	}
	seen := make(map[string]bool)
	var failure error
	root.ForEach(func(key, _ ojson.Result) bool {
		name := key.String()
		if !codexIdentityTurnSemanticKey(name) {
			return true
		}
		if seen[name] {
			failure = &codexIdentityError{"duplicate JSON key in turn metadata"}
			return false
		}
		seen[name] = true
		return true
	})
	return failure
}

// These top-level fields are read by identity, session/history or the turn
// protocol. Unknown fields are opaque extensions, including nested objects.
func codexIdentityTurnSemanticKey(name string) bool {
	switch name {
	case "installation_id", "session_id", "thread_id", "window_id",
		"prompt_cache_key", "parent_thread_id", "forked_from_thread_id", "forked_from_id",
		"agent_name", "subagent_kind", "turn_id", "turn_started_at_unix_ms":
		return true
	default:
		return false
	}
}

// Internal readers and the reference select the first decoded member. Make
// that choice unique before projection so no alternative original identity
// survives for an upstream parser to select. Preserve opaque extensions and
// their lexical JSON, including number precision and duplicate unknown names.
func codexIdentityNormalizeTurnDoc(doc *ojson.Doc, root ojson.Result) error {
	if !root.IsObject() {
		return nil
	}
	type member struct {
		name, raw string
		count     int
	}
	var members []member
	indexes := make(map[string]int)
	root.ForEach(func(key, value ojson.Result) bool {
		name := key.String()
		if !codexIdentityTurnSemanticKey(name) {
			return true
		}
		if i, ok := indexes[name]; ok {
			members[i].count++
		} else {
			indexes[name] = len(members)
			members = append(members, member{name: name, raw: value.Raw, count: 1})
		}
		return true
	})
	for _, entry := range members {
		if entry.count < 2 {
			continue
		}
		for i := 0; i < entry.count; i++ {
			if errDelete := doc.Delete(entry.name); errDelete != nil {
				return errDelete
			}
		}
		if errSet := doc.SetRaw(entry.name, entry.raw); errSet != nil {
			return errSet
		}
	}
	return nil
}

func codexIdentityCheckJSONValueKeys(root ojson.Result) error {
	stack := []ojson.Result{root}
	for len(stack) > 0 {
		value := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !value.IsObject() && !value.IsArray() {
			continue
		}
		var seen map[string]struct{}
		if value.IsObject() {
			seen = make(map[string]struct{})
		}
		var failure error
		value.ForEach(func(key, child ojson.Result) bool {
			name := key.String()
			if seen != nil {
				if _, found := seen[name]; found {
					failure = &codexIdentityError{"duplicate JSON key"}
					return false
				}
				seen[name] = struct{}{}
			}
			if child.IsObject() || child.IsArray() {
				stack = append(stack, child)
			}
			return true
		})
		if failure != nil {
			return failure
		}
	}
	return nil
}

func codexIdentityCheckOriginalJSONKeys(raw []byte, headers http.Header) error {
	if len(raw) == 0 || !ojson.ValidBytes(raw) {
		return nil
	}
	// Turn strings are normalized only if they will be projected. The selected
	// first header value is projected later; unused header values never reach
	// upstream. Final checks independently validate every actual outgoing value.
	return codexIdentityCheckJSONValueKeys(ojson.ParseBytes(raw))
}

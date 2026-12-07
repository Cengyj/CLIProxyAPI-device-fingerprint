package helps

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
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
	root, errKeys := codexIdentityCheckObjectKeys(raw)
	if errKeys != nil {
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
// Returned projection values describe the normalized first members and are
// usable only after every normalization edit has succeeded.
func codexIdentityNormalizeTurnDoc(doc *ojson.Doc, root ojson.Result) ([len(codexIdentityTurnFields)]ojson.Result, error) {
	var originals [len(codexIdentityTurnFields)]ojson.Result
	if !root.IsObject() {
		return originals, nil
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
			for i, field := range codexIdentityTurnFields {
				if name == field.key {
					originals[i] = value
					break
				}
			}
		}
		return true
	})
	for _, entry := range members {
		if entry.count < 2 {
			continue
		}
		for i := 0; i < entry.count; i++ {
			if errDelete := doc.Delete(entry.name); errDelete != nil {
				return originals, errDelete
			}
		}
		if errSet := doc.SetRaw(entry.name, entry.raw); errSet != nil {
			return originals, errSet
		}
	}
	return originals, nil
}

// The root and all member names borrow raw only during synchronous validation.
// The caller can inspect the final turn in that same root before releasing raw.
func codexIdentityCheckObjectKeys(raw []byte) (ojson.Result, error) {
	if len(raw) == 0 || !ojson.ValidBytes(raw) {
		return ojson.Result{}, nil
	}
	root := util.ParseGJSONBytesNoCopy(raw)
	if !root.IsObject() && !root.IsArray() {
		return root, nil
	}
	var containers [16]string
	stack := append(containers[:0], root.Raw)
	for len(stack) > 0 {
		value := ojson.Result{Type: ojson.JSON, Raw: stack[len(stack)-1]}
		stack = stack[:len(stack)-1]
		var keys codexObjectMemberNames
		unique := true
		value.ForEach(func(key, child ojson.Result) bool {
			if key.Type == ojson.String && !keys.add(key.Str) {
				unique = false
				return false
			}
			if child.Type == ojson.JSON {
				stack = append(stack, child.Raw)
			}
			return true
		})
		if !unique {
			return ojson.Result{}, &codexIdentityError{"duplicate JSON key"}
		}
	}
	return root, nil
}

// Most protocol and schema objects fit in the local set. Wide objects switch
// to a hash table so validation of untrusted input stays linear in member count.
type codexObjectMemberNames struct {
	local [16]string
	count int
	wide  map[string]struct{}
}

func (names *codexObjectMemberNames) add(key string) bool {
	if names.wide == nil {
		if names.count < len(names.local) {
			if slices.Contains(names.local[:names.count], key) {
				return false
			}
			names.local[names.count] = key
			names.count++
			return true
		}
		names.wide = make(map[string]struct{}, names.count+1)
		for _, name := range names.local {
			names.wide[name] = struct{}{}
		}
	}
	count := len(names.wide)
	names.wide[key] = struct{}{}
	return len(names.wide) != count
}

func codexIdentityCheckOriginalJSONKeys(raw []byte, _ http.Header) error {
	// Turn strings are normalized only if they will be projected. The selected
	// first header value is projected later; unused header values never reach
	// upstream. Final checks independently validate every actual outgoing value.
	_, errKeys := codexIdentityCheckObjectKeys(raw)
	return errKeys
}

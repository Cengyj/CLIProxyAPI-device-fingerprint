package helps

import (
	"errors"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

type codexIdentityError struct{ reason string }

func (e *codexIdentityError) Error() string       { return "codex identity convergence: " + e.reason }
func (*codexIdentityError) StatusCode() int       { return http.StatusBadRequest }
func (*codexIdentityError) IsRequestScoped() bool { return true }
func (*codexIdentityError) IsRequestStop() bool   { return true }

func IsCodexIdentityError(err error) bool {
	var target *codexIdentityError
	return errors.As(err, &target)
}

func (s *CodexIdentitySnapshot) CheckOriginal(raw []byte) error {
	return s.checkOriginal(raw, nil)
}

func (s *CodexIdentitySnapshot) checkOriginal(raw []byte, fields *codexInputFields) error {
	if s == nil || len(raw) == 0 {
		return nil
	}
	root := ojson.GetBytesNoCopy(raw, "@this")
	if !ojson.ValidBytes(raw) {
		// Preserve the legacy best-effort cache lookup, without treating
		// incomplete input as evidence for a thread relationship.
		if fields != nil && s.Projects() {
			*fields = codexReadInputFields(root)
			fields.invalid = true
		}
		return nil
	}
	return s.checkJSONKeys(root, nil, fields)
}

// CheckHeaders validates the actual late-written header set.
// Custom credential and model headers are checked after their normal precedence
// has been applied; validation never repairs or rewrites operator values.
func (s *CodexIdentitySnapshot) CheckHeaders(headers http.Header) error {
	if s == nil {
		return nil
	}
	for name, values := range headers {
		if !strings.EqualFold(name, "X-Codex-Turn-Metadata") {
			continue
		}
		for _, value := range values {
			if errKeys := codexIdentityCheckTurnJSONKeys(value); errKeys != nil {
				return errKeys
			}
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
func (s *CodexIdentitySnapshot) CheckBody(raw []byte) error {
	_, _, err := s.CheckFrame(raw, false)
	return err
}

type codexFrameHistory struct {
	parent       string
	continuation bool
	newOwner     bool
}

// CheckFrame reads the final history and turn fields during duplicate-key
// validation. A transition out of device mode still cannot reuse its socket.
func (s *CodexIdentitySnapshot) CheckFrame(raw []byte, newOwner bool) (string, bool, error) {
	history := codexFrameHistory{newOwner: newOwner}
	if s == nil {
		if newOwner {
			// Leaving a device socket only needs a continuity check. Inspect
			// every spelling accepted by history repair, without validating
			// or projecting the next credential's identity fields.
			ojson.GetBytesNoCopy(raw, "@this").ForEach(func(key, child ojson.Result) bool {
				history.observe(codexHistoryField(key.String()), child)
				return !history.continuation
			})
		}
		return history.parent, history.continuation, nil
	}
	if len(raw) == 0 || !ojson.ValidBytes(raw) {
		return "", false, nil
	}
	err := s.checkJSONKeys(ojson.GetBytesNoCopy(raw, "@this"), &history, nil)
	return history.parent, history.continuation, err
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

// Most message and tool objects have fewer than eight keys. Compare those
// decoded names directly and switch to a map only for wider containers.
type codexObjectKeys struct {
	small [8]string
	n     int
	wide  map[string]struct{}
}

func (k *codexObjectKeys) add(name string) bool {
	if k.wide == nil {
		for _, prev := range k.small[:k.n] {
			if name == prev {
				return false
			}
		}
		if k.n < len(k.small) {
			k.small[k.n] = name
			k.n++
			return true
		}
		k.wide = make(map[string]struct{}, 16)
		for _, prev := range k.small {
			k.wide[prev] = struct{}{}
		}
	}
	if _, ok := k.wide[name]; ok {
		return false
	}
	k.wide[name] = struct{}{}
	return true
}

func (s *CodexIdentitySnapshot) checkJSONKeys(root ojson.Result, final *codexFrameHistory, fields *codexInputFields) error {
	// Walk common arrays depth-first, without retaining a slice per element.
	// Spill very deep containers instead of recursing on unbounded input.
	var pending []string
	if err := s.checkContainer(root, final, fields, 0, &pending); err != nil {
		return err
	}
	for len(pending) > 0 {
		last := len(pending) - 1
		value := ojson.Parse(pending[last])
		pending = pending[:last]
		if err := s.checkContainer(value, final, nil, 1, &pending); err != nil {
			return err
		}
	}
	return nil
}

func (s *CodexIdentitySnapshot) checkContainer(value ojson.Result, final *codexFrameHistory, fields *codexInputFields, depth int, pending *[]string) error {
	if value.Type != ojson.JSON {
		return nil
	}
	object := value.IsObject()
	var keys codexObjectKeys
	var failure error
	value.ForEach(func(key, child ojson.Result) bool {
		if object {
			name := key.String()
			if fields != nil {
				fields.read(name, child)
			}
			if depth == 0 && s.foldHistory {
				name = codexHistoryField(name)
			}
			if !keys.add(name) {
				failure = &codexIdentityError{"duplicate JSON key"}
				return false
			}
			if depth == 0 && (s.failover || final != nil) {
				if failure = s.checkRootField(name, child, final); failure != nil {
					return false
				}
			}
		}
		if child.Type == ojson.JSON {
			if depth >= 24 {
				*pending = append(*pending, child.Raw)
			} else {
				failure = s.checkContainer(child, final, nil, depth+1, pending)
			}
		}
		return failure == nil
	})
	return failure
}

// WS history repair treats just these root fields as case-insensitive.
func codexHistoryField(name string) string {
	switch {
	case strings.EqualFold(name, "input"):
		return "input"
	case strings.EqualFold(name, "previous_response_id"):
		return "previous_response_id"
	}
	return name
}

func (h *codexFrameHistory) observe(name string, value ojson.Result) {
	switch name {
	case "previous_response_id":
		h.parent = strings.TrimSpace(value.String())
		h.continuation = h.continuation || h.parent != ""
	case "type":
		h.continuation = h.continuation || strings.TrimSpace(value.String()) == "response.append"
	case "input":
		if !h.newOwner || h.continuation || !value.IsArray() {
			return
		}
		value.ForEach(func(_, item ojson.Result) bool {
			h.continuation = item.Get("type").String() == "reasoning" && item.Get("encrypted_content").Exists()
			return !h.continuation
		})
	}
}

// A parent pointer or encrypted reasoning from the failed account cannot
// authorize a turn on the replacement account. Never edit the caller's items.
func (s *CodexIdentitySnapshot) checkRootField(name string, value ojson.Result, final *codexFrameHistory) error {
	if name == "client_metadata" && final != nil {
		if turn := value.Get("x-codex-turn-metadata"); turn.Type == ojson.String {
			return codexIdentityCheckTurnJSONKeys(turn.String())
		}
	}
	if !s.foldHistory {
		return nil
	}
	if s.failover {
		final = &codexFrameHistory{newOwner: true}
	}
	final.observe(name, value)
	if s.failover && final.continuation {
		if name == "input" {
			return &codexIdentityError{"credential changed; resend full input without encrypted reasoning"}
		}
		return &codexIdentityError{"credential changed; resend full input without a previous response"}
	}
	return nil
}

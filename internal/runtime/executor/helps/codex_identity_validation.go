package helps

import (
	"crypto/sha256"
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
	_, err := s.CheckFrame(raw, false)
	return err
}

// CodexFrameCheck contains only facts about one finalized payload.
type CodexFrameCheck struct {
	Parent       string
	Continuation bool
	newOwner     bool
	thread       *CodexIdentitySnapshot
}

// CodexFullContext is only used at a discontinuity. Inspect the caller's
// original input as well as the final payload: a filter cannot turn an
// incremental operation into a request for a different account.
func CodexFullContext(raw []byte) bool {
	if !ojson.ValidBytes(raw) {
		return false
	}
	root := ojson.GetBytesNoCopy(raw, "@this")
	validation := CodexIdentitySnapshot{foldHistory: true}
	if !root.IsObject() || validation.checkJSONKeys(root, nil, nil) != nil {
		return false
	}
	h := CodexFrameCheck{newOwner: true}
	seen := false
	root.ForEach(func(key, value ojson.Result) bool {
		name := codexHistoryField(key.String())
		if name == "input" {
			seen = value.Type == ojson.String && strings.TrimSpace(value.String()) != "" || value.IsArray() && value.Get("0").Exists()
		}
		h.observe(name, value)
		return !h.Continuation
	})
	return seen && !h.Continuation
}

// CheckFrame reads the final history and turn fields during duplicate-key
// validation. A transition out of device mode still cannot reuse its socket.
func (s *CodexIdentitySnapshot) CheckFrame(raw []byte, newOwner bool) (CodexFrameCheck, error) {
	history := CodexFrameCheck{newOwner: newOwner}
	if s == nil {
		if newOwner {
			// A non-projecting socket only needs a continuity check. Inspect
			// every spelling accepted by history repair, without validating
			// or projecting the next credential's identity fields.
			ojson.GetBytesNoCopy(raw, "@this").ForEach(func(key, child ojson.Result) bool {
				history.observe(codexHistoryField(key.String()), child)
				return !history.Continuation
			})
		}
		return history, nil
	}
	if len(raw) == 0 || !ojson.ValidBytes(raw) {
		return history, nil
	}
	var fields codexInputFields
	var capture *codexInputFields
	if s.thread != nil || s.checkedArray != nil {
		fields.source = raw
		capture = &fields
	}
	if err := s.checkJSONKeys(ojson.GetBytesNoCopy(raw, "@this"), &history, capture); err != nil {
		return CodexFrameCheck{}, err
	}
	if s.thread != nil && s.thread.matchesFinal(&fields.codexThreadFields) {
		history.thread = s
	}
	return history, nil
}

func codexIdentityCheckTurnJSONKeys(raw string) error {
	if ojson.Valid(raw) && duplicateCodexTurnKey(ojson.Parse(raw)) {
		return &codexIdentityError{"duplicate JSON key in turn metadata"}
	}
	return nil
}

func duplicateCodexTurnKey(root ojson.Result) bool {
	if !root.IsObject() {
		return false
	}
	var seen uint16
	duplicate := false
	root.ForEach(func(key, _ ojson.Result) bool {
		field := codexTurnKey(key.String())
		duplicate = seen&field != 0
		seen |= field
		return !duplicate
	})
	return duplicate
}

// Only protocol keys occupy bits. Unknown extensions remain opaque.
func codexTurnKey(name string) uint16 {
	switch name {
	case "installation_id":
		return 1 << 0
	case "session_id":
		return 1 << 1
	case "thread_id":
		return 1 << 2
	case "window_id":
		return 1 << 3
	case "prompt_cache_key":
		return 1 << 4
	case "parent_thread_id":
		return 1 << 5
	case "forked_from_thread_id":
		return 1 << 6
	case "forked_from_id":
		return 1 << 7
	case "agent_name":
		return 1 << 8
	case "subagent_kind":
		return 1 << 9
	case "turn_id":
		return 1 << 10
	case "turn_started_at_unix_ms":
		return 1 << 11
	}
	return 0
}

// Internal readers and the reference select the first decoded member. Make
// that choice unique before projection so no alternative original identity
// survives for an upstream parser to select. Preserve opaque extensions and
// their lexical JSON, including number precision and duplicate unknown names.
func codexIdentityNormalizeTurnDoc(doc *ojson.Doc, root ojson.Result) error {
	if !duplicateCodexTurnKey(root) {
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
		if codexTurnKey(name) == 0 {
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

// Only reuse a completed uniqueness check for an unchanged large subtree.
// Keep no source bytes or parser views past the input stage.
type codexCheckedArray struct {
	name string
	size int
	sum  [32]byte
}

func arrayBytes(raw []byte, value ojson.Result) []byte {
	start := value.Index
	if start < 0 || len(value.Raw) > len(raw)-start {
		return nil
	}
	part := raw[start : start+len(value.Raw)]
	if string(part) != value.Raw {
		return nil
	}
	return part
}

func checkedCodexArray(raw []byte, input, tools ojson.Result) *codexCheckedArray {
	name, value := "input", input
	if len(tools.Raw) > len(input.Raw) {
		name, value = "tools", tools
	}
	if len(value.Raw) < 4096 || !value.IsArray() {
		return nil
	}
	part := arrayBytes(raw, value)
	if part == nil {
		return nil
	}
	return &codexCheckedArray{name, len(part), sha256.Sum256(part)}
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

func (s *CodexIdentitySnapshot) checkJSONKeys(root ojson.Result, final *CodexFrameCheck, fields *codexInputFields) error {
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

func (s *CodexIdentitySnapshot) checkContainer(value ojson.Result, final *CodexFrameCheck, fields *codexInputFields, depth int, pending *[]string) error {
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
				if a := s.checkedArray; final != nil && fields != nil && a != nil && a.name == name && a.size == len(child.Raw) && a.sum == sha256.Sum256(arrayBytes(fields.source, child)) {
					return true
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

// CodexHistoryParent reads the decoded top-level key using the same rules
// as WS tool repair. Two spellings cannot establish a unique predecessor.
func CodexHistoryParent(raw []byte) (parent string, unique bool) {
	seen := false
	unique = true
	ojson.GetBytesNoCopy(raw, "@this").ForEach(func(k, v ojson.Result) bool {
		if codexHistoryField(k.String()) != "previous_response_id" {
			return true
		}
		if seen {
			unique = false
			return false
		}
		seen = true
		parent = strings.TrimSpace(v.String())
		return true
	})
	return parent, unique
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

func (h *CodexFrameCheck) observe(name string, value ojson.Result) {
	switch name {
	case "previous_response_id":
		h.Parent = strings.TrimSpace(value.String())
		h.Continuation = h.Continuation || h.Parent != ""
	case "type":
		h.Continuation = h.Continuation || strings.TrimSpace(value.String()) == "response.append"
	case "input":
		if !h.newOwner || h.Continuation || !value.IsArray() {
			return
		}
		var calls map[string]string
		pending := 0
		value.ForEach(func(_, item ojson.Result) bool {
			kind := item.Get("type")
			if !item.IsObject() || kind.Exists() && kind.Type != ojson.String {
				h.Continuation = true
				return false
			}
			switch kind.String() {
			case "", "message":
				role, content := item.Get("role"), item.Get("content")
				h.Continuation = role.Type != ojson.String || strings.TrimSpace(role.String()) == "" || !codexHasMessageContent(content)
			case "reasoning":
				h.Continuation = item.Get("encrypted_content").Exists()
			case "item_reference":
				h.Continuation = true
			case "function_call", "custom_tool_call", "computer_call":
				call := item.Get("call_id")
				id := strings.TrimSpace(call.String())
				if _, duplicate := calls[id]; duplicate || call.Type != ojson.String || id == "" {
					h.Continuation = true
					return false
				}
				if calls == nil {
					calls = make(map[string]string)
				}
				calls[id] = kind.String()
				pending++
			case "function_call_output", "custom_tool_call_output", "computer_call_output":
				call := item.Get("call_id")
				id := strings.TrimSpace(call.String())
				h.Continuation = call.Type != ojson.String || calls[id]+"_output" != kind.String() || item.Get("output").Type == ojson.Null
				if !h.Continuation {
					calls[id] = ""
					pending--
				}
			}
			return !h.Continuation
		})
		h.Continuation = h.Continuation || pending != 0
	}
}

// A blank text part is not a fresh message. Keep non-text content and
// protocol extensions usable, including mixed text and image messages.
func codexHasMessageContent(content ojson.Result) bool {
	if content.Type == ojson.String {
		return strings.TrimSpace(content.String()) != ""
	}
	if !content.IsArray() || !content.Get("0").IsObject() {
		return false
	}
	found := false
	content.ForEach(func(_, part ojson.Result) bool {
		if !part.IsObject() {
			return true
		}
		switch strings.TrimSpace(part.Get("type").String()) {
		case "", "input_text", "output_text", "text":
			text := part.Get("text")
			found = text.Type == ojson.String && strings.TrimSpace(text.String()) != ""
		default:
			found = true
		}
		return !found
	})
	return found
}

// A parent pointer or encrypted reasoning from the failed account cannot
// authorize a turn on the replacement account. Never edit the caller's items.
func (s *CodexIdentitySnapshot) checkRootField(name string, value ojson.Result, final *CodexFrameCheck) error {
	if name == "client_metadata" && final != nil {
		if turn := value.Get("x-codex-turn-metadata"); turn.Type == ojson.String {
			return codexIdentityCheckTurnJSONKeys(turn.String())
		}
	}
	if !s.foldHistory {
		return nil
	}
	if s.failover {
		final = &CodexFrameCheck{newOwner: true}
	}
	final.observe(name, value)
	if s.failover && final.Continuation {
		if name == "input" {
			return &codexIdentityError{"credential changed; resend full input without encrypted reasoning"}
		}
		return &codexIdentityError{"credential changed; resend full input without a previous response"}
	}
	return nil
}

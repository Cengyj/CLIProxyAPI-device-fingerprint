package helps

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
)

// Alias order is protocol priority, independent of member order on the wire.
type fingerprintAliases [2]string

func (a fingerprintAliases) first() string {
	if a[0] != "" {
		return a[0]
	}
	return a[1]
}

// Only the task's own carriers may override a parent value. Resolve each
// field independently so conflicting window aliases cannot mask a request ID.
func (a fingerprintAliases) childValue(nested fingerprintAliases, parent string) string {
	var selected string
	for _, value := range [...]string{a[0], a[1], nested[0], nested[1]} {
		if value == "" {
			continue
		}
		if selected != "" && selected != value {
			return ""
		}
		selected = value
	}
	if selected == parent {
		return ""
	}
	return strings.Clone(selected)
}

func (a fingerprintAliases) selectSource(dst, source *string, prefix, kind string) {
	if *dst != "" {
		return
	}
	if a[0] != "" {
		*dst, *source = a[0], prefix+kind+"_id"
	} else if a[1] != "" {
		*dst, *source = a[1], prefix+kind+"-id"
	}
}

// All fields here are borrowed and must stay local to CaptureCodexFingerprintInput.
type fingerprintCarriers struct {
	session, thread, window, request, turn fingerprintAliases
	embedded                               ojson.Result
}

func duplicateIdentity(name string) error {
	return &CodexFingerprintInputError{message: fmt.Sprintf("codex fingerprint: duplicate managed identity key %q", name)}
}

func readIdentityObject(root ojson.Result, out *fingerprintCarriers) error {
	if !root.IsObject() {
		return nil
	}
	seen := make(map[string]bool)
	var err error
	root.ForEach(func(key, v ojson.Result) bool {
		var slot *string
		switch key.Str {
		case "session_id":
			slot = &out.session[0]
		case "session-id":
			slot = &out.session[1]
		case "thread_id":
			slot = &out.thread[0]
		case "thread-id":
			slot = &out.thread[1]
		case "x-codex-window-id":
			slot = &out.window[0]
		case "window_id":
			slot = &out.window[1]
		case "x-client-request-id":
			slot = &out.request[0]
		case "client_request_id":
			slot = &out.request[1]
		case "turn_id":
			slot = &out.turn[0]
		case "turn-id":
			slot = &out.turn[1]
		case "x-codex-turn-metadata":
			out.embedded = v
		case "x-codex-installation-id", "installation_id", "turn_started_at_unix_ms":
		default:
			return true
		}
		if seen[key.Str] {
			err = duplicateIdentity(key.Str)
			return false
		}
		seen[key.Str] = true
		if slot != nil {
			*slot = fingerprintString(v)
		}
		return true
	})
	return err
}

func validateFingerprintObject(raw string) error {
	if raw == "" || !ojson.Valid(raw) {
		return nil
	}
	return readIdentityObject(ojson.Parse(raw), &fingerprintCarriers{})
}

type fingerprintRoot struct {
	session, thread fingerprintAliases
	flat            fingerprintCarriers
	metadataState   string
	hasCache        bool
}

// Read only root members and the declared metadata object. ForEach preserves
// duplicate occurrences and skips entire business subtrees without decoding them.
func readFingerprintRoot(raw []byte, isolated bool) (fingerprintRoot, error) {
	r := fingerprintRoot{metadataState: "missing"}
	root := util.ParseGJSONBytesNoCopy(raw)
	if !root.IsObject() {
		return r, nil
	}
	seen := make(map[string]bool)
	var err error
	root.ForEach(func(k, v ojson.Result) bool {
		switch k.Str {
		case "thread_id", "thread-id":
			if !isolated {
				return true
			}
			if k.Str == "thread_id" {
				r.thread[0] = fingerprintString(v)
			} else {
				r.thread[1] = fingerprintString(v)
			}
		case "session_id":
			r.session[0] = fingerprintString(v)
		case "session-id":
			r.session[1] = fingerprintString(v)
		case "prompt_cache_key":
			r.hasCache = true
		case "client_metadata":
			switch {
			case v.IsObject():
				r.metadataState = "object"
				if !seen[k.Str] {
					err = readIdentityObject(v, &r.flat)
				}
			case v.Type == ojson.Null:
				r.metadataState = "null"
			default:
				r.metadataState = "wrong-type"
			}
		case "x-codex-turn-metadata":
		default:
			return true
		}
		if seen[k.Str] {
			err = duplicateIdentity(k.Str)
			return false
		}
		seen[k.Str] = true
		return err == nil
	})
	// Malformed JSON is handled by the protocol parser, as before. Only
	// syntactically valid input can fail the managed duplicate policy.
	if err != nil && !ojson.ValidBytes(raw) {
		err = nil
	}
	return r, err
}

func readFingerprintEnvelope(raw string, out *fingerprintCarriers) (string, error) {
	switch {
	case raw == "":
		return "empty", nil
	case strings.TrimSpace(raw) == "":
		return "whitespace", nil
	case !ojson.Valid(raw):
		return "invalid-json", nil
	}
	root := ojson.Parse(raw)
	if !root.IsObject() {
		return "non-object-json", nil
	}
	err := readIdentityObject(root, out)
	out.window[0], out.window[1] = out.window[1], out.window[0]
	return "object-json", err
}

type fingerprintRole struct {
	session, thread                 string
	sessionConflict, threadConflict bool
}

func (r *fingerprintRole) add(s, t string) {
	if s != "" {
		if r.session == "" {
			r.session = s
		} else if r.session != s {
			r.sessionConflict = true
		}
	}
	if t != "" {
		if r.thread == "" {
			r.thread = t
		} else if r.thread != t {
			r.threadConflict = true
		}
	}
}

func (r *fingerprintRole) aliases(s, t fingerprintAliases) {
	r.add(s[0], t[0])
	r.add(s[1], t[1])
}

// Later headers may contradict the selected carrier. They cannot create a branch.
func (r *fingerprintRole) repeated(h http.Header, selected string) error {
	for k, values := range h {
		switch {
		case strings.EqualFold(k, "session-id"), strings.EqualFold(k, "session_id"):
			for _, v := range values {
				r.add(strings.TrimSpace(v), "")
			}
		case strings.EqualFold(k, "thread-id"), strings.EqualFold(k, "thread_id"):
			for _, v := range values {
				r.add("", strings.TrimSpace(v))
			}
		case strings.EqualFold(k, "x-codex-turn-metadata"):
			for _, v := range values {
				v = strings.TrimSpace(v)
				if v == "" || v == selected {
					continue
				}
				var other fingerprintCarriers
				if _, err := readFingerprintEnvelope(v, &other); err != nil {
					return err
				}
				r.aliases(other.session, other.thread)
			}
		}
	}
	return nil
}

// CaptureCodexFingerprintInput reads pre-translation carriers. Legacy headers
// use the first value, isolated-v2 takes the first nonblank value per spelling.
func CaptureCodexFingerprintInput(headers http.Header, body []byte, logicalSession string, includeEmbeddedSession ...bool) (CodexFingerprintInput, error) {
	isolated := len(includeEmbeddedSession) > 0 && includeEmbeddedSession[0]
	root, err := readFingerprintRoot(body, isolated)
	if err != nil {
		return CodexFingerprintInput{}, err
	}
	first := firstFingerprintHeader
	if isolated {
		first = firstNonemptyFingerprintHeader
	}
	hSession := fingerprintAliases{first(headers, "Session-Id"), first(headers, "Session_id")}
	hThread := fingerprintAliases{first(headers, "Thread-Id"), first(headers, "Thread_id")}
	in := CodexFingerprintInput{MetadataState: root.metadataState, BodyEmbeddedState: "missing", HeaderEmbeddedState: "missing", CacheSource: "absent"}
	if root.hasCache {
		in.CacheSource = "client-explicit-or-inherited"
	}
	in.Window = first(headers, "X-Codex-Window-Id")
	in.Request = first(headers, "X-Client-Request-Id")
	in.WindowHeader, in.RequestHeader = in.Window != "", in.Request != ""
	var head, nested fingerprintCarriers
	raw := first(headers, "X-Codex-Turn-Metadata")
	if raw != "" || fingerprintHasHeader(headers, "x-codex-turn-metadata") {
		in.HeaderEmbeddedState, err = readFingerprintEnvelope(raw, &head)
		if err != nil {
			return CodexFingerprintInput{}, err
		}
	}
	if v := root.flat.embedded; v.Exists() {
		switch v.Type {
		case ojson.Null:
			in.BodyEmbeddedState = "null"
		case ojson.String:
			in.BodyEmbeddedState, err = readFingerprintEnvelope(v.Str, &nested)
			if err != nil {
				return CodexFingerprintInput{}, err
			}
		default:
			in.BodyEmbeddedState = "wrong-type"
		}
	}
	for _, f := range []*fingerprintCarriers{&root.flat, &head, &nested} {
		if in.Window == "" {
			in.Window = f.window.first()
		}
		if in.Request == "" {
			in.Request = f.request.first()
		}
		if in.Turn == "" {
			in.Turn = f.turn.first()
		}
	}
	in.Session, in.Thread = hSession.first(), hThread.first()
	if in.Session != "" {
		in.SessionSource = "header:session-id"
		if hSession[0] == "" {
			in.SessionSource = "header:session_id"
		}
	}
	if in.Thread != "" {
		in.ThreadSource = "header:thread-id"
		if hThread[0] == "" {
			in.ThreadSource = "header:thread_id"
		}
	}
	root.flat.session.selectSource(&in.Session, &in.SessionSource, "body:client_metadata.", "session")
	root.session.selectSource(&in.Session, &in.SessionSource, "body:", "session")
	root.flat.thread.selectSource(&in.Thread, &in.ThreadSource, "body:client_metadata.", "thread")
	root.thread.selectSource(&in.Thread, &in.ThreadSource, "body:", "thread")
	if isolated {
		head.session.selectSource(&in.Session, &in.SessionSource, "header:embedded.", "session")
		nested.session.selectSource(&in.Session, &in.SessionSource, "body:embedded.", "session")
	}
	head.thread.selectSource(&in.Thread, &in.ThreadSource, "header:embedded.", "thread")
	nested.thread.selectSource(&in.Thread, &in.ThreadSource, "body:embedded.", "thread")
	if in.Session == "" && strings.TrimSpace(logicalSession) != "" {
		in.Session, in.SessionSource = strings.TrimSpace(logicalSession), "explicit-logical-session"
	}
	var parent, task fingerprintRole
	parent.aliases(hSession, hThread)
	parent.aliases(root.session, root.thread)
	parent.aliases(head.session, head.thread)
	task.aliases(root.flat.session, root.flat.thread)
	task.aliases(nested.session, nested.thread)
	if isolated {
		if errRepeated := parent.repeated(headers, raw); errRepeated != nil {
			return CodexFingerprintInput{}, errRepeated
		}
	}
	parent.add(in.Session, in.Thread)
	in.SessionConflict = parent.sessionConflict || task.sessionConflict || parent.session != "" && task.session != "" && parent.session != task.session
	in.ThreadConflict = parent.threadConflict || task.threadConflict || parent.thread != "" && task.thread != "" && parent.thread != task.thread
	if isolated && hSession.first() != "" && !parent.sessionConflict && !task.sessionConflict && task.session != "" && task.session != in.Session {
		in.ChildSession, in.SessionConflict = task.session, false
		in.childWindow = root.flat.window.childValue(nested.window, in.Window)
		in.childRequest = root.flat.request.childValue(nested.request, in.Request)
		// Only a distinct, unambiguous task session establishes a branch.
		// A thread disagreement by itself leaves transport priority intact.
		if !parent.threadConflict && !task.threadConflict && task.thread != "" && task.thread != in.Thread {
			in.ChildThread, in.ThreadConflict = strings.Clone(task.thread), false
		}
	}
	// The snapshot can outlive a large request or a recycled frame buffer.
	in.Session, in.ChildSession, in.Thread = strings.Clone(in.Session), strings.Clone(in.ChildSession), strings.Clone(in.Thread)
	in.Window, in.Request, in.Turn = strings.Clone(in.Window), strings.Clone(in.Request), strings.Clone(in.Turn)
	return in, nil
}

func (in *CodexFingerprintInput) taskThread() string {
	if in.ChildThread != "" {
		return in.ChildThread
	}
	return in.Thread
}

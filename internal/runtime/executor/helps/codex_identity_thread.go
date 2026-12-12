package helps

import (
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MoeForge/moego/ojson"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type codexThreadIDs struct {
	session, thread, parent string
	references              uint8
}

var codexTurnParents = [...]string{"parent_thread_id", "forked_from_thread_id"}

// These optional carriers stay in the original namespace. Their positions
// and decoded values must survive user rules exactly, including whitespace.
type codexParentEvidence struct {
	root                [4]string
	metadata, extraBody [3]string
}

func (e *codexParentEvidence) matches(parent string) bool {
	for _, group := range [][]string{e.root[:], e.metadata[:], e.extraBody[:]} {
		for _, value := range group {
			if value != "" && (parent == "" || strings.TrimSpace(value) != parent) {
				return false
			}
		}
	}
	return true
}

func (e *codexParentEvidence) clone() *codexParentEvidence {
	if *e == (codexParentEvidence{}) {
		return nil
	}
	next := *e
	for _, group := range [][]string{next.root[:], next.metadata[:], next.extraBody[:]} {
		for i, value := range group {
			group[i] = strings.Clone(value)
		}
	}
	return &next
}

type codexThreadFields struct {
	client  ojson.Result
	extra   codexParentEvidence
	invalid bool
}

func (f *codexThreadFields) read(name string, value ojson.Result) {
	record := func(dst *string, ref ojson.Result) {
		if !ref.Exists() {
			return
		}
		if codexThreadValue(ref) == "" {
			f.invalid = true
			return
		}
		*dst = ref.String()
	}
	switch name {
	case "client_metadata":
		f.client = value
	case "parent_thread_id":
		record(&f.extra.root[0], value)
	case "parentThreadId":
		record(&f.extra.root[1], value)
	case "parentThreadID":
		record(&f.extra.root[2], value)
	case "forked_from_thread_id":
		record(&f.extra.root[3], value)
	case "metadata", "extra_body":
		group := &f.extra.metadata
		if name == "extra_body" {
			group = &f.extra.extraBody
		}
		for i, key := range [...]string{"parent_thread_id", "parentThreadId", "forked_from_thread_id"} {
			record(&group[i], value.Get(key))
		}
	}
}

type codexThreadProjection struct {
	input, output codexThreadIDs
	marker        [32]byte
	extra         *codexParentEvidence
	parentExpiry  time.Time
	committed     atomic.Bool
}

func codexThreadValue(value ojson.Result) string {
	if value.Type != ojson.String {
		return ""
	}
	return strings.TrimSpace(value.String())
}

// Only thread-specific references agree on this namespace. A forked_from_id
// may refer to a different kind of object and is deliberately opaque.
func codexTurnThread(turn ojson.Result) codexThreadIDs {
	ids := codexThreadIDs{session: codexThreadValue(turn.Get("session_id")), thread: codexThreadValue(turn.Get("thread_id"))}
	for i, key := range codexTurnParents {
		if value := turn.Get(key); value.Exists() {
			parent := codexThreadValue(value)
			if parent == "" || parent == ids.thread || ids.parent != "" && parent != ids.parent {
				return codexThreadIDs{}
			}
			ids.parent = parent
			ids.references |= 1 << i
		}
	}
	return ids
}

func codexBodyThread(meta ojson.Result) codexThreadIDs {
	if !meta.Get("thread_id").Exists() {
		return codexThreadIDs{}
	}
	session, turn := codexBodySession(meta)
	if session == "" || !turn.Exists() {
		return codexThreadIDs{}
	}
	ids := codexTurnThread(turn)
	if ids.session != session || ids.thread == "" || ids.thread != codexThreadValue(meta.Get("thread_id")) {
		return codexThreadIDs{}
	}
	return ids
}

func (ids codexThreadIDs) accepts(headers http.Header, autoSession string) bool {
	var thread string
	consistent := func(id string) bool {
		if id == "" || id != ids.thread && id != ids.parent || thread != "" && thread != id {
			return false
		}
		thread = id
		return true
	}
	for name, values := range headers {
		key := strings.ToLower(name)
		for _, raw := range values {
			value := strings.TrimSpace(raw)
			switch key {
			case "session-id", "session_id":
				if value != ids.session && !(key == "session_id" && autoSession != "" && value == autoSession) {
					return false
				}
			case "thread-id", "thread_id":
				if !consistent(value) {
					return false
				}
			case "x-codex-parent-thread-id":
				if value == "" || value != ids.parent {
					return false
				}
			case "x-codex-turn-metadata":
				if !ojson.Valid(value) || codexIdentityCheckTurnJSONKeys(value) != nil {
					return false
				}
				h := codexTurnThread(ojson.Parse(value))
				if !consistent(h.thread) || h.session != ids.session || h.parent != "" && h.parent != ids.parent {
					return false
				}
			}
		}
	}
	return true
}

// A process-local observation proves only that this owner has sent a
// particular thread in this session. It grants no access to any transcript.
func (s *CodexIdentitySnapshot) prepareThread(opts coreexecutor.Options, fields *codexThreadFields) {
	if !s.hasCaller || s.failover || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return
	}
	execution := metadataString(opts.Metadata, coreexecutor.ExecutionSessionMetadataKey)
	if s.websocket && execution == "" {
		return
	}
	ids := codexBodyThread(fields.client)
	if ids.thread == "" || fields.invalid || !fields.extra.matches(ids.parent) || !ids.accepts(opts.Headers, "") {
		return
	}
	key := func(thread string) [32]byte {
		return codexIdentityDigest(s.owner, execution, ids.session, thread)
	}
	var expiry time.Time
	if ids.parent != "" {
		expiry = codexThreads.expiry(key(ids.parent))
		if expiry.Before(time.Now()) {
			return
		}
	}
	// The attempt may live on a duplex connection. Detach any input views.
	ids.session, ids.thread, ids.parent = strings.Clone(ids.session), strings.Clone(ids.thread), strings.Clone(ids.parent)
	s.thread = &codexThreadProjection{input: ids, marker: key(ids.thread), parentExpiry: expiry, output: codexThreadIDs{
		session:    codexReferenceScopedID(s.referenceScope, ids.session),
		thread:     codexReferenceScopedID(s.referenceScope, ids.thread),
		parent:     codexReferenceScopedID(s.referenceScope, ids.parent),
		references: ids.references,
	}}
	s.thread.extra = fields.extra.clone()
}

// RememberThread records a digest only after a successful HTTP response or
// WS write. Payload filters or overrides cannot create evidence for a thread
// that was never sent. A retry shares the original attempt's commit guard.
func (s *CodexIdentitySnapshot) RememberThread(headers http.Header, body []byte) {
	if s == nil || s.thread == nil {
		return
	}
	p := s.thread
	var fields codexThreadFields
	ojson.GetBytesNoCopy(body, "@this").ForEach(func(k, v ojson.Result) bool {
		fields.read(k.String(), v)
		return !fields.invalid
	})
	if fields.invalid || p.output != codexBodyThread(fields.client) {
		return
	}
	if p.extra == nil && fields.extra != (codexParentEvidence{}) || p.extra != nil && fields.extra != *p.extra {
		return
	}
	if !p.output.accepts(headers, s.cacheSession) || !p.committed.CompareAndSwap(false, true) {
		return
	}
	codexCacheCleanupOnce.Do(startCodexCacheCleanup)
	codexThreads.observe(p.marker, p.parentExpiry, time.Now())
}

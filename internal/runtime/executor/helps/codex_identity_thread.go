package helps

import (
	"context"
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
	session string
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
	socket        string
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
		index := codexThreadHeaderIndex(name)
		if index < 0 {
			continue
		}
		key := codexThreadHeaders[index]
		for _, raw := range values {
			value := strings.TrimSpace(raw)
			switch key {
			case "Session-Id", "Session_id":
				if value != ids.session && !(key == "Session_id" && autoSession != "" && value == autoSession) {
					return false
				}
			case "Thread-Id", "Thread_id":
				if !consistent(value) {
					return false
				}
			case "X-Codex-Parent-Thread-Id":
				if value == "" || value != ids.parent {
					return false
				}
			case "X-Codex-Turn-Metadata":
				if !ojson.Valid(value) {
					return false
				}
				turn := ojson.Parse(value)
				if duplicateCodexTurnKey(turn) {
					return false
				}
				h := codexTurnThread(turn)
				if !consistent(h.thread) || h.session != ids.session || h.parent != "" && h.parent != ids.parent {
					return false
				}
			}
		}
	}
	return true
}

var codexThreadHeaders = [...]string{"Session-Id", "Session_id", "Thread-Id", "Thread_id", "X-Codex-Turn-Metadata", "X-Codex-Parent-Thread-Id"}

func codexThreadHeaderIndex(key string) int {
	for i, name := range codexThreadHeaders {
		if strings.EqualFold(key, name) {
			return i
		}
	}
	return -1
}

type codexThreadInterceptKey struct{}

// Explicit writes are per-turn evidence, even if the value is identical
// to the static handshake. They cannot be used as proof of its root.
func (s *CodexIdentitySnapshot) WithThreadIntercept(ctx context.Context, update coreexecutor.RequestAfterAuthInterceptResponse) context.Context {
	if !s.Projects() {
		return ctx
	}
	for name := range update.Headers {
		if codexThreadHeaderIndex(name) >= 0 {
			return context.WithValue(ctx, codexThreadInterceptKey{}, true)
		}
	}
	for _, name := range update.ClearHeaders {
		if codexThreadHeaderIndex(name) >= 0 {
			return context.WithValue(ctx, codexThreadInterceptKey{}, true)
		}
	}
	return ctx
}

// Compare the actual evidence, not just the first header used by routing.
// A turn may supply the root even when it is omitted from the outbound dial.
func codexThreadHeaderDigest(headers http.Header, autoSession string) [32]byte {
	var parts [len(codexThreadHeaders)]string
	for key, values := range headers {
		i := codexThreadHeaderIndex(key)
		if i < 0 {
			continue
		}
		if len(values) != 1 || strings.TrimSpace(values[0]) == "" || parts[i] != "" {
			return [32]byte{}
		}
		parts[i] = values[0]
	}
	if parts[1] == autoSession {
		parts[1] = ""
	}
	return codexIdentityDigest(parts[:]...)
}

func (h CodexHandshake) threadKey(marker [32]byte) [32]byte {
	return codexIdentityDigest("ws", h.socket, string(marker[:]))
}

// A process-local observation proves only that this owner has sent a
// particular thread in this session. It grants no access to any transcript.
func (s *CodexIdentitySnapshot) prepareThread(opts coreexecutor.Options, fields *codexThreadFields, lookup func() CodexHandshake) {
	if !s.hasCaller || s.failover || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return
	}
	execution := metadataString(opts.Metadata, coreexecutor.ExecutionSessionMetadataKey)
	if s.websocket {
		if execution == "" {
			return
		}
		s.threadHeaders = codexThreadHeaderDigest(opts.Headers, "")
		if s.threadHeaders == ([32]byte{}) {
			return
		}
	}
	ids := codexBodyThread(fields.client)
	fields.session = ids.session
	if ids.thread == "" || fields.invalid || !fields.extra.matches(ids.parent) {
		return
	}
	key := func(thread string) [32]byte {
		return codexIdentityDigest(s.owner, execution, ids.session, thread)
	}
	var expiry time.Time
	var socket string
	if s.websocket {
		// The handshake describes a root, never a later frame's direct parent.
		root := readCodexIdentityInputs(opts.Headers, false).thread
		if root == "" {
			root = codexIdentityHeaderValue(opts.Headers, "Thread_id")
		}
		claim := codexThreadIDs{session: ids.session, thread: root}
		if !claim.accepts(opts.Headers, "") || root != "" && (root == ids.thread) != (ids.parent == "") {
			return
		}
		if ids.parent != "" {
			if lookup == nil {
				return
			}
			bound := lookup()
			if bound.socket == "" || !bound.SameSource(s) || bound.inbound != s.threadHeaders {
				return
			}
			socket = bound.socket
			expiry = codexThreads.expiry(bound.threadKey(key(ids.parent)))
			if root != "" && root != ids.parent {
				if until := codexThreads.expiry(bound.threadKey(key(root))); until.Before(expiry) {
					expiry = until
				}
			}
		}
	} else if !ids.accepts(opts.Headers, "") {
		return
	} else if ids.parent != "" {
		expiry = codexThreads.expiry(key(ids.parent))
	}
	if ids.parent != "" {
		if expiry.Before(time.Now()) {
			return
		}
	}
	// The attempt may live on a duplex connection. Detach any input views.
	ids.session, ids.thread, ids.parent = strings.Clone(ids.session), strings.Clone(ids.thread), strings.Clone(ids.parent)
	s.thread = &codexThreadProjection{input: ids, marker: key(ids.thread), socket: socket, parentExpiry: expiry, output: codexThreadIDs{
		session:    codexReferenceScopedID(s.referenceScope, ids.session),
		thread:     codexReferenceScopedID(s.referenceScope, ids.thread),
		parent:     codexReferenceScopedID(s.referenceScope, ids.parent),
		references: ids.references,
	}}
	s.thread.extra = fields.extra.clone()
}

// ThreadBound prevents a projected reference from following a redial.
func (s *CodexIdentitySnapshot) ThreadBound() bool {
	return s != nil && s.thread != nil && s.thread.socket != ""
}

// A synchronous attempt may have waited for a different turn to finish
// after resolving its parent. Verify the live socket again under the turn lock.
func (h CodexHandshake) HoldsThread(s *CodexIdentitySnapshot) bool {
	return s.ThreadBound() && h.socket == s.thread.socket && !s.thread.parentExpiry.Before(time.Now())
}

// The root fields were collected from the final bytes during validation.
func (p *codexThreadProjection) matchesFinal(f *codexThreadFields) bool {
	if f.invalid || p.output != codexBodyThread(f.client) {
		return false
	}
	if p.extra == nil {
		return f.extra == (codexParentEvidence{})
	}
	return f.extra == *p.extra
}

type codexCheckedThreadKey struct{}

// CheckHTTPBody keeps the observation local to this immutable request body.
// Its headers are resolved later, including credential and model overrides.
func (s *CodexIdentitySnapshot) CheckHTTPBody(ctx context.Context, raw []byte) (context.Context, error) {
	if err := CheckCodexRebuild(ctx, raw); err != nil {
		return ctx, err
	}
	if s == nil {
		return ctx, nil
	}
	checked, err := s.CheckFrame(raw, false)
	if checked.thread != nil || ctx.Value(codexCheckedThreadKey{}) != nil {
		ctx = context.WithValue(ctx, codexCheckedThreadKey{}, checked.thread)
	}
	return ctx, err
}

func CodexHTTPThread(req *http.Request) CodexThreadObservation {
	s := CodexIdentity(req.Context())
	if s == nil || s.thread == nil || s.websocket || req.Context().Value(codexCheckedThreadKey{}) != s {
		return CodexThreadObservation{}
	}
	return (CodexFrameCheck{thread: s}).Observation(req.Header)
}

// CodexThreadObservation binds a validated body and final header set to one
// attempt. It owns no JSON views and never grants access to history.
type CodexThreadObservation struct {
	attempt  *CodexIdentitySnapshot
	outbound [32]byte
}

func (f CodexFrameCheck) Observation(headers http.Header) CodexThreadObservation {
	s := f.thread
	if s == nil {
		return CodexThreadObservation{}
	}
	claim := s.thread.output
	obs := CodexThreadObservation{attempt: s}
	if s.websocket {
		claim.thread, claim.parent = s.values.thread, ""
		obs.outbound = codexThreadHeaderDigest(headers, s.cacheSession)
		if obs.outbound == ([32]byte{}) {
			return CodexThreadObservation{}
		}
	}
	if !claim.accepts(headers, s.cacheSession) {
		return CodexThreadObservation{}
	}
	return obs
}

// Commit is called only after the corresponding 2xx or successful frame write.
func (obs CodexThreadObservation) Commit(ctx context.Context, bound CodexHandshake) {
	s := obs.attempt
	if s == nil || ctx.Err() != nil {
		return
	}
	p := s.thread
	marker := p.marker
	if s.websocket {
		if bound.socket == "" || p.socket != "" && bound.socket != p.socket || !bound.SameSource(s) || bound.inbound != s.threadHeaders || bound.outbound != obs.outbound {
			return
		}
		marker = bound.threadKey(marker)
	}
	if !p.committed.CompareAndSwap(false, true) {
		return
	}
	codexCacheCleanupOnce.Do(startCodexCacheCleanup)
	codexThreads.observe(marker, p.parentExpiry, time.Now())
}

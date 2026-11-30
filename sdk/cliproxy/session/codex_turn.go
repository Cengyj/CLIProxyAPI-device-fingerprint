package session

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// CodexSessionRoot binds an original logical conversation to the authenticated
// caller without retaining its raw identifier on the physical connection.
type CodexSessionRoot [sha256.Size]byte

type CodexLogicalTurn struct {
	Root       CodexSessionRoot
	TurnID     string
	StartedMS  int64
	CallScoped bool // the root has no reproducible source beyond this invocation
}

// An opt-in instruction baseline already requires an explicit session header.
// An anonymous turn nonce cannot partition that durable business key.
func (t CodexLogicalTurn) InstructionRoot() CodexSessionRoot {
	if t.CallScoped {
		return CodexSessionRoot{}
	}
	return t.Root
}

// CodexTurnSource belongs to one logical call across credential selection,
// bootstrap retries and WS failover. Input slices are read-only by the executor
// contract. Interceptors receive a header copy and return a replacement body.
type CodexTurnSource struct {
	body              []byte
	headers           http.Header
	format            translator.Format
	caller, execution string
	mu                sync.Mutex
	resolved          bool
	parent            CodexSessionRoot
	turn              CodexLogicalTurn
	responsesTurn     *CodexResponsesTurn
	cacheEvidence     *codexResponsesCacheEvidence
}

func NewCodexTurnSource(req executor.Request, opts executor.Options, parentRoot ...CodexSessionRoot) *CodexTurnSource {
	body := opts.OriginalRequest
	if len(body) == 0 {
		body = req.Payload
	}
	hint := func(key string) string {
		for _, metadata := range []map[string]any{opts.Metadata, req.Metadata} {
			switch value := metadata[key].(type) {
			case string:
				if s := strings.TrimSpace(value); s != "" {
					return s
				}
			case []byte:
				if s := strings.TrimSpace(string(value)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	source := &CodexTurnSource{body: body, headers: opts.Headers, format: opts.SourceFormat, caller: hint(executor.CallerScopeMetadataKey), execution: hint(executor.ExecutionSessionMetadataKey)}
	if len(parentRoot) > 0 {
		source.parent = parentRoot[0]
	}
	return source
}

func (s *CodexTurnSource) Resolve(prepare func([]byte, http.Header, translator.Format, string, string) CodexLogicalTurn) CodexLogicalTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.resolved {
		s.turn = prepare(s.body, s.headers, s.format, s.caller, s.execution)
		if s.parent != (CodexSessionRoot{}) {
			s.turn.Root = s.parent
			s.turn.CallScoped = false
		}
		s.resolved = true
	}
	return s.turn
}

// CodexResponsesTurn holds the public turn values and the original cache key
// proven to be the body session. All three belong to the logical invocation.
type CodexResponsesTurn struct {
	ID              string
	StartedMS       int64
	SessionCacheKey string
}

// ResponsesTurn is requested only by eligible ordinary HTTP dispatches. A
// retry with another credential keeps the turn while deriving its own session.
func (s *CodexTurnSource) ResponsesTurn() CodexResponsesTurn {
	if s.format != translator.FormatOpenAIResponse {
		return CodexResponsesTurn{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.responsesTurn == nil {
		started := time.Now().UnixMilli()
		s.responsesTurn = &CodexResponsesTurn{
			ID:              uuid.Must(uuid.NewV7()).String(),
			StartedMS:       started,
			SessionCacheKey: s.responsesCacheLocked().sessionCacheKey,
		}
	}
	return *s.responsesTurn
}

// ResponsesCacheSource identifies the original native protocol even when no
// usable cache key is present. Its caller comes from gateway execution metadata.
func (s *CodexTurnSource) ResponsesCacheSource() (cacheKey, caller string, native bool) {
	if s.format != translator.FormatOpenAIResponse {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.responsesCacheLocked().normalizedKey, s.caller, true
}

type codexResponsesCacheEvidence struct {
	normalizedKey   string // conversation header source
	sessionCacheKey string // exact original value, only when it matched the flat body session
}

func (s *CodexTurnSource) responsesCacheLocked() *codexResponsesCacheEvidence {
	if s.cacheEvidence == nil {
		evidence := originalCodexCacheEvidence(s.body)
		s.cacheEvidence = &evidence
	}
	return s.cacheEvidence
}

func originalCodexCacheEvidence(body []byte) (e codexResponsesCacheEvidence) {
	root := util.ParseGJSONBytesNoCopy(body)
	cache := root.Get("prompt_cache_key")
	if cache.Type != ojson.String || strings.TrimSpace(cache.Str) == "" {
		return e
	}
	var caches, metadata int
	root.ForEach(func(key, _ ojson.Result) bool {
		switch key.Str {
		case "prompt_cache_key":
			caches++
		case "client_metadata":
			metadata++
		}
		return caches <= 1
	})
	if caches != 1 || !root.IsObject() || !ojson.ValidBytes(body) {
		return e
	}
	e.normalizedKey = strings.TrimSpace(cache.Str)
	meta := root.Get("client_metadata")
	session := meta.Get("session_id")
	if metadata != 1 || !meta.IsObject() || session.Type != ojson.String || cache.Str != session.Str {
		return e
	}
	var sessions int
	meta.ForEach(func(key, _ ojson.Result) bool {
		if key.Str == "session_id" {
			sessions++
		}
		return sessions <= 1
	})
	if sessions == 1 {
		e.sessionCacheKey = cache.Str
	}
	return e
}

// ResolvedRoot is zero when the completed call did not use convergence.
func (s *CodexTurnSource) ResolvedRoot() CodexSessionRoot {
	if s == nil {
		return CodexSessionRoot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn.Root
}

// CodexChatConversation reads only the Chat carriers that identify a logical
// conversation. Tool repair, account metadata and routing affinity can use
// other identifiers without changing the conversation seen by this attempt.
func CodexChatConversation(headers http.Header, payload []byte) string {
	root := newSessionObject(util.ParseGJSONBytesNoCopy(payload))
	var nested sessionObject
	if req := root.Get("request"); req.Exists() && !root.Get("contents").Exists() {
		nested = newSessionObject(req)
	}
	read := func(path string) string {
		for _, object := range [...]sessionObject{root, nested} {
			value := object.Get(path)
			if value.Type == ojson.String {
				if id := normalizedSessionCandidate(value.Str); id != "" {
					return id
				}
			}
		}
		return ""
	}
	first := func(paths []string) string {
		for _, path := range paths {
			if id := read(path); id != "" {
				return id
			}
		}
		return ""
	}
	kind, id, parent := "header:", sessionHeaderValue(headers, "X-Session-ID"), ""
	if id != "" {
		parent = firstSessionHeaderValue(headers, "X-Parent-Session-ID", "X-Parent-ID")
	} else {
		kind, id = "conv:", sessionHeaderValue(headers, "X-Conversation-Id")
		if id != "" {
			parent = firstSessionHeaderValue(headers, "X-Parent-Conversation-Id", "X-Parent-ID")
		}
	}
	if id == "" {
		kind, id = "session:", first(bodySessionPaths)
	}
	if id == "" {
		kind = "conv:"
		conversation := root.Get("conversation")
		if !conversation.Exists() {
			conversation = nested.Get("conversation")
		}
		if conversation.IsObject() {
			conversation = conversation.Get("id")
		}
		if conversation.Type == ojson.String {
			id = normalizedSessionCandidate(conversation.Str)
		}
		if id == "" {
			id = first(bodyConversationPaths)
		}
	}
	if id == "" {
		kind, id = "thread:", sessionHeaderValue(headers, "X-Thread-Id")
		if id != "" {
			parent = firstSessionHeaderValue(headers, "X-Parent-Thread-Id", "X-Parent-ID")
		} else {
			id = first(bodyThreadPaths)
		}
	}
	if id == "" {
		return ""
	}
	if parent == "" {
		for _, path := range sessionParentPaths {
			// An ordinary parent thread is only a fallback for a thread.
			_, field, nested := strings.Cut(path, ".")
			if !nested {
				field = path
			}
			if kind != "thread:" && (field == "parent_thread_id" || field == "parentThreadId" || field == "parentThreadID") {
				continue
			}
			if parent = read(path); parent != "" {
				break
			}
		}
	}
	if parent != "" {
		id = parent
	}
	return BoundSessionIdentity(kind + encodeSessionSegment(id))
}

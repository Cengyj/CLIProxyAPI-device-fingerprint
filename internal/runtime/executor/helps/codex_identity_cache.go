package helps

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Views are scoped to one immutable input and never stored in the snapshot.
type codexInputFields struct {
	source []byte
	codexThreadFields
	explicit, alias, input, tools, messages, system, metadata ojson.Result
	sessions                                                  [4]ojson.Result
}

func (f *codexInputFields) read(name string, v ojson.Result) {
	f.codexThreadFields.read(name, v)
	switch name {
	case "prompt_cache_key":
		if !f.explicit.Exists() {
			f.explicit = v
		}
	case "promptCacheKey":
		f.alias = v
	case "input":
		f.input = v
	case "tools":
		f.tools = v
	case "messages":
		f.messages = v
	case "system":
		f.system = v
	case "metadata":
		f.metadata = v
	case "session_id":
		f.sessions[0] = v
	case "sessionId":
		f.sessions[1] = v
	case "conversation_id":
		f.sessions[2] = v
	case "conversationId":
		f.sessions[3] = v
	}
}

func codexReadInputFields(body ojson.Result) codexInputFields {
	var fields codexInputFields
	body.ForEach(func(k, v ojson.Result) bool { fields.read(k.String(), v); return true })
	return fields
}

func (s *CodexIdentitySnapshot) prepareCache(ctx context.Context, req coreexecutor.Request, opts coreexecutor.Options, fields *codexInputFields) error {
	from := sdktranslator.FromString(strings.ToLower(strings.TrimSpace(opts.SourceFormat.String())))
	id, err := s.referenceCacheID(ctx, from, req, opts.Headers, opts.Metadata, fields)
	if err != nil {
		return err
	}
	s.cacheID = id
	if id == "" {
		id, err = s.ReferenceSessionHeader()
		if err != nil {
			return err
		}
	} else if s.websocket || from != sdktranslator.FormatOpenAI {
		s.cacheConversation = id
	}
	s.cacheSession = id
	return nil
}

func (s *CodexIdentitySnapshot) CacheHeaders() http.Header {
	if !s.Projects() {
		return nil
	}
	headers := http.Header{"Session_id": {s.cacheSession}}
	if s.cacheConversation != "" {
		headers["Conversation_id"] = []string{s.cacheConversation}
	}
	return headers
}

func (s *CodexIdentitySnapshot) ApplyCache(doc *ojson.Doc) bool {
	return s.Projects() && s.cacheID != "" && SetStringIfDifferentDoc(doc, "prompt_cache_key", s.cacheID)
}

// ReferenceCacheID prepares only the outgoing cache identity. Its deliberately
// coarser reference seed must never replace the application's history, caller,
// affinity or execution-session keys. Call before the final payload barrier.
func (s *CodexIdentitySnapshot) ReferenceCacheID(ctx context.Context, from sdktranslator.Format, req coreexecutor.Request, headers http.Header, metadata map[string]any) (string, error) {
	if !s.Projects() {
		return "", nil
	}
	fields := codexReadInputFields(ojson.GetBytesNoCopy(req.Payload, "@this"))
	return s.referenceCacheID(ctx, from, req, headers, metadata, &fields)
}

func (s *CodexIdentitySnapshot) referenceCacheID(ctx context.Context, from sdktranslator.Format, req coreexecutor.Request, headers http.Header, metadata map[string]any, body *codexInputFields) (string, error) {
	var seed string
	version := 7
	switch from {
	case sdktranslator.FormatClaude:
		user := body.metadata.Get("user_id")
		if !user.Exists() {
			return "", nil
		}
		seed, version = strings.TrimSpace(user.String()), 4
	case sdktranslator.FormatOpenAIResponse:
		if explicit := body.explicit; explicit.Exists() {
			return codexReferenceScopedID(s.referenceScope, explicit.String()), nil
		}
		var source codexSeedSource
		seed, source = body.seed(headers, metadata)
		if seed == "" {
			return "", nil
		}
		// Only refine the last HTTP text fallback. A WS frame must never
		// determine the cache aliases used for the connection handshake.
		if !s.websocket && s.hasCaller && s.values.session == "" && source == seedText {
			session := body.session
			if session == "" {
				session, _ = codexBodySession(body.client)
			}
			if session != "" {
				seed = "body-session:" + codexIdentityHash(s.owner, session)
			}
		}
	case sdktranslator.FormatOpenAI:
		// The reference native WS helper has no Chat Completions branch.
		if s.websocket {
			return "", nil
		}
		seed, _ = body.seed(headers, metadata)
		if seed == "" {
			return "", nil
		}
		keyDigest := "-"
		if key := APIKeyFromContext(ctx); key != "" {
			sum := sha256.Sum256([]byte(key))
			keyDigest = hex.EncodeToString(sum[:])
		}
		// A standalone instance corresponds to the reference's default tenant.
		// This constant is an algorithm input, not a new tenancy subsystem.
		tenant := "00000000-0000-0000-0000-000000000001"
		return codexReferenceStableUUID(strings.Join([]string{
			"clirelay:codex-chat-cache-key:v1", s.referenceScope,
			thinking.ParseSuffix(req.Model).ModelName, tenant, keyDigest, seed,
		}, "\x00")), nil
	default:
		return "", nil
	}
	// Hash length-prefixed components so the cache holds neither raw session
	// identifiers nor arbitrarily long model and user strings.
	key := "identity-reference:" + codexIdentityHash(s.referenceScope, strings.TrimSpace(req.Model), strings.TrimSpace(seed))
	id, err := codexReferenceCacheGetOrCreate(key, time.Now, func() (string, error) {
		id, fallback, errRandom := codexReferenceRandomCacheID(version, rand.Reader)
		if fallback {
			LogWithRequestID(ctx).WithField("identity_reason", "cache_uuid_v7_fallback").Warn("codex cache identity uses UUIDv4 fallback")
		}
		return id, errRandom
	})
	return id, err
}

func codexReferenceRandomCacheID(version int, random io.Reader) (string, bool, error) {
	fallback := false
	if version == 7 {
		if id, errV7 := uuid.NewV7FromReader(random); errV7 == nil {
			return id.String(), false, nil
		}
		fallback = true
	}
	id, errRandom := uuid.NewRandomFromReader(random)
	if errRandom != nil {
		return "", fallback, fmt.Errorf("generate codex cache identity: %w", errRandom)
	}
	return id.String(), fallback, nil
}

// ReferenceSessionHeader supplies the reference default per-request header when
// no cache helper provided it. It does not create a body or internal session.
// A client-derived session wins just as it does after reference header setup.
func (s *CodexIdentitySnapshot) ReferenceSessionHeader() (string, error) {
	if !s.Projects() {
		return "", nil
	}
	if session := s.values.session; session != "" {
		return session, nil
	}
	id, _, err := codexReferenceRandomCacheID(4, rand.Reader)
	return id, err
}

// Reuse the process cache and its cleanup, with an isolated key prefix. Hits
// share a read lock; misses are rechecked and minted under the write lock.
// No new persistence or Home/network operation is introduced.
func codexReferenceCacheGetOrCreate(key string, now func() time.Time, mint func() (string, error)) (string, error) {
	codexCacheCleanupOnce.Do(startCodexCacheCleanup)
	codexCacheMu.RLock()
	at := now()
	cached, ok := codexCacheMap[key]
	codexCacheMu.RUnlock()
	if ok && !cached.Expire.Before(at) {
		return cached.ID, nil
	}
	codexCacheMu.Lock()
	defer codexCacheMu.Unlock()
	at = now()
	if cached, ok := codexCacheMap[key]; ok && !cached.Expire.Before(at) {
		return cached.ID, nil
	}
	id, err := mint()
	if err != nil {
		return "", err
	}
	// The first successful insert starts the TTL, including after a slow mint.
	codexCacheMap[key] = CodexCache{ID: id, Expire: now().Add(time.Hour)}
	return id, nil
}

// Reconstruct the reference's public-entry seed from the original request.
// Do not substitute main-project canonical/derived session metadata here.
func codexReferenceCacheSeed(headers http.Header, metadata map[string]any, body ojson.Result) string {
	fields := codexReadInputFields(body)
	seed, _ := fields.seed(headers, metadata)
	return seed
}

type codexSeedSource uint8

const (
	seedNone codexSeedSource = iota
	seedHeader
	seedExecution
	seedBody
	seedText
)

func (body *codexInputFields) seed(headers http.Header, metadata map[string]any) (string, codexSeedSource) {
	for _, name := range []string{
		"Session-Id", "session_id", "X-Session-Id", "X-Codex-Session-Id", "X-Claude-Code-Session-Id",
		"X-Grok-Session-Id", "X-Deepseek-Harness-Session-Id", "Conversation-Id", "conversation_id",
		"X-Conversation-Id", "OpenAI-Conversation-Id", "X-Grok-Conv-Id",
	} {
		if value := codexIdentityHeaderValue(headers, name); value != "" {
			return "header:" + strings.ToLower(name) + ":" + value, seedHeader
		}
	}
	if execution := metadataString(metadata, coreexecutor.ExecutionSessionMetadataKey); execution != "" {
		return "execution:" + execution, seedExecution
	}
	for i, path := range []string{"session_id", "sessionId", "conversation_id", "conversationId"} {
		if value := strings.TrimSpace(body.sessions[i].String()); value != "" {
			return path + ":" + value, seedBody
		}
	}
	for _, path := range []string{"session_id", "conversation_id", "user_id.session_id", "user_id"} {
		if value := strings.TrimSpace(body.metadata.Get(path).String()); value != "" {
			return "metadata." + path + ":" + value, seedBody
		}
	}
	if value := strings.TrimSpace(body.explicit.String()); value != "" {
		return "prompt_cache_key:" + value, seedBody
	}
	if value := strings.TrimSpace(body.alias.String()); value != "" {
		return "promptCacheKey:" + value, seedBody
	}
	var cacheText strings.Builder
	appendCached := func(value ojson.Result) {
		if value.IsArray() {
			value.ForEach(func(_, item ojson.Result) bool {
				if item.Get("cache_control.type").String() == "ephemeral" {
					codexReferenceAppendContent(&cacheText, item)
				}
				return true
			})
		} else if value.Get("cache_control.type").String() == "ephemeral" {
			codexReferenceAppendContent(&cacheText, value)
		}
	}
	appendCached(body.system)
	if messages := body.messages; messages.IsArray() {
		messages.ForEach(func(_, item ojson.Result) bool {
			appendCached(item.Get("content"))
			return true
		})
	}
	hashed := func(kind, text string) string {
		sum := sha256.Sum256([]byte(text))
		return kind + ":" + hex.EncodeToString(sum[:16])
	}
	if cacheText.Len() > 0 {
		return hashed("cache_control", cacheText.String()), seedBody
	}
	var text string
	input := body.input
	if input.Type == ojson.String {
		// An explicitly empty string blocks the reference's messages fallback.
		text = strings.TrimSpace(input.String())
		if text == "" {
			return "", seedNone
		}
	} else if input.IsArray() {
		input.ForEach(func(_, item ojson.Result) bool {
			if item.Type == ojson.String {
				text = strings.TrimSpace(item.String())
				return false
			}
			switch item.Get("role").String() {
			case "user", "system", "developer":
				var b strings.Builder
				codexReferenceAppendContent(&b, item.Get("content"))
				text = strings.TrimSpace(b.String())
			default:
				if item.Get("type").String() == "input_text" {
					text = strings.TrimSpace(item.Get("text").String())
				}
			}
			return text == ""
		})
	}
	if text == "" {
		if messages := body.messages; messages.IsArray() {
			messages.ForEach(func(_, item ojson.Result) bool {
				if item.Get("role").String() != "user" {
					return true
				}
				var b strings.Builder
				codexReferenceAppendContent(&b, item.Get("content"))
				text = strings.TrimSpace(b.String())
				return false
			})
		}
	}
	if text != "" {
		return hashed("first_user", text), seedText
	}
	return "", seedNone
}

func codexReferenceAppendContent(b *strings.Builder, value ojson.Result) {
	if value.Type == ojson.String {
		b.WriteString(value.String())
		return
	}
	if text := strings.TrimSpace(value.Get("text").String()); text != "" {
		b.WriteString(text)
		return
	}
	if value.IsArray() {
		value.ForEach(func(_, item ojson.Result) bool {
			if item.Type == ojson.String {
				b.WriteString(item.String())
			} else if kind := item.Get("type").String(); kind == "text" || kind == "input_text" {
				b.WriteString(item.Get("text").String())
			}
			return true
		})
	}
}

package helps

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// ReferenceCacheID prepares only the outgoing cache identity. Its deliberately
// coarser reference seed must never replace the application's history, caller,
// affinity or execution-session keys. Call before the final payload barrier.
func (s *CodexIdentitySnapshot) ReferenceCacheID(ctx context.Context, from sdktranslator.Format, req coreexecutor.Request, headers http.Header, metadata map[string]any, websocket bool) (string, error) {
	if !s.UsesReferenceProjection() {
		return "", nil
	}
	// Source bytes remain read-only until this synchronous lookup returns.
	// Borrowed results never enter the cache or the mint closure; generated
	// cache keys and projected IDs own their storage before they escape.
	var seed string
	version := 7
	switch from {
	case sdktranslator.FormatClaude:
		// Borrow only during this call. The stored key below owns its bytes.
		user := ojson.GetBytesNoCopy(req.Payload, "metadata.user_id")
		if !user.Exists() {
			return "", nil
		}
		seed, version = strings.TrimSpace(user.String()), 4
	case sdktranslator.FormatOpenAIResponse:
		// Detach only the explicit value, so even a pass-through projection
		// cannot return a view into the caller's full request buffer.
		if explicit := ojson.GetBytes(req.Payload, "prompt_cache_key"); explicit.Exists() {
			return s.ScopeExplicitCacheID(explicit.String()), nil
		}
		seed = codexReferenceCacheSeed(headers, metadata, util.ParseGJSONBytesNoCopy(req.Payload))
		if seed == "" {
			return "", nil
		}
	case sdktranslator.FormatOpenAI:
		// The reference native WS helper has no Chat Completions branch.
		if websocket {
			return "", nil
		}
		seed = codexReferenceCacheSeed(headers, metadata, util.ParseGJSONBytesNoCopy(req.Payload))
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
	// Length-prefix each component: the reference's model + "-" + seed
	// merges (gpt-5.2, codex-X) with (gpt-5.2-codex, X).
	model := strings.TrimSpace(req.Model)
	seed = strings.TrimSpace(seed)
	key := codexReferenceCacheKey(s.referenceScope, model, seed)
	id, err := codexReferenceCacheGetOrCreate(key, time.Now, func() (string, error) {
		id, fallback, errRandom := codexReferenceRandomCacheID(version, rand.Reader)
		if fallback {
			LogWithRequestID(ctx).WithField("identity_reason", "cache_uuid_v7_fallback").Warn("codex cache identity uses UUIDv4 fallback")
		}
		return id, errRandom
	})
	return id, err
}

func codexReferenceCacheKey(scope, model, seed string) string {
	return "identity-reference:" + strconv.Itoa(len(scope)) + ":" + scope +
		strconv.Itoa(len(model)) + ":" + model + strconv.Itoa(len(seed)) + ":" + seed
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
	if !s.UsesReferenceProjection() {
		return "", nil
	}
	if session := s.values["session"]; session != "" {
		return session, nil
	}
	id, _, err := codexReferenceRandomCacheID(4, rand.Reader)
	return id, err
}

// ReferenceSessionNeedsFallback distinguishes a connection-generated session
// from client identity; only the former may be inherited from a live socket.
func (s *CodexIdentitySnapshot) ReferenceSessionNeedsFallback() bool {
	return s.UsesReferenceProjection() && s.values["session"] == ""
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
	codexCacheMap[key] = CodexCache{ID: id, Expire: at.Add(time.Hour)}
	return id, nil
}

// Reconstruct the reference's public-entry seed from the original request.
// Do not substitute main-project canonical/derived session metadata here.
func codexReferenceCacheSeed(headers http.Header, metadata map[string]any, body ojson.Result) string {
	for _, name := range []string{
		"Session-Id", "session_id", "X-Session-Id", "X-Codex-Session-Id", "X-Claude-Code-Session-Id",
		"X-Grok-Session-Id", "X-Deepseek-Harness-Session-Id", "Conversation-Id", "conversation_id",
		"X-Conversation-Id", "OpenAI-Conversation-Id", "X-Grok-Conv-Id",
	} {
		if value := codexIdentityHeaderValue(headers, name); value != "" {
			return "header:" + strings.ToLower(name) + ":" + value
		}
	}
	if execution := metadataString(metadata, coreexecutor.ExecutionSessionMetadataKey); execution != "" {
		return "execution:" + execution
	}
	for _, path := range []string{"session_id", "sessionId", "conversation_id", "conversationId"} {
		if value := strings.TrimSpace(body.Get(path).String()); value != "" {
			return path + ":" + value
		}
	}
	// Without escaped names, an absent metadata token excludes these
	// nested paths. A token elsewhere only retains the original lookups; it
	// cannot select a seed or cause an unrelated root value to be decoded.
	if !body.IsObject() || strings.Contains(body.Raw, "metadata") || strings.ContainsRune(body.Raw, '\\') {
		for _, path := range []string{"metadata.session_id", "metadata.conversation_id", "metadata.user_id.session_id", "metadata.user_id"} {
			if value := strings.TrimSpace(body.Get(path).String()); value != "" {
				return path + ":" + value
			}
		}
	}
	for _, path := range []string{"prompt_cache_key", "promptCacheKey"} {
		if value := strings.TrimSpace(body.Get(path).String()); value != "" {
			return path + ":" + value
		}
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
	appendCached(body.Get("system"))
	messages := body.Get("messages")
	if messages.IsArray() {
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
		return hashed("cache_control", cacheText.String())
	}
	var text string
	input := body.Get("input")
	if input.Type == ojson.String {
		// An explicitly empty string blocks the reference's messages fallback.
		text = strings.TrimSpace(input.String())
		if text == "" {
			return ""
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
		if messages.IsArray() {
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
		return hashed("first_user", text)
	}
	return ""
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

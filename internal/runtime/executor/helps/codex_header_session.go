package helps

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"golang.org/x/net/http/httpguts"
)

// EnsureCodexSessionContext keeps CanonicalSessionID's parent and fork
// annotations local when SDK callers share read-only execution metadata.
func EnsureCodexSessionContext(ctx context.Context, opts cliproxyexecutor.Options, payload []byte) context.Context {
	if util.HasExplicitSessionID(ctx) {
		return ctx
	}
	opts.Metadata = maps.Clone(opts.Metadata)
	return EnsureSessionContext(ctx, opts, payload)
}

// CodexPromptCacheBinding separates the pre-rule cache choice from the final
// transport headers. Only a key inferred from a generic session header is
// conditional on the user keeping that exact value in the business payload.
type CodexPromptCacheBinding struct {
	ID         string
	fromHeader bool
}

// ResolveCodexPromptCache preserves protocol and execution identities before
// considering a caller-scoped header on translated Codex requests.
func ResolveCodexPromptCache(ctx context.Context, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, doc *ojson.Doc) (CodexPromptCacheBinding, error) {
	from := strings.TrimSpace(opts.SourceFormat.String())
	isChat := strings.EqualFold(from, sdktranslator.FormatOpenAI.String())
	isClaude := strings.EqualFold(from, sdktranslator.FormatClaude.String())
	isResponses := strings.EqualFold(from, sdktranslator.FormatOpenAIResponse.String())
	if !isChat && !isClaude && !isResponses {
		return CodexPromptCacheBinding{ID: ProviderSessionUUID("codex", req.Metadata)}, nil
	}

	original := opts.OriginalRequest
	if len(original) == 0 {
		original = req.Payload
	}
	if isClaude {
		model := ""
		if doc != nil {
			model = strings.TrimSpace(doc.Get("model").String())
		}
		if model == "" {
			model = thinking.ParseSuffix(req.Model).ModelName
		}
		cached, ok, err := ClaudeCodePromptCache(ctx, model, original, opts.Headers)
		if !ok && err == nil && !bytes.Equal(original, req.Payload) {
			cached, ok, err = ClaudeCodePromptCache(ctx, model, req.Payload, opts.Headers)
		}
		if err != nil {
			return CodexPromptCacheBinding{}, err
		}
		if ok && cached.ID != "" {
			return CodexPromptCacheBinding{ID: cached.ID}, nil
		}
	} else {
		key := codexClientPromptCacheKey(original, isChat)
		if key == "" && !bytes.Equal(original, req.Payload) {
			key = codexClientPromptCacheKey(req.Payload, isChat)
		}
		if key != "" {
			return CodexPromptCacheBinding{ID: strings.Clone(key)}, nil
		}
	}
	if id := ProviderSessionUUID("codex", opts.Metadata, req.Metadata); id != "" {
		return CodexPromptCacheBinding{ID: id}, nil
	}
	hasHeader := hasValidCodexSessionHeader(opts.Headers)
	if !hasHeader && !isChat {
		return CodexPromptCacheBinding{}, nil
	}
	// A translated cache key is already part of the payload. It does not
	// establish a new transport session on its own.
	if doc != nil {
		if key := doc.Get("prompt_cache_key"); key.Type == ojson.String && strings.TrimSpace(key.Str) != "" {
			return CodexPromptCacheBinding{}, nil
		}
	}
	if hasHeader {
		if id := codexHeaderSessionUUID(ctx, req, opts, original); id != "" {
			return CodexPromptCacheBinding{ID: id, fromHeader: true}, nil
		}
	}
	if isChat {
		if apiKey := strings.TrimSpace(APIKeyFromContext(ctx)); apiKey != "" {
			id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api:codex:prompt-cache:"+apiKey)).String()
			return CodexPromptCacheBinding{ID: id}, nil
		}
	}
	return CodexPromptCacheBinding{}, nil
}

func codexClientPromptCacheKey(payload []byte, isChat bool) string {
	key := ojson.GetBytesNoCopy(payload, "prompt_cache_key")
	if key.Type != ojson.String {
		return ""
	}
	trimmed := strings.TrimSpace(key.Str)
	if isChat || trimmed == "" {
		return trimmed
	}
	return key.Str
}

func codexHeaderSessionUUID(ctx context.Context, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, original []byte) string {
	scope := codexCallerScope(ctx, req, opts)
	if scope == "" || strings.ContainsRune(scope, '\x00') || IsNativeCodexRequest(req.Payload, opts) {
		return ""
	}
	// Enrich ran before interception. Re-resolve from the current headers so a
	// stale canonical ID cannot revive a removed or replaced session.
	info, ok := session.ExtractSessionInfo(opts.Headers, original, opts.Metadata)
	if !ok || !(strings.HasPrefix(info.SessionID, "header:") || strings.HasPrefix(info.SessionID, "affinity:")) {
		return ""
	}
	if info.IsSubagent {
		identity := strings.Join([]string{scope, info.SessionID, info.ParentSessionID, info.AgentName}, "\x00")
		return stableProviderSessionUUID("codex", "header-subagent-v1", identity)
	}
	return stableProviderSessionUUID("codex", "header-session-v1", scope+"\x00"+info.SessionID)
}

func codexCallerScope(ctx context.Context, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) string {
	// A captured empty scope is authoritative even if Home later supplies a
	// different identity for metering.
	if opts.WebsocketCallerScope != nil {
		return strings.TrimSpace(*opts.WebsocketCallerScope)
	}
	if scope := metadataString(opts.Metadata, cliproxyexecutor.CallerScopeMetadataKey); scope != "" {
		return scope
	}
	if scope := metadataString(req.Metadata, cliproxyexecutor.CallerScopeMetadataKey); scope != "" {
		return scope
	}
	return session.CallerScope(APIKeyFromContext(ctx))
}

// Validate all occurrences, including differently cased keys in SDK header
// maps. The SDK then decides which source wins and how to encode its hierarchy.
func hasValidCodexSessionHeader(headers http.Header) bool {
	if len(headers) == 0 {
		return false
	}
	seen := make(map[string]string)
	for name, values := range headers {
		name = http.CanonicalHeaderKey(name)
		switch name {
		case "Session-Id", "Session_id":
			// HTTP forwards native IDs even when too long for SDK normalization.
			for _, raw := range values {
				if strings.TrimSpace(raw) != "" {
					return false
				}
			}
			continue
		case "X-Session-Id", "X-Session-Affinity", "X-Parent-Session-Id", "X-Parent-Session-Affinity", "X-Parent-Id",
			"X-Agent-Id", "X-Parent-Agent-Id", ClaudeCodeAgentHeader, "X-Claude-Code-Parent-Agent-Id":
		default:
			continue
		}
		if len(values) == 0 {
			return false
		}
		for _, raw := range values {
			value := session.NormalizeExplicitID(raw)
			if value == "" || !utf8.ValidString(value) || (seen[name] != "" && seen[name] != value) {
				return false
			}
			seen[name] = value
		}
	}
	return seen["X-Session-Id"] != "" || seen["X-Session-Affinity"] != ""
}

// Apply writes the selected key before the payload finalizer runs.
func (b CodexPromptCacheBinding) Apply(doc *ojson.Doc) bool {
	return b.ID != "" && SetStringIfDifferentDoc(doc, "prompt_cache_key", b.ID)
}

// SessionHeader reads the finalized payload without promoting an operator's
// shared replacement key to a transport session.
func (b CodexPromptCacheBinding) SessionHeader(doc *ojson.Doc) string {
	if b.ID == "" || !httpguts.ValidHeaderFieldValue(b.ID) {
		return ""
	}
	if b.fromHeader {
		if doc == nil {
			return ""
		}
		if key := doc.Get("prompt_cache_key"); key.Type != ojson.String || key.Str != b.ID {
			return ""
		}
	}
	return b.ID
}

// WebsocketHeaders preserves the Codex handshake's session_id spelling.
func (b CodexPromptCacheBinding) WebsocketHeaders(doc *ojson.Doc) http.Header {
	if id := b.SessionHeader(doc); id != "" {
		return http.Header{"session_id": {strings.TrimSpace(id)}, "Conversation_id": {id}}
	}
	return http.Header{}
}

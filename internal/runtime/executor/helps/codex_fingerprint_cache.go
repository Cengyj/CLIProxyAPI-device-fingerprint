package helps

import (
	"context"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type CodexCachePath uint8

const (
	CodexCacheHTTP CodexCachePath = iota
	CodexCacheWebsocket
)

// ID is the original correlation input, never the final, projected cache key.
type CodexPromptCache struct {
	ID                          string
	Automatic, Enabled, Changed bool
}

// PrepareCodexPromptCache keeps provenance separate from value equality. The
// caller still owns endpoint projection and the final user payload barrier.
func PrepareCodexPromptCache(ctx context.Context, path CodexCachePath, from sdktranslator.Format, req cliproxyexecutor.Request, headers http.Header, doc *ojson.Doc) (CodexPromptCache, error) {
	s := fingerprintView(ctx)
	cache := CodexPromptCache{Enabled: s != nil}
	format := strings.TrimSpace(from.String())
	responses := strings.EqualFold(format, sdktranslator.FormatOpenAIResponse.String())
	chat := strings.EqualFold(format, sdktranslator.FormatOpenAI.String())
	var explicit ojson.Result
	if responses || chat || cache.Enabled {
		explicit = ojson.GetBytesNoCopy(req.Payload, "prompt_cache_key")
	}
	switch {
	case strings.EqualFold(format, sdktranslator.FormatClaude.String()):
		var model string
		if doc != nil {
			model = strings.TrimSpace(doc.Get("model").String())
		}
		if model == "" {
			model = thinking.ParseSuffix(req.Model).ModelName
		}
		cached, ok, err := ClaudeCodePromptCache(ctx, model, req.Payload, headers)
		if err != nil {
			return cache, err
		}
		if ok {
			cache.ID, cache.Automatic = cached.ID, true
		}
	case responses && explicit.Exists() && !s.isolated():
		cache.ID = strings.Clone(explicit.String())
	case chat && explicit.Exists() && !s.isolated():
		cache.ID = strings.Clone(strings.TrimSpace(explicit.String()))
	}
	if s.isolated() && explicit.Exists() {
		// Invalid or blank explicit values also suppress defaults.
		cache.ID = strings.Clone(fingerprintString(explicit))
	} else if cache.ID == "" {
		cache.ID = ProviderSessionUUID("codex", req.Metadata)
		cache.Automatic = cache.ID != "" && CodexFingerprintLogicalCacheDefault(ctx, req.Metadata)
		if chat && cache.ID == "" {
			if caller := strings.TrimSpace(APIKeyFromContext(ctx)); caller != "" {
				cache.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("cli-proxy-api:codex:prompt-cache:"+caller)).String()
			}
		}
	}
	if cache.ID != "" {
		cache.Changed = SetStringIfDifferentDoc(doc, "prompt_cache_key", cache.ID)
	}
	if !cache.Enabled {
		// A subsequent WS connection pin can change the active mode.
		if path == CodexCacheWebsocket && cache.Automatic {
			if !responses {
				explicit = ojson.GetBytesNoCopy(req.Payload, "prompt_cache_key")
			}
			cache.Automatic = !explicit.Exists()
		}
		return cache, nil
	}
	if explicit.Exists() {
		cache.Automatic = false
		if err := doc.SetRaw("prompt_cache_key", explicit.Raw); err != nil {
			return cache, err
		}
	} else if path == CodexCacheWebsocket && cache.Automatic && s.Session != "" && !s.isolated() {
		cache.Changed = SetStringIfDifferentDoc(doc, "prompt_cache_key", s.Session) || cache.Changed
	}
	return cache, nil
}

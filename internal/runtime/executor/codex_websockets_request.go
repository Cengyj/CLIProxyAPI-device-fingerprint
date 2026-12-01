package executor

import (
	"context"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/misc"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// A verified parent supplies only the logical root. A new frame retains its
// own turn and start time. Authorization and final wire identity are checked
// separately by the connection and registration guards.
func prepareCodexWebsocketIdentity(ctx context.Context, policy helps.CodexDevicePolicy, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sess *codexWebsocketSession, parentRoot helps.CodexSessionRoot) (codexWebsocketConversation, error) {
	var snapshot codexWebsocketConversation
	if !policy.Enabled {
		return snapshot, nil
	}
	snapshot.protectHistory = true
	parent := strings.TrimSpace(ojson.GetBytesNoCopy(req.Payload, "previous_response_id").String())
	if sess.responseHistoryExpired(parent) {
		return snapshot, &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true}
	}
	if !policy.SessionMode() {
		return snapshot, nil
	}
	turn := codexLogicalTurn(ctx, req, opts)
	snapshot.callerScope = codexFingerprintCallerScope(ctx, req, opts)
	appendOnSocket := cliproxyexecutor.RequiredUpstreamWebsocket(ctx) && ojson.GetBytesNoCopy(req.Payload, "type").String() == "response.append"
	if parentRoot != (helps.CodexSessionRoot{}) {
		turn.Root = parentRoot
		turn.CallScoped = false
	} else if parent != "" || appendOnSocket {
		root, ok := sess.continuationRoot(parent, snapshot.callerScope)
		if !ok {
			return snapshot, cliproxyexecutor.NewUpstreamWebsocketReplayRequiredError()
		}
		turn.Root = root
		turn.CallScoped = false
	}
	snapshot.root = turn.Root
	snapshot.callScoped = turn.CallScoped
	snapshot.sessionIDs = policy.SessionIDs(turn)
	return snapshot, nil
}

// Rules may adjust a parent after preparation. A new reference needs proof on
// this execution's connection and must agree with its already prepared root.
func (c codexWebsocketConversation) checkFinalParent(sess *codexWebsocketSession, doc *ojson.Doc, source []byte) error {
	if c.protectHistory && sess.responseHistoryExpired(strings.TrimSpace(doc.Get("previous_response_id").String())) {
		return &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true}
	}
	if c.root == (helps.CodexSessionRoot{}) {
		return nil
	}
	parent := strings.TrimSpace(doc.Get("previous_response_id").String())
	if parent == "" || parent == strings.TrimSpace(ojson.GetBytesNoCopy(source, "previous_response_id").String()) {
		return nil
	}
	if root, ok := sess.continuationRoot(parent, c.callerScope); !ok || root != c.root {
		return &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true}
	}
	return nil
}

func (e *CodexWebsocketsExecutor) prepareSessionInstructions(ctx context.Context, doc *ojson.Doc, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sess *codexWebsocketSession, wsURL string, useSIWC bool, devicePolicy helps.CodexDevicePolicy, conversation codexWebsocketConversation) (helps.CodexInstructionTurn, error) {
	root := (helps.CodexLogicalTurn{Root: conversation.root, CallScoped: conversation.callScoped}).InstructionRoot()
	if sess == nil || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return helps.PrepareCodexSessionInstructions(ctx, doc, req, opts, nil, nil, false, devicePolicy.InstructionOwner(auth, root))
	}
	authID := ""
	if auth != nil {
		authID = auth.ID
	}
	// A changed mode or subject cannot provide continuation proof. Final device
	// values are checked after user rules, before the connection can be used.
	device := newCodexWebsocketDeviceSnapshot(devicePolicy, devicePolicy.Identity(nil, nil), auth)
	if devicePolicy.Enabled {
		device.registrationChecker = opts.WebsocketRegistration
	}
	conn, _ := existingCodexWebsocketSessionConn(sess, authID, wsURL, executionProxyURL(ctx, sess.effectiveConfig(authID, e.cfg), auth), useSIWC, device)
	return helps.PrepareCodexSessionInstructions(ctx, doc, req, opts, &sess.sessionInstructions, conn, false, devicePolicy.InstructionOwner(auth, root))
}

func applyCodexPromptCacheHeaders(from sdktranslator.Format, req cliproxyexecutor.Request, rawJSON []byte) ([]byte, http.Header) {
	body, headers, _ := applyCodexPromptCacheHeadersWithContext(context.Background(), from, req, rawJSON)
	return body, headers
}

func applyCodexPromptCacheHeadersWithContext(ctx context.Context, from sdktranslator.Format, req cliproxyexecutor.Request, rawJSON []byte, headerSets ...http.Header) ([]byte, http.Header, error) {
	headers := http.Header{}
	if len(rawJSON) == 0 {
		return rawJSON, headers, nil
	}
	doc := ojson.NewDoc(rawJSON)
	headers, changed, err := applyCodexPromptCacheHeadersWithContextDoc(ctx, from, req, doc, headerSets...)
	if err != nil || !changed {
		return rawJSON, headers, err
	}
	return doc.Bytes(), headers, nil
}

func applyCodexPromptCacheHeadersWithContextDoc(ctx context.Context, from sdktranslator.Format, req cliproxyexecutor.Request, doc *ojson.Doc, headerSets ...http.Header) (http.Header, bool, error) {
	headers := http.Header{}
	if doc == nil || doc.Len() == 0 {
		return headers, false, nil
	}

	var requestHeaders http.Header
	if len(headerSets) > 0 {
		requestHeaders = headerSets[0]
	}
	var cache helps.CodexCache
	if sourceFormatEqual(from, sdktranslator.FormatClaude) {
		modelName := strings.TrimSpace(doc.Get("model").String())
		if modelName == "" {
			modelName = thinking.ParseSuffix(req.Model).ModelName
		}
		cached, ok, errCache := helps.ClaudeCodePromptCache(ctx, modelName, req.Payload, requestHeaders)
		if errCache != nil {
			return nil, false, errCache
		}
		if ok {
			cache = cached
		}
	} else if sourceFormatEqual(from, sdktranslator.FormatOpenAIResponse) {
		if promptCacheKey := ojson.GetBytesNoCopy(req.Payload, "prompt_cache_key"); promptCacheKey.Exists() {
			cache.ID = strings.Clone(promptCacheKey.String())
		}
	}
	if cache.ID == "" {
		cache.ID = helps.ProviderSessionUUID("codex", req.Metadata)
	}

	changed := false
	if cache.ID != "" {
		changed = helps.SetStringIfDifferentDoc(doc, "prompt_cache_key", cache.ID)
		setHeaderCasePreserved(headers, "session_id", cache.ID)
		headers.Set("Conversation_id", cache.ID)
	}

	return headers, changed, nil
}

func applyCodexWebsocketAttemptHeaders(ctx context.Context, headers http.Header, auth *cliproxyauth.Auth, token string, cfg *config.Config, nativeRequest, useSIWC bool, device helps.CodexDevicePolicy, sessionIDs helps.CodexDeviceSessionIDs, clientHeaders http.Header) http.Header {
	if headers == nil {
		headers = http.Header{}
	}
	if strings.TrimSpace(token) != "" {
		headers.Set("Authorization", "Bearer "+token)
	} else {
		headers.Del("Authorization")
	}

	var ginHeaders http.Header
	if clientHeaders != nil {
		ginHeaders = clientHeaders.Clone()
	} else if ginCtx, ok := ctx.Value("gin").(*gin.Context); ok && ginCtx != nil && ginCtx.Request != nil {
		ginHeaders = ginCtx.Request.Header.Clone()
	}

	if useSIWC {
		deleteHeaderCaseInsensitive(headers, "conversation_id")
		ensureCodexWebsocketSessionHeader(headers, ginHeaders, "")
		if sessionID := codexSessionHeaderValue(headers); sessionID != "" {
			headers.Set("X-Client-Request-Id", sessionID)
		} else {
			misc.EnsureHeader(headers, ginHeaders, "X-Client-Request-Id", "")
		}
		headers.Set("User-Agent", codexSIWCUserAgent(cfg))
		betaHeader := strings.TrimSpace(headers.Get("OpenAI-Beta"))
		if betaHeader == "" && ginHeaders != nil {
			betaHeader = strings.TrimSpace(ginHeaders.Get("OpenAI-Beta"))
		}
		if betaHeader == "" || !strings.Contains(betaHeader, "responses_websockets=") {
			betaHeader = codexResponsesWebsocketBetaHeaderValue
		}
		headers.Set("OpenAI-Beta", betaHeader)
		var attrs map[string]string
		if auth != nil {
			attrs = auth.Attributes
		}
		req := (&http.Request{Header: headers}).WithContext(ctx)
		applyCodexCredentialHeaders(req, attrs, ginHeaders, device, sessionIDs)
		return headers
	}

	isAPIKey := codexAuthUsesAPIKey(auth)
	cfgUserAgent, cfgBetaFeatures := codexHeaderDefaults(cfg, auth)
	ensureHeaderWithPriority(headers, ginHeaders, "x-codex-beta-features", cfgBetaFeatures, "")
	misc.EnsureHeader(headers, ginHeaders, "x-codex-turn-state", "")
	misc.EnsureHeader(headers, ginHeaders, "x-codex-turn-metadata", "")
	misc.EnsureHeader(headers, ginHeaders, "x-client-request-id", "")
	misc.EnsureHeader(headers, ginHeaders, "x-responsesapi-include-timing-metrics", "")
	misc.EnsureHeader(headers, ginHeaders, "Version", "")
	if nativeRequest {
		misc.EnsureHeader(headers, ginHeaders, codexResponsesLiteHeader, "")
	}
	if isAPIKey {
		ensureHeaderWithPriority(headers, ginHeaders, "User-Agent", "", "")
	} else {
		ensureHeaderWithConfigPrecedence(headers, ginHeaders, "User-Agent", cfgUserAgent, codexUserAgent)
	}

	betaHeader := strings.TrimSpace(headers.Get("OpenAI-Beta"))
	if betaHeader == "" && ginHeaders != nil {
		betaHeader = strings.TrimSpace(ginHeaders.Get("OpenAI-Beta"))
	}
	if betaHeader == "" || !strings.Contains(betaHeader, "responses_websockets=") {
		betaHeader = codexResponsesWebsocketBetaHeaderValue
	}
	headers.Set("OpenAI-Beta", betaHeader)
	sessionFallback := ""
	if strings.Contains(headers.Get("User-Agent"), "Mac OS") {
		sessionFallback = uuid.NewString()
	}
	ensureCodexWebsocketSessionHeader(headers, ginHeaders, sessionFallback)
	if nativeRequest && isCodexCloakingDisabled(cfg, auth) {
		deleteHeaderCaseInsensitive(headers, "session_id")
		deleteHeaderCaseInsensitive(headers, "conversation_id")
		for key, values := range ginHeaders {
			switch strings.ToLower(key) {
			case "session-id", "session_id", "conversation_id", "thread-id", "x-codex-routing-hint", "x-codex-window-id":
				deleteHeaderCaseInsensitive(headers, key)
				headers[key] = append([]string(nil), values...)
			}
		}
	}
	if originator := strings.TrimSpace(ginHeaders.Get("Originator")); originator != "" {
		headers.Set("Originator", originator)
	} else if !isAPIKey {
		headers.Set("Originator", codexOriginator)
	}
	if !isAPIKey {
		if auth != nil && auth.Metadata != nil {
			if accountID, ok := auth.Metadata["account_id"].(string); ok {
				if trimmed := strings.TrimSpace(accountID); trimmed != "" {
					setHeaderCasePreserved(headers, "ChatGPT-Account-ID", trimmed)
				}
			}
		}
	}

	var attrs map[string]string
	if auth != nil {
		attrs = auth.Attributes
	}
	req := (&http.Request{Header: headers}).WithContext(ctx)
	applyCodexCredentialHeaders(req, attrs, ginHeaders, device, sessionIDs)
	applyCodexCloakingHeaders(headers, cfg, auth)

	return headers
}

func ensureCodexWebsocketSessionHeader(target http.Header, source http.Header, fallbackValue string) {
	if target == nil {
		return
	}
	sessionID := codexSessionHeaderValue(target)
	if sessionID == "" {
		sessionID = codexSessionHeaderValue(source)
	}
	if sessionID == "" {
		sessionID = strings.TrimSpace(fallbackValue)
	}
	if sessionID != "" {
		setHeaderCasePreserved(target, "session_id", sessionID)
	}
	deleteHeaderCaseInsensitive(target, "Session-Id")
}

func codexSessionHeaderValue(headers http.Header) string {
	for _, key := range []string{"Session-Id", "Session_id", "session_id"} {
		if value := strings.TrimSpace(headerValueCaseInsensitive(headers, key)); value != "" {
			return value
		}
	}
	return ""
}

func codexAuthUsesAPIKey(auth *cliproxyauth.Auth) bool {
	if auth == nil {
		return false
	}
	if auth.AuthKind() == cliproxyauth.AuthKindAPIKey {
		return true
	}
	if auth.Attributes != nil {
		return strings.TrimSpace(auth.Attributes["api_key"]) != ""
	}
	return false
}

func ensureHeaderCasePreserved(target http.Header, source http.Header, key, configValue, fallbackValue string) {
	if target == nil {
		return
	}
	if strings.TrimSpace(headerValueCaseInsensitive(target, key)) != "" {
		return
	}
	if source != nil {
		if val := strings.TrimSpace(headerValueCaseInsensitive(source, key)); val != "" {
			setHeaderCasePreserved(target, key, val)
			return
		}
	}
	if val := strings.TrimSpace(configValue); val != "" {
		setHeaderCasePreserved(target, key, val)
		return
	}
	if val := strings.TrimSpace(fallbackValue); val != "" {
		setHeaderCasePreserved(target, key, val)
	}
}

func setHeaderCasePreserved(headers http.Header, key string, value string) {
	if headers == nil {
		return
	}
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key == "" || value == "" {
		return
	}
	deleteHeaderCaseInsensitive(headers, key)
	headers[key] = []string{value}
}

func setCodexSessionHeaderCasePreserved(headers http.Header, fallbackKey string, value string) {
	if headers == nil {
		return
	}
	fallbackKey = strings.TrimSpace(fallbackKey)
	value = strings.TrimSpace(value)
	if fallbackKey == "" || value == "" {
		return
	}

	selectedKey := ""
	if _, ok := headers[fallbackKey]; ok && codexSessionHeaderKeyUsesUnderscore(fallbackKey) {
		selectedKey = fallbackKey
	} else {
		for existingKey := range headers {
			if codexSessionHeaderKeyUsesUnderscore(existingKey) {
				selectedKey = existingKey
				break
			}
		}
	}
	if selectedKey == "" {
		selectedKey = fallbackKey
	}
	for existingKey := range headers {
		if codexSessionHeaderKey(existingKey) && existingKey != selectedKey {
			delete(headers, existingKey)
		}
	}
	headers[selectedKey] = []string{value}
}

func codexSessionHeaderKey(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	return normalized == "session_id" || normalized == "session-id"
}

func codexSessionHeaderKeyUsesUnderscore(key string) bool {
	return strings.ToLower(strings.TrimSpace(key)) == "session_id"
}

func headerValueCaseInsensitive(headers http.Header, key string) string {
	key = strings.TrimSpace(key)
	if headers == nil || key == "" {
		return ""
	}
	if val := strings.TrimSpace(headers.Get(key)); val != "" {
		return val
	}
	for existingKey, values := range headers {
		if !strings.EqualFold(existingKey, key) {
			continue
		}
		for _, value := range values {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func deleteHeaderCaseInsensitive(headers http.Header, key string) {
	for existingKey := range headers {
		if strings.EqualFold(existingKey, key) {
			delete(headers, existingKey)
		}
	}
}

func codexHeaderDefaults(cfg *config.Config, auth *cliproxyauth.Auth) (string, string) {
	if cfg == nil || auth == nil || codexAuthUsesAPIKey(auth) {
		return "", ""
	}
	return strings.TrimSpace(cfg.CodexHeaderDefaults.UserAgent), strings.TrimSpace(cfg.CodexHeaderDefaults.BetaFeatures)
}

func ensureHeaderWithPriority(target http.Header, source http.Header, key, configValue, fallbackValue string) {
	if target == nil {
		return
	}
	if strings.TrimSpace(target.Get(key)) != "" {
		return
	}
	if source != nil {
		if val := strings.TrimSpace(source.Get(key)); val != "" {
			target.Set(key, val)
			return
		}
	}
	if val := strings.TrimSpace(configValue); val != "" {
		target.Set(key, val)
		return
	}
	if val := strings.TrimSpace(fallbackValue); val != "" {
		target.Set(key, val)
	}
}

func ensureHeaderWithConfigPrecedence(target http.Header, source http.Header, key, configValue, fallbackValue string) {
	if target == nil {
		return
	}
	if strings.TrimSpace(target.Get(key)) != "" {
		return
	}
	if val := strings.TrimSpace(configValue); val != "" {
		target.Set(key, val)
		return
	}
	if source != nil {
		if val := strings.TrimSpace(source.Get(key)); val != "" {
			target.Set(key, val)
			return
		}
	}
	if val := strings.TrimSpace(fallbackValue); val != "" {
		target.Set(key, val)
	}
}

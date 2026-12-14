package executor

import (
	"context"
	"maps"
	"net/http"
	"net/textproto"
	"sort"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/misc"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func (e *CodexWebsocketsExecutor) prepareSessionInstructions(ctx context.Context, doc *ojson.Doc, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, sess *codexWebsocketSession, wsURL string, useSIWC bool, scope helps.CodexSocketScope) (helps.CodexInstructionTurn, error) {
	if sess == nil || opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return helps.PrepareCodexSessionInstructions(ctx, doc, req, opts, nil, nil, false)
	}
	authID := ""
	if auth != nil {
		authID = auth.ID
	}
	conn, _ := existingWebsocketSessionConn(sess, authID, wsURL, executionProxyURL(ctx, sess.effectiveConfig(authID, e.cfg), auth), useSIWC)
	sess.connMu.Lock()
	if !sess.identity.SameScope(scope) {
		conn = nil
	}
	sess.connMu.Unlock()
	return helps.PrepareCodexSessionInstructions(ctx, doc, req, opts, &sess.sessionInstructions, conn, false)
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
	if identity := helps.CodexIdentity(ctx); identity.Projects() {
		if err := identity.ProjectBody(doc); err != nil {
			return nil, false, err
		}
		return identity.CacheHeaders(), identity.ApplyCache(doc), nil
	}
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

func applyCodexWebsocketHeaders(ctx context.Context, headers http.Header, auth *cliproxyauth.Auth, token string, cfg *config.Config, nativeRequest bool, clientHeaders ...http.Header) http.Header {
	headers, _ = buildCodexWebsocketHeaders(ctx, headers, auth, token, cfg, nativeRequest, clientHeaders...)
	return headers
}

func (e *CodexWebsocketsExecutor) prepareHandshake(ctx context.Context, headers http.Header, auth *cliproxyauth.Auth, token string, native bool, client http.Header, model string, body []byte, scope *helps.CodexSocketScope) http.Header {
	headers, custom := buildCodexWebsocketHeaders(ctx, headers, auth, token, e.cfg, native, client)
	applyCodexRoutingHint(ctx, headers, auth, model, body, client)
	overrides := applyModelHeaderOverrides(headers, model)
	identity := helps.CodexIdentity(ctx)
	if _, explicit := headers[http.CanonicalHeaderKey("ChatGPT-Account-ID")]; identity.Projects() && explicit {
		// An explicit Header.Set uses canonical casing, unlike the built-in value.
		delete(headers, "ChatGPT-Account-ID")
	}
	scope.HandshakeOverrides(custom, overrides)
	return headers
}

func buildCodexWebsocketHeaders(ctx context.Context, headers http.Header, auth *cliproxyauth.Auth, token string, cfg *config.Config, nativeRequest bool, clientHeaders ...http.Header) (http.Header, http.Header) {
	if headers == nil {
		headers = http.Header{}
	}
	if strings.TrimSpace(token) != "" {
		headers.Set("Authorization", "Bearer "+token)
	} else {
		headers.Del("Authorization")
	}

	var ginHeaders http.Header
	if len(clientHeaders) > 0 && clientHeaders[0] != nil {
		ginHeaders = clientHeaders[0].Clone()
	} else if ginCtx, ok := ctx.Value("gin").(*gin.Context); ok && ginCtx != nil && ginCtx.Request != nil {
		ginHeaders = ginCtx.Request.Header.Clone()
	}

	if codexUseSIWCForRequest(ctx, auth, clientHeaders...) {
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
		util.ApplyCustomHeadersFromAttrs(req, attrs, ginHeaders)
		return headers, nil
	}

	isAPIKey := codexAuthUsesAPIKey(auth)
	identity := helps.CodexIdentity(ctx)
	cfgUserAgent, cfgBetaFeatures := codexHeaderDefaults(cfg, auth)
	if headerValueCaseInsensitive(headers, "x-codex-beta-features") == "" {
		if val := headerValueCaseInsensitive(ginHeaders, "x-codex-beta-features"); val != "" {
			headers.Set("x-codex-beta-features", val)
		} else if cfgBetaFeatures != "" {
			headers.Set("x-codex-beta-features", cfgBetaFeatures)
		}
	}
	misc.EnsureHeader(headers, ginHeaders, "x-codex-turn-state", "")
	// A device handshake can use the client's turn as a source, but the
	// turn itself belongs to the frame. Explicit operator headers run below.
	if !identity.Projects() {
		misc.EnsureHeader(headers, ginHeaders, "x-codex-turn-metadata", "")
	}
	misc.EnsureHeader(headers, ginHeaders, "x-client-request-id", "")
	misc.EnsureHeader(headers, ginHeaders, "x-codex-window-id", "")
	misc.EnsureHeader(headers, ginHeaders, "thread-id", "")
	ensureMultiValueHeader(headers, ginHeaders, "x-codex-exclude")
	ensureMultiValueHeader(headers, ginHeaders, "x-codex-exclude-stream-fields")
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
	if !identity.Projects() && strings.Contains(headers.Get("User-Agent"), "Mac OS") {
		sessionFallback = uuid.NewString()
	}
	ensureCodexWebsocketSessionHeader(headers, ginHeaders, sessionFallback)
	if nativeRequest && !identity.Projects() && isCodexCloakingDisabled(cfg, auth) {
		deleteHeaderCaseInsensitive(headers, "session_id")
		deleteHeaderCaseInsensitive(headers, "conversation_id")
		for key, values := range ginHeaders {
			switch strings.ToLower(key) {
			case "session-id", "session_id", "conversation_id", "x-codex-routing-hint":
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
	identity.ApplyHeaders(headers, ginHeaders)
	var custom http.Header
	if identity.Projects() || cliproxyauth.CodexOrdinaryOAuth(auth, false) {
		// Keep resolved overrides separate from generated cache aliases.
		custom = make(http.Header)
		req.Header = custom
	}
	util.ApplyCustomHeadersFromAttrs(req, attrs, ginHeaders)
	maps.Copy(headers, custom)
	applyCodexCloakingHeaders(headers, cfg, auth)

	return headers, custom
}

// Read only the live socket's binding. A detached session can retain its
// previous handshake for history checks, never for new thread observations.
func (sess *codexWebsocketSession) threadHandshake(conn *websocket.Conn) helps.CodexHandshake {
	if sess != nil {
		sess.connMu.Lock()
		defer sess.connMu.Unlock()
		if sess.conn != nil && (conn == nil || sess.conn == conn) {
			return sess.identity
		}
	}
	return helps.CodexHandshake{}
}

func (sess *codexWebsocketSession) commitThread(ctx context.Context, conn *websocket.Conn, observation helps.CodexThreadObservation) {
	if observation != (helps.CodexThreadObservation{}) {
		observation.Commit(ctx, sess.threadHandshake(conn))
	}
}

func (e *CodexWebsocketsExecutor) checkIdentity(ctx context.Context, sess *codexWebsocketSession, headers http.Header, body []byte, auth *cliproxyauth.Auth, wsURL string, useSIWC bool, scope helps.CodexSocketScope, original []byte, lifecycle cliproxyexecutor.ExecutionLifecycle) (helps.CodexThreadObservation, error) {
	var empty helps.CodexThreadObservation
	if err := helps.CheckCodexRebuild(ctx, body); err != nil {
		return empty, err
	}
	identity := helps.CodexIdentity(ctx)
	if err := identity.CheckHeaders(headers); err != nil {
		return empty, err
	}
	if sess == nil {
		return empty, identity.CheckBody(body)
	}
	sess.connMu.Lock()
	bound, conn := sess.identity, sess.conn
	previous := sess.wsURL != ""
	reconnected := sess.reconnected
	sess.connMu.Unlock()
	if identity == nil && !bound.Enabled() && !scope.Bound() {
		return empty, nil
	}
	checked, err := identity.CheckFrame(body, previous && (!bound.SameScope(scope) || conn == nil))
	if err != nil {
		return empty, err
	}
	authID := ""
	if auth != nil {
		authID = auth.ID
	}
	if identity.ThreadBound() && (conn == nil || !bound.HoldsThread(identity)) {
		return empty, &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true, NotSent: true}
	}
	// Required-socket callers already distinguish a lost write (409) from
	// a clean disconnect (426) without dialing or sending a frame.
	if !previous || conn == nil && bound.SameScope(scope) && cliproxyexecutor.RequiredUpstreamWebsocket(ctx) {
		return checked.Observation(headers), nil
	}
	changed := !bound.Matches(identity, scope, headers) || websocketSessionTargetChanged(sess, authID, wsURL, executionProxyURL(ctx, sess.effectiveConfig(authID, e.cfg), auth), useSIWC)
	if !changed && conn != nil {
		// Off delegates unknown references to the original upstream. After
		// reconnecting, only replies on this connection can be continued.
		if identity == nil && scope.Bound() && reconnected {
			var unique bool
			checked.Parent, unique = helps.CodexHistoryParent(body)
			if !unique {
				return empty, cliproxyauth.NewCodexUnknownParentError()
			}
		}
		if parent := checked.Parent; parent != "" {
			sess.activeMu.Lock()
			_, terminal := sess.terminalResponseIDs[parent]
			known := sess.responseStateConn == conn && (terminal || sess.activeResponseID == parent || sess.duplexWaitingParent == parent)
			sess.activeMu.Unlock()
			if !known {
				return empty, cliproxyauth.NewCodexUnknownParentError()
			}
		}
		return checked.Observation(headers), nil
	}
	if changed && conn != nil {
		if !scope.Bound() {
			lifecycle = nil
		}
		e.invalidateUpstreamConnWithNotify(sess, conn, "identity_changed", nil, false, lifecycle)
	}
	if checked.Continuation || cliproxyexecutor.RequiredUpstreamWebsocket(ctx) || !helps.CodexFullContext(body) || len(original) > 0 && !helps.CodexFullContext(original) {
		return empty, &cliproxyexecutor.UpstreamWebsocketTurnError{FullContextRequired: true, NotSent: true}
	}
	return checked.Observation(headers), nil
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
	return cliproxyauth.CodexAuthUsesAPIKey(auth)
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

// ensureMultiValueHeader copies all non-empty trimmed values for key from source
// into target under the canonical header name, preserving repeated header lines.
func ensureMultiValueHeader(target http.Header, source http.Header, key string) {
	key = strings.TrimSpace(key)
	if target == nil || source == nil || key == "" {
		return
	}
	canonicalKey := textproto.CanonicalMIMEHeaderKey(key)
	matchingKeys := make([]string, 0, 1)
	for existingKey := range source {
		if strings.EqualFold(existingKey, key) {
			matchingKeys = append(matchingKeys, existingKey)
		}
	}
	if len(matchingKeys) == 0 {
		return
	}
	if len(matchingKeys) > 1 {
		sort.Slice(matchingKeys, func(i, j int) bool {
			if matchingKeys[i] == matchingKeys[j] {
				return false
			}
			if matchingKeys[i] == canonicalKey {
				return true
			}
			if matchingKeys[j] == canonicalKey {
				return false
			}
			return matchingKeys[i] < matchingKeys[j]
		})
	}
	values := make([]string, 0, len(source[matchingKeys[0]]))
	for _, existingKey := range matchingKeys {
		for _, raw := range source[existingKey] {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				values = append(values, trimmed)
			}
		}
	}
	if len(values) == 0 {
		return
	}
	deleteHeaderCaseInsensitive(target, key)
	for _, val := range values {
		target.Add(canonicalKey, val)
	}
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

package helps

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func codexIdentityCaller(opts coreexecutor.Options) string {
	if opts.WebsocketCallerScope != nil {
		return *opts.WebsocketCallerScope
	}
	return metadataString(opts.Metadata, coreexecutor.CallerScopeMetadataKey)
}

// Ownership can be narrowed by a credential's claims. This internal
// partition never supplies a device ID or a deterministic wire identifier.
func codexIdentityOwner(auth *coreauth.Auth, opts coreexecutor.Options) string {
	account, member := coreauth.CodexMetadataSubject(auth)
	parts := []string{auth.ID, codexIdentityCaller(opts), account, member}
	for _, key := range []string{"access_token", "id_token"} {
		token, _ := auth.Metadata[key].(string)
		if !strings.Contains(token, ".") {
			continue
		}
		claims, err := codexauth.ParseJWTToken(strings.TrimSpace(token))
		if err != nil || claims == nil {
			continue
		}
		a := strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID)
		u := strings.TrimSpace(claims.CodexAuthInfo.ChatgptUserID)
		if a != "" && a != account || u != "" && u != member {
			parts = append(parts, key, a, u)
		}
	}
	return codexIdentityHash(parts...)
}

var errCodexWebsocketDisabled = errors.New("websocket credential is no longer enabled")

// CheckLive uses a single credential lookup per checkpoint, including the
// legacy enabled check. External SDK checks remain independently authoritative.
func (s *CodexIdentitySnapshot) CheckLive(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) error {
	if auth == nil || !coreexecutor.WebsocketAuthEnabled(ctx, auth.ID) {
		return errCodexWebsocketDisabled
	}
	current, live, ok := coreauth.CodexWebsocketLookup(ctx, auth.ID)
	if !ok {
		return nil
	}
	if current == nil || current.Disabled || current.Status == coreauth.StatusDisabled {
		return errCodexWebsocketDisabled
	}
	if live == nil {
		live = cfg
	}
	if !s.matchesLive(ctx, cfg, live, auth, current, req, opts) {
		return coreexecutor.NewUpstreamWebsocketReplayRequiredError()
	}
	return nil
}

func (s *CodexIdentitySnapshot) matchesLive(ctx context.Context, cfg, live *config.Config, auth, current *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) bool {
	useSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, current, opts.Headers)
	if !coreauth.CodexConvergenceEnabled(live, current, useSIWC) {
		return s == nil
	}
	if !s.Projects() {
		return false
	}
	subject := codexReferenceDeviceSubject(current)
	if len(subject) == 0 || codexIdentityOwner(current, codexIdentityOptions(ctx, req, opts)) != s.owner ||
		codexInstallationID(live, codexReferenceSubjectID(subject)) != s.values.installation {
		return false
	}
	if cfg != nil && live != nil && (cfg.CodexHeaderDefaults != live.CodexHeaderDefaults || cfg.Codex.DisableCodexCloaking != live.Codex.DisableCodexCloaking) {
		return false
	}
	if maps.Equal(auth.Attributes, current.Attributes) {
		return true
	}
	if auth.Attributes[coreauth.AttributeCodexDisableCloaking] != current.Attributes[coreauth.AttributeCodexDisableCloaking] {
		return false
	}
	// A duplex writer still holds the first turn's credential. Check live
	// operator overrides without binding the socket to a rotating bearer token.
	overrides := func(a *coreauth.Auth) http.Header {
		r := (&http.Request{Header: make(http.Header)}).WithContext(ctx)
		util.ApplyCustomHeadersFromAttrs(r, a.Attributes, opts.Headers)
		return r.Header
	}
	before, after := overrides(auth), overrides(current)
	for _, name := range codexHandshakeHeaders {
		if before.Get(name) != after.Get(name) {
			return false
		}
	}
	return true
}

func (s *CodexIdentitySnapshot) MatchesTurn(ctx context.Context, cfg *config.Config, a *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) bool {
	if !coreauth.CodexConvergenceEnabled(cfg, a, coreauth.IsCodexUseSIWCForRequest(ctx, a, opts.Headers)) {
		return s == nil
	}
	if !s.Projects() {
		return false
	}
	input := codexIdentityOptions(ctx, req, opts)
	return codexIdentityInputs(input.Headers).source(codexIdentityOwner(a, input)) == s.source
}

// CodexHandshake keeps the actual connection aliases separate from each
// frame's prompt cache key. Only immutable attempt data survives the dial.
type CodexHandshake struct {
	source, binding   string
	socket            string
	inbound, outbound [32]byte
}

var codexSocketSequence atomic.Uint64

var codexHandshakeHeaders = []string{
	"X-Codex-Installation-Id", "Session-Id", "Session_id", "Conversation_id", "Thread-Id",
	"ChatGPT-Account-ID", "Version", "Originator", "OpenAI-Beta", "X-Codex-Beta-Features", "User-Agent",
}

// A configured alias can exactly match the generated value on the first
// frame. Record its origin without retaining the credential's header map.
func (s *CodexIdentitySnapshot) WithHandshakeOverrides(ctx context.Context, custom http.Header, model map[string]string) context.Context {
	if !s.Projects() {
		return ctx
	}
	session, conversation := custom.Get("Session_id") != "", custom.Get("Conversation_id") != ""
	for key := range model {
		session = session || strings.EqualFold(key, "Session_id")
		conversation = conversation || strings.EqualFold(key, "Conversation_id")
	}
	if !session && !conversation {
		return ctx
	}
	next := *s
	next.explicitSession, next.explicitConversation = session, conversation
	return next.Context(ctx)
}

func (s *CodexIdentitySnapshot) Context(ctx context.Context) context.Context {
	if s == nil && CodexIdentity(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, codexIdentityKey{}, s)
}

// Duplex successors can reference responses on the newly bound socket.
// Dispatch metadata still describes the first attempt and must stay intact.
func (s *CodexIdentitySnapshot) DuplexContext(ctx context.Context) context.Context {
	ctx = coreauth.WithCodexWebsocketHistory(ctx, coreauth.CodexWebsocketHistory{})
	if s == nil || !s.failover && s.thread == nil {
		return ctx
	}
	next := *s
	// A control frame cannot inherit the first business turn's parent.
	next.thread = nil
	next.failover, next.successor = false, s.failover
	return next.Context(ctx)
}

func (s *CodexIdentitySnapshot) Handshake(headers http.Header) CodexHandshake {
	if s == nil {
		return CodexHandshake{}
	}
	return CodexHandshake{source: s.source, binding: s.handshakeBinding(headers),
		socket: strconv.FormatUint(codexSocketSequence.Add(1), 10), inbound: s.threadHeaders,
		outbound: codexThreadHeaderDigest(headers, s.cacheSession)}
}

func (s *CodexIdentitySnapshot) handshakeBinding(headers http.Header) string {
	if s == nil {
		return ""
	}
	parts := []string{"device", s.source}
	for _, name := range codexHandshakeHeaders {
		value := codexIdentityHeaderValue(headers, name)
		// The source already binds the real session. Ignore the cache's
		// per-frame aliases for comparison only, never for a fresh dial.
		if name == "Session_id" && !s.explicitSession || name == "Conversation_id" && !s.explicitConversation {
			cacheAlias := s.cacheSession
			if name == "Conversation_id" {
				cacheAlias = s.cacheConversation
			}
			if value == s.values.session || value == cacheAlias {
				value = ""
			}
		}
		parts = append(parts, value)
	}
	return codexIdentityHash(parts...)
}

func (h CodexHandshake) Matches(s *CodexIdentitySnapshot, headers http.Header) bool {
	return h.SameSource(s) && h.binding == s.handshakeBinding(headers)
}

func (h CodexHandshake) Enabled() bool { return h.binding != "" }

func (h CodexHandshake) SameSource(s *CodexIdentitySnapshot) bool {
	if s == nil {
		return !h.Enabled()
	}
	return s.Projects() && h.source == s.source
}

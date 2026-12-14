package helps

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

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
func codexGrant(auth *coreauth.Auth) [32]byte {
	account, member := coreauth.CodexMetadataSubject(auth)
	var buf [11]string
	parts := append(buf[:0], auth.ID, account, member, strconv.FormatUint(auth.RegistrationEpoch, 10), strconv.FormatUint(auth.CodexContinuityGeneration(), 10))
	keys := [...]string{"access_token", "id_token"}
	for i, owner := range auth.CodexClaimOwners() {
		if owner != [2]string{} {
			parts = append(parts, keys[i], owner[0], owner[1])
		}
	}
	return codexIdentityDigest(parts...)
}

func codexIdentityOwner(auth *coreauth.Auth, opts coreexecutor.Options) string {
	return codexCallerOwner(codexGrant(auth), opts)
}

func codexCallerOwner(grant [32]byte, opts coreexecutor.Options) string {
	return codexIdentityHash(string(grant[:]), codexIdentityCaller(opts))
}

var errCodexWebsocketDisabled = errors.New("websocket credential is no longer enabled")

func codexContextRequired() error {
	return &coreexecutor.UpstreamWebsocketTurnError{FullContextRequired: true, NotSent: true}
}

// CodexSocketScope binds a selected ordinary OAuth channel to the caller
// and the original session. It never contains the credential or wire IDs.
type CodexSocketScope struct {
	grant, source                         [32]byte
	explicitSession, explicitConversation bool
}

func (s *CodexIdentitySnapshot) SocketScope(ctx context.Context, a *coreauth.Auth, useSIWC bool, req coreexecutor.Request, opts coreexecutor.Options) CodexSocketScope {
	if s != nil {
		return s.scope
	}
	if !coreauth.CodexOrdinaryOAuth(a, useSIWC) {
		return CodexSocketScope{}
	}
	return codexSocketScope(codexGrant(a), codexIdentityOptions(ctx, req, opts), false)
}

func codexSocketScope(grant [32]byte, opts coreexecutor.Options, device bool) CodexSocketScope {
	return readCodexIdentityInputs(opts.Headers, false).scope(grant, codexIdentityCaller(opts), device)
}

func (scope CodexSocketScope) Bound() bool { return scope.grant != ([32]byte{}) }
func (c CodexSocketScope) sameSource(other CodexSocketScope) bool {
	return c.grant == other.grant && c.source == other.source
}
func (h CodexHandshake) SameScope(scope CodexSocketScope) bool { return h.scope.sameSource(scope) }

// CheckLive uses a single credential lookup per checkpoint, including the
// legacy enabled check. External SDK checks remain independently authoritative.
func (s *CodexIdentitySnapshot) CheckLive(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options, scopes ...CodexSocketScope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if auth == nil || auth.Disabled || auth.Status == coreauth.StatusDisabled || !coreexecutor.WebsocketAuthEnabled(ctx, auth.ID) {
		return errCodexWebsocketDisabled
	}
	var scope CodexSocketScope
	if len(scopes) > 0 {
		scope = scopes[0]
	} else {
		scope = s.SocketScope(ctx, auth, coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers), req, opts)
	}
	if scope.Bound() && coreauth.CodexOAuthRevoked(auth) {
		return errCodexWebsocketDisabled
	}
	var scratch coreauth.Auth
	current, live, ok := coreauth.LookupCodexWebsocketForWrite(ctx, auth.ID, &scratch)
	if !ok {
		return ctx.Err()
	}
	if current == nil || current.Disabled || current.Status == coreauth.StatusDisabled || scope.Bound() && coreauth.CodexOAuthRevoked(current) {
		return errCodexWebsocketDisabled
	}
	if live == nil {
		live = cfg
	}
	if !s.matchesLive(ctx, cfg, live, auth, current, req, opts, scope) {
		return codexContextRequired()
	}
	return ctx.Err()
}

func (s *CodexIdentitySnapshot) matchesLive(ctx context.Context, cfg, live *config.Config, auth, current *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options, bound CodexSocketScope) bool {
	useSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, current, opts.Headers)
	ordinary, device := coreauth.CodexResponsesIdentity(live, current, useSIWC)
	if device != (s != nil) || bound.Bound() != ordinary {
		return false
	}
	if !bound.Bound() {
		return s == nil
	}
	if !bound.sameSource(codexSocketScope(codexGrant(current), codexIdentityOptions(ctx, req, opts), device)) {
		return false
	}
	// The derived installation is determined by the already checked grant.
	if s.Projects() && live != nil && (cfg == nil || live.Codex.IdentityConvergence.InstallationID != cfg.Codex.IdentityConvergence.InstallationID) && codexInstallationID(live, codexReferenceSubjectID(codexReferenceDeviceSubject(current))) != s.values.installation {
		return false
	}
	if auth.ProxyURL != current.ProxyURL || auth.Attributes["base_url"] != current.Attributes["base_url"] || auth.Attributes["websockets"] != current.Attributes["websockets"] {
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
	for _, name := range coreauth.CodexHandshakeHeaders() {
		if before.Get(name) != after.Get(name) {
			return false
		}
	}
	return true
}

func (s *CodexIdentitySnapshot) MatchesTurn(ctx context.Context, cfg *config.Config, a *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options, scopes ...CodexSocketScope) bool {
	useSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, a, opts.Headers)
	ordinary, device := coreauth.CodexResponsesIdentity(cfg, a, useSIWC)
	if device != (s != nil) {
		return false
	}
	if !device && len(scopes) == 0 {
		return s == nil
	}
	var bound CodexSocketScope
	if len(scopes) > 0 {
		bound = scopes[0]
	} else if s != nil {
		bound = s.scope
	}
	if !bound.Bound() {
		return s == nil && !ordinary
	}
	return ordinary && bound.sameSource(codexSocketScope(codexGrant(a), codexIdentityOptions(ctx, req, opts), device))
}

// Interrupts bypass turn preparation. A credential lookup must not retain
// either the access token or a request context on the socket.
func (h CodexHandshake) CheckInterrupt(ctx context.Context, id string) error {
	if !h.scope.Bound() {
		return nil
	}
	var scratch coreauth.Auth
	a, cfg, ok := coreauth.LookupCodexWebsocketForWrite(ctx, id, &scratch)
	if !ok {
		return nil
	}
	if a == nil || a.Disabled || a.Status == coreauth.StatusDisabled || coreauth.CodexOAuthRevoked(a) {
		return errCodexWebsocketDisabled
	}
	if !coreauth.CodexOrdinaryOAuth(a, false) || h.scope.grant != codexGrant(a) || cfg != nil && coreauth.CodexConvergenceEnabled(cfg, a, false) != (h.socket != "") {
		return codexContextRequired()
	}
	return nil
}

// CodexHandshake keeps the actual connection aliases separate from each
// frame's prompt cache key. Only immutable attempt data survives the dial.
type CodexHandshake struct {
	scope             CodexSocketScope
	binding           [32]byte
	socket            string
	inbound, outbound [32]byte
}

var codexSocketSequence atomic.Uint64

// A configured alias can exactly match the generated value on the first
// frame. Record its origin without retaining the credential's header map.
func (scope *CodexSocketScope) HandshakeOverrides(custom http.Header, model map[string]string) {
	session, conversation := custom.Get("Session_id") != "", custom.Get("Conversation_id") != ""
	for key := range model {
		session = session || strings.EqualFold(key, "Session_id")
		conversation = conversation || strings.EqualFold(key, "Conversation_id")
	}
	scope.explicitSession, scope.explicitConversation = session, conversation
}

func (s *CodexIdentitySnapshot) Context(ctx context.Context) context.Context {
	if s == nil && CodexIdentity(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, codexIdentityKey{}, s)
}

// Only the dispatch that established the socket crossed a credential
// boundary. Preserve its metadata for other consumers.
func CodexDuplexMetadata(metadata map[string]any) map[string]any {
	if changed, _ := metadata[coreexecutor.CrossAccountFailoverMetadataKey].(bool); changed {
		metadata = maps.Clone(metadata)
		delete(metadata, coreexecutor.CrossAccountFailoverMetadataKey)
	}
	return metadata
}

// Duplex successors can reference responses on the newly bound socket.
func (s *CodexIdentitySnapshot) DuplexContext(ctx context.Context) context.Context {
	ctx = coreauth.WithCodexWebsocketHistory(ctx, coreauth.CodexWebsocketHistory{})
	if required, _ := ctx.Value(codexRebuildKey{}).(bool); required {
		ctx = context.WithValue(ctx, codexRebuildKey{}, false)
	}
	if s == nil || !s.failover && s.thread == nil {
		return ctx
	}
	next := *s
	// A control frame cannot inherit the first business turn's parent.
	next.thread = nil
	next.failover = false
	return next.Context(ctx)
}

func (s *CodexIdentitySnapshot) Handshake(headers http.Header, scopes ...CodexSocketScope) CodexHandshake {
	var scope CodexSocketScope
	if len(scopes) > 0 {
		scope = scopes[0]
	} else if s != nil {
		scope = s.scope
	}
	if !scope.Bound() {
		return CodexHandshake{}
	}
	if s == nil {
		return CodexHandshake{scope: scope, binding: s.handshakeBinding(headers, scope)}
	}
	return CodexHandshake{scope: scope, binding: s.handshakeBinding(headers, scope), socket: strconv.FormatUint(codexSocketSequence.Add(1), 10), inbound: s.threadHeaders,
		outbound: codexThreadHeaderDigest(headers, s.cacheSession)}
}

func (s *CodexIdentitySnapshot) handshakeBinding(headers http.Header, scope CodexSocketScope) [32]byte {
	names := coreauth.CodexHandshakeHeaders()
	var parts [len(names)]string
	readCodexHeaderValues(headers, names[:], parts[:])
	for i, name := range names {
		value := parts[i]
		// The source already binds the real session. Ignore the cache's
		// per-frame aliases for comparison only, never for a fresh dial.
		if name == "Session_id" && !scope.explicitSession || name == "Conversation_id" && !scope.explicitConversation {
			if !s.Projects() {
				parts[i] = ""
				continue
			}
			cacheAlias := s.cacheSession
			if name == "Conversation_id" {
				cacheAlias = s.cacheConversation
			}
			if value == s.values.session || value == cacheAlias {
				value = ""
			}
		}
		parts[i] = value
	}
	return codexIdentityDigest(parts[:]...)
}

func (h CodexHandshake) Matches(s *CodexIdentitySnapshot, scope CodexSocketScope, headers http.Header) bool {
	return h.SameScope(scope) && h.binding == s.handshakeBinding(headers, scope)
}

func (h CodexHandshake) Enabled() bool { return h.scope.Bound() }

func (h CodexHandshake) SameSource(s *CodexIdentitySnapshot) bool {
	if s == nil {
		return !h.Enabled()
	}
	return s.Projects() && h.SameScope(s.scope)
}

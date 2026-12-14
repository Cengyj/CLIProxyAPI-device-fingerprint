package auth

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync/atomic"
	"unsafe"
	"weak"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexRefreshSourceKey struct{}

// A business 401 can race an administrative replacement before the refresh
// lock, during I/O or at publication. Carry only the epochs and the attempt sequence.
type codexRefreshOwnerKey struct{}
type codexRefreshOwner struct{ registration, continuity, sequence uint64 }

func codexRefreshDispatch(ctx context.Context) (codexRefreshOwner, bool) {
	if ctx == nil {
		return codexRefreshOwner{}, false
	}
	owner, ok := ctx.Value(codexRefreshOwnerKey{}).(codexRefreshOwner)
	return owner, ok
}

func codexRefreshSuperseded(ctx context.Context, current *Auth) bool {
	owner, ok := codexRefreshDispatch(ctx)
	return ok && owner.superseded(current)
}

func (owner codexRefreshOwner) superseded(current *Auth) bool {
	return (current == nil || current.RegistrationEpoch != owner.registration ||
		current.codexContinuity != owner.continuity || current.Disabled || current.Status == StatusDisabled)
}

// A 401 retry may keep the credential ID while replacing its owner. Defer
// comparison until the executor has selected the actual Responses channel.
func withCodexRefreshSource(ctx context.Context, previous *Auth, opts coreexecutor.Options) context.Context {
	if previous == nil || !strings.EqualFold(previous.Provider, "codex") || isOpenAIImageExecutionOptions(opts) {
		return ctx
	}
	var source atomic.Pointer[Auth]
	source.Store(previous)
	return context.WithValue(ctx, codexRefreshSourceKey{}, &source)
}

func CodexRefreshSource(ctx context.Context) *Auth {
	if source, ok := ctx.Value(codexRefreshSourceKey{}).(*atomic.Pointer[Auth]); ok {
		return source.Load()
	}
	return nil
}

// A retry can create a long-lived duplex stream. Only its initial attempt
// (including synchronous fallback) needs the previous credential.
func releaseCodexRefreshSource(ctx context.Context) {
	if source, ok := ctx.Value(codexRefreshSourceKey{}).(*atomic.Pointer[Auth]); ok {
		source.Store(nil)
	}
}

var errCodexUnknownParent = errors.New("unknown parent on a retained Codex websocket")

// NewCodexUnknownParentError rejects one unsent reference without invalidating
// other responses on the same live, owner-matched connection.
func NewCodexUnknownParentError() error {
	return &coreexecutor.UpstreamWebsocketTurnError{
		FullContextRequired: true, NotSent: true, Cause: errCodexUnknownParent,
	}
}

// IsCodexUnknownParentError distinguishes an invalid reference from a change
// of owner or a disconnected upstream. Only the reference was rejected.
func IsCodexUnknownParentError(err error) bool {
	return errors.Is(err, errCodexUnknownParent)
}

func (s *HomeDispatchSelection) endAfterRequestError(reason string, err error) {
	if s.Retained() && IsCodexUnknownParentError(err) {
		return
	}
	s.End(reason)
}

type codexWebsocketLookupKey struct{}

// WithCodexWebsocketLookup exposes the handler's session-aware credential
// lookup and the latest accepted config to an already running duplex stream.
func (m *Manager) WithCodexWebsocketLookup(ctx context.Context, lookup func(string) (*Auth, bool)) context.Context {
	if m == nil || lookup == nil {
		return ctx
	}
	return context.WithValue(ctx, codexWebsocketLookupKey{}, func(id string) (*Auth, *config.Config) {
		current, ok := lookup(id)
		// The callback may publish a replacement or reload configuration.
		// Reconcile local registrations with the config in one read section,
		// without repeating the callback or overriding an independent denial.
		m.mu.RLock()
		defer m.mu.RUnlock()
		cfg, _ := m.runtimeConfig.Load().(*config.Config)
		if !ok || current == nil || current.ID != id {
			return nil, cfg
		}
		if current.RegistrationEpoch != 0 && (cfg == nil || !cfg.Home.Enabled) && m.authEpochs[id] != 0 &&
			!current.Disabled && current.Status != StatusDisabled && !CodexOAuthRevoked(current) {
			latest := m.auths[id]
			if latest == nil {
				return nil, cfg
			}
			if latest.RegistrationEpoch != current.RegistrationEpoch || latest.Generation != current.Generation {
				return latest.Clone(), cfg
			}
		}
		return current, cfg
	})
}

type codexSocketSession struct {
	manager *Manager
	id      string
}

// WithCodexWebsocketSession binds the built-in handler to the same local or
// session-scoped registration for both turns and interrupts. No credentials
// are captured. SDK callers can still install their own lookup callback.
func (m *Manager) WithCodexWebsocketSession(ctx context.Context, sessionID string) context.Context {
	if m == nil {
		return ctx
	}
	if _, custom := ctx.Value(codexWebsocketLookupKey{}).(func(string) (*Auth, *config.Config)); custom {
		return ctx
	}
	return context.WithValue(ctx, codexWebsocketLookupKey{}, codexSocketSession{m, strings.TrimSpace(sessionID)})
}

// HTTP conversions bypass the downstream WebSocket handler. Bind local
// dispatches to the same live registration without replacing an SDK lookup.
func (m *Manager) withCodexHTTPConversion(ctx context.Context, a *Auth, opts coreexecutor.Options) context.Context {
	if a == nil || !strings.EqualFold(a.Provider, "codex") || coreexecutor.DownstreamWebsocket(ctx) ||
		opts.Alt == "responses/compact" || isOpenAIImageExecutionOptions(opts) {
		return ctx
	}
	if enabled, _ := a.BoolOption(AttributeHTTPToWebsockets); !enabled || !CodexOrdinaryOAuth(a, IsCodexUseSIWCForRequest(ctx, a, opts.Headers)) {
		return ctx
	}
	return m.WithCodexWebsocketSession(ctx, "")
}

func CodexWebsocketLookup(ctx context.Context, id string) (*Auth, *config.Config, bool) {
	return LookupCodexWebsocketAuth(ctx, id, nil)
}

// LookupCodexWebsocketAuth takes a fresh, coherent read of the registration.
// A non-nil scratch record requests only the fields used for live checks,
// excluding quota, model state, routing pools and other execution history.
func LookupCodexWebsocketAuth(ctx context.Context, id string, scratch *Auth) (*Auth, *config.Config, bool) {
	return lookupCodexWebsocketAuth(ctx, id, scratch, false)
}

// LookupCodexWebsocketForWrite is the write-side view of the current registration.
// It excludes unrelated nested metadata from the manager read section. SDK
// lookups still receive the original callback and retain their veto.
func LookupCodexWebsocketForWrite(ctx context.Context, id string, scratch *Auth) (*Auth, *config.Config, bool) {
	return lookupCodexWebsocketAuth(ctx, id, scratch, true)
}

func lookupCodexWebsocketAuth(ctx context.Context, id string, scratch *Auth, forWrite bool) (*Auth, *config.Config, bool) {
	if ctx == nil {
		return nil, nil, false
	}
	switch lookup := ctx.Value(codexWebsocketLookupKey{}).(type) {
	case func(string) (*Auth, *config.Config):
		a, cfg := lookup(id)
		return a, cfg, true
	case codexSocketSession:
		m := lookup.manager
		m.mu.RLock()
		defer m.mu.RUnlock()
		cfg, _ := m.runtimeConfig.Load().(*config.Config)
		a := m.auths[id]
		if lookup.id != "" && (a == nil || cfg != nil && cfg.Home.Enabled) {
			if home := m.homeRuntimeAuths[lookup.id][id]; home != nil {
				a = home
			}
		}
		if a == nil || a.ID != id {
			return nil, cfg, true
		}
		if scratch == nil {
			return a.Clone(), cfg, true
		}
		*scratch = Auth{
			ID: a.ID, Provider: a.Provider, RegistrationEpoch: a.RegistrationEpoch,
			Generation: a.Generation, codexContinuity: a.codexContinuity, codexClaims: a.codexClaims,
			Disabled: a.Disabled, Status: a.Status, Unavailable: a.Unavailable,
			NextRefreshAfter: a.NextRefreshAfter, NextRetryAfter: a.NextRetryAfter,
			RejectedAccessToken: a.RejectedAccessToken, ProxyURL: a.ProxyURL,
			Attributes: maps.Clone(a.Attributes),
		}
		if forWrite {
			scratch.Metadata = codexWriteMetadata(a.Metadata)
		} else {
			scratch.Metadata = CloneMetadata(a.Metadata)
		}
		if a.LastError != nil {
			scratch.LastError = a.LastError.Clone()
		}
		return scratch, cfg, true
	default:
		return nil, nil, false
	}
}

// Keep the inputs to AuthKind, SIWC selection, revocation, convergence and
// ownership together. Never retain a reference to manager-owned containers.
func codexWriteMetadata(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, min(len(src), 8))
	for key, value := range src {
		switch key {
		case AttributeAuthKind, AttributeAPIKey, "api-key", "use_siwc", config.CodexConvergenceMetadataKey,
			"access_token", "accessToken", "id_token", "refresh_token", "email", "token_type", "expires_at", "expired",
			"token", "siwc", "service_account", "account_id", "accountId", "chatgpt_account_id", "chatgpt_user_id", "chatgptUserId":
			dst[key] = cloneMetadataValue(value)
		}
	}
	return dst
}

// CodexAuthUsesAPIKey is shared by the executor and the OAuth identity gate.
func CodexAuthUsesAPIKey(a *Auth) bool {
	return a != nil && (a.AuthKind() == AuthKindAPIKey || authAttribute(a, AttributeAPIKey) != "")
}

// CodexOrdinaryOAuth classifies the selected Responses channel, including
// mixed grants. Socket ownership applies even when projection is disabled.
func CodexOrdinaryOAuth(a *Auth, useSIWC bool) bool {
	if a == nil || !strings.EqualFold(a.Provider, "codex") || useSIWC || a.AuthKind() != AuthKindOAuth || authAttribute(a, AttributeAPIKey) != "" {
		return false
	}
	// Explicit OAuth and mixed grants can mask conflicting API key evidence.
	for _, kind := range []string{authAttribute(a, AttributeAuthKind), authMetadataString(a, AttributeAuthKind)} {
		if kind != "" && normalizeAuthKind(kind) != AuthKindOAuth {
			return false
		}
	}
	if raw := a.Metadata[AttributeAuthKind]; raw != nil {
		if _, ok := raw.(string); !ok {
			return false
		}
	}
	return authMetadataString(a, AttributeAPIKey) == "" && authMetadataString(a, "api-key") == "" && authAttribute(a, "api-key") == ""
}

// CodexConvergenceEnabled reports whether this Responses attempt projects identity.
func CodexConvergenceEnabled(cfg *config.Config, a *Auth, useSIWC bool) bool {
	_, device := CodexResponsesIdentity(cfg, a, useSIWC)
	return device
}

// CodexResponsesIdentity resolves channel eligibility and projection together.
func CodexResponsesIdentity(cfg *config.Config, a *Auth, useSIWC bool) (ordinary, device bool) {
	if !CodexOrdinaryOAuth(a, useSIWC) {
		return false, false
	}
	mode, err := config.ParseCodexConvergenceMode(a.Metadata[config.CodexConvergenceMetadataKey])
	if err != nil {
		return true, false
	}
	if mode == "" && cfg != nil {
		mode, err = config.ParseCodexConvergenceMode(cfg.Codex.IdentityConvergence.Mode)
	}
	return true, err == nil && mode == config.CodexConvergenceDevice
}

// CodexMetadataSubject reads the trusted credential metadata used by device
// identity and history ownership. Empty or non-string values fall through to
// the next alias. Token claims remain a separate authorization concern.
func CodexMetadataSubject(auth *Auth) (accountID, userID string) {
	if auth == nil {
		return "", ""
	}
	value := func(keys ...string) string {
		for _, key := range keys {
			if raw, ok := auth.Metadata[key].(string); ok {
				if trimmed := strings.TrimSpace(raw); trimmed != "" {
					return trimmed
				}
			}
		}
		return ""
	}
	return value("account_id", "accountId", "chatgpt_account_id"), value("chatgpt_user_id", "chatgptUserId")
}

// CodexOAuthRevoked checks rejection of the ordinary grant independently
// of a mixed credential's nested SIWC token.
func CodexOAuthRevoked(a *Auth) bool {
	return a != nil && ((a.RejectedAccessToken != "" && a.RejectedAccessToken == authOuterAccessToken(a)) || hasUnauthorizedAuthFailure(a))
}

// CodexContinuityGeneration also distinguishes changes that occurred entirely
// between two writes (for example a disable followed by a re-enable).
func (a *Auth) CodexContinuityGeneration() uint64 { return a.codexContinuity }

// CodexHandshakeHeaders lists the connection-level fields in digest order.
// Return a value so an SDK caller cannot mutate the policy for another socket.
func CodexHandshakeHeaders() [11]string {
	return [11]string{
		"X-Codex-Installation-Id", "Session-Id", "Session_id", "Conversation_id", "Thread-Id",
		"ChatGPT-Account-ID", "Version", "Originator", "OpenAI-Beta", "X-Codex-Beta-Features", "User-Agent",
	}
}

func codexHandshakeOverrides(attrs map[string]string) map[string]string {
	var out map[string]string
	for key, value := range attrs {
		name, ok := strings.CutPrefix(key, "header:")
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		for _, field := range CodexHandshakeHeaders() {
			if strings.EqualFold(field, strings.TrimSpace(name)) {
				if out == nil {
					out = make(map[string]string)
				}
				out[field] = strings.TrimSpace(value)
				break
			}
		}
	}
	return out
}

func codexHandshakeAttributesChanged(before, after *Auth) bool {
	a, b := before.Attributes, after.Attributes
	return before.ProxyURL != after.ProxyURL || a["base_url"] != b["base_url"] || a["websockets"] != b["websockets"] ||
		a[AttributeCodexDisableCloaking] != b[AttributeCodexDisableCloaking] ||
		!maps.Equal(a, b) && !maps.Equal(codexHandshakeOverrides(a), codexHandshakeOverrides(b))
}

// A socket can be idle across multiple reloads. Publish the new epoch with
// changes to its effective mode or handshake. The global proxy is dial-only.
func (m *Manager) publishCodexConfig(previous, next *config.Config) {
	if previous == nil {
		m.runtimeConfig.Store(next)
		return
	}
	old, current := previous.Codex.IdentityConvergence, next.Codex.IdentityConvergence
	handshakeChanged := previous.CodexHeaderDefaults != next.CodexHeaderDefaults ||
		previous.Codex.DisableCodexCloaking != next.Codex.DisableCodexCloaking
	if old == current && !handshakeChanged {
		m.runtimeConfig.Store(next)
		return
	}
	interrupts := func(a *Auth) bool {
		ordinary, device := CodexResponsesIdentity(next, a, false)
		return ordinary && (handshakeChanged || device != CodexConvergenceEnabled(previous, a, false) ||
			device && old.InstallationID != current.InstallationID)
	}
	var updated []*Auth
	m.mu.Lock()
	for _, a := range m.auths {
		if !interrupts(a) {
			continue
		}
		a.Generation++
		a.codexContinuity = a.Generation
		if m.scheduler != nil {
			updated = append(updated, a.Clone())
		}
	}
	m.renewHomeCodexContinuityLocked(interrupts)
	m.runtimeConfig.Store(next)
	m.mu.Unlock()
	for _, a := range updated {
		m.scheduler.upsertAuth(a)
	}
}

func (m *Manager) preserveCodexContinuity(before, after *Auth, mode updateAuthMode) {
	if !strings.EqualFold(before.Provider, "codex") && !strings.EqualFold(after.Provider, "codex") {
		return
	}
	after.codexContinuity = before.codexContinuity
	cfg, _ := m.runtimeConfig.Load().(*config.Config)
	wasOAuth, wasDevice := CodexResponsesIdentity(cfg, before, false)
	oauth, device := CodexResponsesIdentity(cfg, after, false)
	if !wasOAuth && !oauth {
		return
	}
	// A refreshable 401 is part of a same-owner retry. A replacement after
	// rejection, or a disabled credential, requires a new client context.
	if wasOAuth != oauth || wasDevice != device || codexSubjectChanged(before, after) || codexHandshakeAttributesChanged(before, after) ||
		before.Disabled || before.Status == StatusDisabled || mode == updateModeReplace && CodexOAuthRevoked(before) {
		// Home refreshes may not supply a local generation.
		after.codexContinuity = max(after.Generation, before.codexContinuity+1)
	}
}

// Retain the selected ordinary Responses grant only for the duration of the
// result mutation. A credential ID and token alone cannot identify a dispatch.
func codexResultDispatch(ctx context.Context, a *Auth, opts coreexecutor.Options) *Auth {
	if a != nil && strings.EqualFold(a.Provider, "codex") && !isOpenAIImageExecutionOptions(opts) &&
		CodexOrdinaryOAuth(a, IsCodexUseSIWCForRequest(ctx, a, opts.Headers)) {
		return a
	}
	return nil
}

func (m *Manager) refreshAfterExecutionUnauthorized(ctx context.Context, a *Auth, err error, tried bool, opts coreexecutor.Options, seq uint64) (*Auth, bool, error) {
	if codexResultDispatch(ctx, a, opts) != nil {
		ctx = context.WithValue(ctx, codexRefreshOwnerKey{}, codexRefreshOwner{a.RegistrationEpoch, a.codexContinuity, seq})
	}
	return m.refreshAfterUnauthorizedForRequest(ctx, a, err, tried, opts.Headers)
}

// Metadata-only replacements need not change the token or credential version.
// Compare the dispatched owner while holding the existing result mutation gate.
func codexResultSuperseded(dispatched, current *Auth, rejectedByAttempt bool) bool {
	if dispatched == nil {
		return false
	}
	if dispatched.ID != current.ID || dispatched.RegistrationEpoch != current.RegistrationEpoch || dispatched.codexContinuity != current.codexContinuity ||
		current.Disabled || current.Status == StatusDisabled || !CodexOrdinaryOAuth(current, false) || !rejectedByAttempt && CodexOAuthRevoked(current) {
		return true
	}
	return codexSubjectChanged(dispatched, current)
}

func codexSubjectChanged(dispatched, current *Auth) bool {
	beforeAccount, beforeMember := CodexMetadataSubject(dispatched)
	afterAccount, afterMember := CodexMetadataSubject(current)
	return beforeAccount != afterAccount || beforeMember != afterMember || dispatched.CodexClaimOwners() != current.CodexClaimOwners()
}

type codexClaimSnapshot [2]struct {
	data            weak.Pointer[byte]
	size            int
	account, member string
}

// Prepare on private records before acquiring the manager lock. Merges,
// storage hooks and SDK callers can still replace either token afterwards.
func (a *Auth) prepareCodexClaims() {
	if !CodexOrdinaryOAuth(a, false) {
		a.codexClaims = nil
		return
	}
	snapshot := a.readCodexClaims(true)
	if snapshot == (codexClaimSnapshot{}) {
		a.codexClaims = nil
	} else if a.codexClaims == nil || *a.codexClaims != snapshot {
		a.codexClaims = new(snapshot)
	}
}

func (a *Auth) readCodexClaims(prepare bool) (result codexClaimSnapshot) {
	private := false
	for i, key := range [...]string{"access_token", "id_token"} {
		raw, _ := a.Metadata[key].(string)
		if !strings.Contains(raw, ".") {
			continue
		}
		// Equal length and the same live string storage prove byte identity.
		// Never dereference the data or keep the token alive through a clone.
		if a.codexClaims != nil && a.codexClaims[i].size == len(raw) && a.codexClaims[i].data.Value() == unsafe.StringData(raw) {
			result[i] = a.codexClaims[i]
			continue
		}
		claims, err := codexauth.ParseJWTToken(strings.TrimSpace(raw))
		if err == nil && claims != nil {
			if prepare {
				// weak.Make requires heap storage. Never register a pointer
				// into a literal, an SDK buffer, or a caller's metadata map.
				if !private {
					a.Metadata = maps.Clone(a.Metadata)
					private = true
				}
				owned := strings.Clone(raw)
				a.Metadata[key] = owned
				result[i].data = weak.Make(unsafe.StringData(owned))
				result[i].size = len(owned)
			}
			result[i].account = strings.Clone(strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID))
			result[i].member = strings.Clone(strings.TrimSpace(claims.CodexAuthInfo.ChatgptUserID))
		}
	}
	return result
}

// CodexClaimOwners narrows the current metadata owner on conflicting or
// additional claims. Neither token supplies a wire identity or authorizes a request.
func (a *Auth) CodexClaimOwners() (owners [2][2]string) {
	if a == nil {
		return owners
	}
	account, member := CodexMetadataSubject(a)
	for i, c := range a.readCodexClaims(false) {
		if c.account != "" && c.account != account || c.member != "" && c.member != member {
			owners[i] = [2]string{c.account, c.member}
		}
	}
	return owners
}

// CodexWebsocketHistory carries the original frame and a deferred tool-cache
// lookup. Only the executor knows the owner of the selected attempt.
type CodexWebsocketHistory struct {
	Original []byte
	Prepare  func(owner string, enabled bool, payload []byte) ([]byte, bool)
}

type codexHistoryKey struct{}

func WithCodexWebsocketHistory(ctx context.Context, history CodexWebsocketHistory) context.Context {
	return context.WithValue(ctx, codexHistoryKey{}, history)
}

func CodexHistoryFromContext(ctx context.Context) CodexWebsocketHistory {
	history, _ := ctx.Value(codexHistoryKey{}).(CodexWebsocketHistory)
	return history
}

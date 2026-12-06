package helps

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"

	"github.com/MoeForge/moego/ojson"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// CodexIdentityAlgorithm versions internal ownership keys, never wire IDs.
const CodexIdentityAlgorithm = "cliproxy-codex-identity-v1"

type codexIdentityError struct{ reason string }

func (e *codexIdentityError) Error() string                { return "codex identity convergence: " + e.reason }
func (*codexIdentityError) StatusCode() int                { return http.StatusBadRequest }
func (*codexIdentityError) IsRequestScoped() bool          { return true }
func (*codexIdentityError) IsRequestStop() bool            { return true }
func (*codexIdentityError) IsLocalRequestValidation() bool { return true }

// CodexIdentitySnapshot holds outbound values and original connection evidence.
// It never replaces internal session keys and is immutable after preparation.
type CodexIdentitySnapshot struct {
	subject               []string
	values                map[string]string
	mode                  config.CodexConvergenceMode
	source                string
	projectedBody         map[string]string
	originalClientSession string
	referenceProjection   bool
	websocket             bool
	referenceScope        string
	ownerBinding          string
	// Missing subjects skip projection while retaining final duplicate validation.
	validationOnly bool
}

type codexIdentityContextKey struct{}

// Mode retains the selected policy even when missing subject data skips only
// identity projection. Other request rules must not silently revert to off.
func (s *CodexIdentitySnapshot) Mode() config.CodexConvergenceMode {
	if s == nil {
		return config.CodexConvergenceOff
	}
	return s.mode
}

type codexIdentityHeadersKey struct{}
type codexIdentityOwnerKey struct{}

type codexIdentityOwnerState struct {
	auth                  *coreauth.Auth
	cfg                   *config.Config
	useSIWC               bool
	mode                  config.CodexConvergenceMode
	source, reason, owner string
	subject               []string
	historySubject        []string
}

// WithCodexIdentityOwner adds an authorization boundary to internal reasoning
// history. It never substitutes outbound identifiers for the original session.
func WithCodexIdentityOwner(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool) context.Context {
	if ctx != nil {
		if state, _ := ctx.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState); state != nil && state.auth == auth && state.cfg == cfg && state.useSIWC == useSIWC {
			return ctx
		}
	}
	mode, source := CodexIdentityPolicy(cfg, auth, useSIWC)
	if mode == config.CodexConvergenceOff {
		return ctx
	}
	subject, reason := codexIdentitySubject(auth)
	state := &codexIdentityOwnerState{auth: auth, cfg: cfg, useSIWC: useSIWC, mode: mode, source: source, reason: reason, subject: subject}
	state.historySubject = codexIdentityHistorySubject(auth, subject)
	if len(state.historySubject) > 0 {
		hash := codexIdentityDigest(state.historySubject, "reasoning-owner", "")
		state.owner = hex.EncodeToString(hash[:])
	}
	return context.WithValue(ctx, codexIdentityOwnerKey{}, state)
}

// A workspace-only subject cannot authorize history across credentials whose
// users are unknown. This refines internal ownership, never outbound identity.
func codexIdentityHistorySubject(auth *coreauth.Auth, subject []string) []string {
	if len(subject) == 2 && subject[0] == "account" {
		if auth == nil || strings.TrimSpace(auth.ID) == "" {
			return nil
		}
		return []string{subject[0], subject[1], "credential", strings.TrimSpace(auth.ID)}
	}
	return subject
}

// CodexIdentityOwnedSession keeps the original session boundary under its owner.
func CodexIdentityOwnedSession(ctx context.Context, session string) string {
	if ctx == nil || session == "" {
		return session
	}
	state, _ := ctx.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
	if state == nil {
		return session
	}
	if state.owner == "" {
		return ""
	}
	return "codex-owner:" + state.owner + ":" + session
}

var codexIdentityBodyFields = []struct{ key, kind string }{
	{"x-codex-installation-id", "installation"}, {"session_id", "session"},
	{"thread_id", "thread"}, {"x-codex-window-id", "window"},
	{"x-client-request-id", "request"}, {"conversation_id", "conversation"},
}
var codexIdentityTurnFields = []struct{ key, kind string }{
	{"installation_id", "installation"}, {"session_id", "session"},
	{"thread_id", "thread"}, {"window_id", "window"},
}
var codexIdentityHeaderFields = []struct{ key, kind string }{
	{"X-Codex-Installation-Id", "installation"}, {"Session-Id", "session"},
	{"Session_id", "session"}, {"Conversation_id", "conversation"},
	{"Thread-Id", "thread"}, {"X-Codex-Window-Id", "window"},
	{"X-Client-Request-Id", "request"}, {"X-Codex-Turn-Metadata", "turn"},
}

// CodexIdentityPolicy resolves the request's actual authentication branch first.
func CodexIdentityPolicy(cfg *config.Config, auth *coreauth.Auth, useSIWC bool) (config.CodexConvergenceMode, string) {
	return coreauth.CodexConvergencePolicy(cfg, auth, useSIWC)
}

func codexIdentitySubject(auth *coreauth.Auth) ([]string, string) {
	str := func(key string) string { v, _ := auth.Metadata[key].(string); return strings.TrimSpace(v) }
	account, user := coreauth.CodexMetadataSubject(auth)
	var access, id *codexauth.JWTClaims
	if raw := str("access_token"); raw != "" {
		access, _ = codexauth.ParseJWTToken(raw)
	}
	if raw := str("id_token"); raw != "" {
		id, _ = codexauth.ParseJWTToken(raw)
	}
	for _, claims := range []*codexauth.JWTClaims{access, id} {
		if claims == nil {
			continue
		}
		candidate := strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID)
		if candidate == "" {
			continue
		}
		if account == "" {
			account = candidate
		} else if account != candidate {
			return nil, "subject_conflict"
		}
	}
	reason := "account_user"
	for _, claims := range []*codexauth.JWTClaims{access, id} {
		if claims == nil || strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID) != account {
			continue
		}
		if candidate := strings.TrimSpace(claims.CodexAuthInfo.ChatgptUserID); candidate != "" {
			if user != "" && user != candidate {
				reason = "metadata_user_superseded"
			}
			user = candidate
			break
		}
	}
	if access != nil && id != nil && strings.TrimSpace(access.CodexAuthInfo.ChatgptUserID) != "" &&
		strings.TrimSpace(id.CodexAuthInfo.ChatgptUserID) != "" && strings.TrimSpace(access.CodexAuthInfo.ChatgptUserID) != strings.TrimSpace(id.CodexAuthInfo.ChatgptUserID) {
		reason = "id_user_superseded"
	}
	if account != "" {
		if user != "" {
			return []string{"account", account, "user", user}, reason
		}
		return []string{"account", account}, "account_only"
	}
	if id := strings.TrimSpace(auth.ID); id != "" {
		return []string{"credential", id}, "credential_only"
	}
	return nil, "missing_subject"
}

func codexIdentityDigest(subject []string, purpose, value string) [32]byte {
	h := sha256.New()
	var size [4]byte
	write := func(part string) {
		binary.BigEndian.PutUint32(size[:], uint32(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(part))
	}
	write(CodexIdentityAlgorithm)
	write(purpose)
	for _, part := range subject {
		write(part)
	}
	write(value)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (s *CodexIdentitySnapshot) mapID(raw string) string {
	return codexReferenceScopedID(s.referenceScope, raw)
}

func codexIdentityHeaderValues(headers http.Header, name string) []string {
	keys := make([]string, 0, 1)
	for key := range headers {
		if strings.EqualFold(key, name) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		out = append(out, headers[key]...)
	}
	return out
}
func codexIdentityHeaderValue(headers http.Header, name string) string {
	// Select the first spelling without copying values needed only by callers
	// that inspect every value. An empty first value still wins over later ones.
	var firstKey, value string
	found := false
	for key, values := range headers {
		if len(values) > 0 && strings.EqualFold(key, name) && (!found || key < firstKey) {
			firstKey, value, found = key, values[0], true
		}
	}
	return strings.TrimSpace(value)
}
func codexIdentitySetHeader(headers http.Header, name, value string) {
	for key := range headers {
		if strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
	headers.Set(name, value)
}

// PrepareCodexIdentity validates original identities, snapshots their mappings, and
// projects the outgoing doc before the caller's final payload rules.
func PrepareCodexIdentity(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool, headers http.Header, original []byte, doc *ojson.Doc) (*CodexIdentitySnapshot, error) {
	return prepareCodexIdentitySnapshot(ctx, cfg, auth, useSIWC, headers, original, doc, false)
}

// PrepareCodexWebsocketIdentity prepares independent handshake and frame
// projections under the same account scope. Cache projection stays separate.
func PrepareCodexWebsocketIdentity(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool, headers http.Header, original []byte, doc *ojson.Doc) (*CodexIdentitySnapshot, error) {
	return prepareCodexIdentitySnapshot(ctx, cfg, auth, useSIWC, headers, original, doc, true)
}

func prepareCodexIdentitySnapshot(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool, headers http.Header, original []byte, doc *ojson.Doc, websocket bool) (*CodexIdentitySnapshot, error) {
	mode, source := CodexIdentityPolicy(cfg, auth, useSIWC)
	if mode == config.CodexConvergenceOff {
		if strings.HasPrefix(source, "invalid_") {
			LogWithRequestID(ctx).WithField("identity_reason", source).Warn("codex identity convergence skipped")
		}
		return nil, nil
	}
	if errKeys := codexIdentityCheckOriginalJSONKeys(original, headers); errKeys != nil {
		return nil, errKeys
	}
	pinned := ""
	if cfg != nil {
		pinned = strings.TrimSpace(string(cfg.Codex.IdentityConvergence.InstallationID))
	}
	return prepareCodexReferenceIdentity(ctx, auth, headers, doc, mode, source, pinned, websocket)
}

// clientValue never promotes a body-only identifier into the header snapshot.
// Each carrier falls back to its own original value under the same account scope.
func (s *CodexIdentitySnapshot) clientValue(kind string, original ojson.Result) string {
	if value := s.values[kind]; value != "" || kind == "installation" {
		return value
	}
	return codexReferenceScopedID(s.referenceScope, strings.TrimSpace(original.String()))
}

func (s *CodexIdentitySnapshot) projectTurn(raw string) (string, bool, error) {
	if !ojson.Valid(raw) {
		return raw, false, nil
	}
	doc := ojson.NewDocString(strings.TrimSpace(raw))
	if err := codexIdentityNormalizeTurnDoc(doc, ojson.Parse(raw)); err != nil {
		return "", false, err
	}
	projected := false
	for _, field := range codexIdentityTurnFields {
		original := doc.Get(field.key)
		if !original.Exists() {
			continue
		}
		value := s.clientValue(field.kind, original)
		if value == "" {
			continue
		}
		if err := doc.Set(field.key, value); err != nil {
			return "", false, err
		}
		projected = true
	}
	return doc.String(), projected, nil
}

// WithCodexIdentity attaches a prepared snapshot without changing routing context values.
func WithCodexIdentity(ctx context.Context, snapshot *CodexIdentitySnapshot) context.Context {
	if snapshot == nil {
		return ctx
	}
	return context.WithValue(ctx, codexIdentityContextKey{}, snapshot)
}

// CodexIdentityFromContext returns the immutable attempt snapshot, if enabled.
func CodexIdentityFromContext(ctx context.Context) *CodexIdentitySnapshot {
	if ctx == nil {
		return nil
	}
	snapshot, _ := ctx.Value(codexIdentityContextKey{}).(*CodexIdentitySnapshot)
	return snapshot
}

// ApplyCodexIdentityHeaders is the final identity header adapter. Explicit operator
// headers retain precedence. Re-encoding retries restore the first prepared values.
func ApplyCodexIdentityHeaders(request *http.Request, auth *coreauth.Auth, original http.Header, model string, body []byte) {
	if request == nil {
		return
	}
	snapshot, _ := request.Context().Value(codexIdentityContextKey{}).(*CodexIdentitySnapshot)
	if snapshot == nil || snapshot.validationOnly {
		return
	}
	if request.Header == nil {
		request.Header = make(http.Header)
	}
	if saved, ok := request.Context().Value(codexIdentityHeadersKey{}).(http.Header); ok {
		for _, field := range codexIdentityHeaderFields {
			for key := range request.Header {
				if strings.EqualFold(key, field.key) {
					delete(request.Header, key)
				}
			}
			for key, values := range saved {
				if strings.EqualFold(key, field.key) {
					request.Header[key] = append([]string(nil), values...)
				}
			}
		}
		return
	}
	operator := (&http.Request{Header: make(http.Header)}).WithContext(request.Context())
	if auth != nil {
		util.ApplyCustomHeadersFromAttrs(operator, auth.Attributes, original)
	}
	overrides := registry.ModelOverrideHeaders(model)
	partialFields := make(map[string]bool)
	for _, field := range codexIdentityHeaderFields {
		old := codexIdentityHeaderValue(request.Header, field.key)
		add := codexIdentityHeaderValue(original, field.key) != "" && !(snapshot.websocket && field.kind == "turn")
		if old == "" && !add {
			continue
		}
		explicit := len(codexIdentityHeaderValues(operator.Header, field.key)) > 0
		for key := range overrides {
			explicit = explicit || strings.EqualFold(key, field.key)
		}
		if explicit {
			partialFields[field.kind] = true
			continue
		}
		mapped := snapshot.values[field.kind]
		if field.kind == "turn" {
			if old == "" {
				old = codexIdentityHeaderValue(original, field.key)
			}
			var err error
			mapped, _, err = snapshot.projectTurn(old)
			if err != nil {
				partialFields[field.kind] = true
				continue
			}
		} else if mapped == "" {
			continue
		}
		codexIdentitySetHeader(request.Header, field.key, mapped)
	}
	codexIdentityBodyPartialFields(snapshot, body, partialFields)
	logCodexIdentityPartial(request.Context(), snapshot, partialFields)
	saved := make(http.Header)
	for _, field := range codexIdentityHeaderFields {
		for key, values := range request.Header {
			if strings.EqualFold(key, field.key) {
				saved[key] = append([]string(nil), values...)
			}
		}
	}
	*request = *request.WithContext(context.WithValue(request.Context(), codexIdentityHeadersKey{}, saved))
}

// ObserveCodexIdentityFinal reports explicit payload overrides for frames without
// request-level headers. It never rewrites the finalized business payload.
func ObserveCodexIdentityFinal(ctx context.Context, snapshot *CodexIdentitySnapshot, body []byte) {
	if snapshot == nil || snapshot.validationOnly {
		return
	}
	fields := make(map[string]bool)
	codexIdentityBodyPartialFields(snapshot, body, fields)
	logCodexIdentityPartial(ctx, snapshot, fields)
}

func codexIdentityBodyPartialFields(snapshot *CodexIdentitySnapshot, body []byte, partialFields map[string]bool) {
	for key, expected := range snapshot.projectedBody {
		value := ojson.GetBytesNoCopy(body, "client_metadata."+key)
		if key == "x-codex-turn-metadata" && value.Type == ojson.String && ojson.Valid(value.String()) {
			for _, field := range codexIdentityTurnFields {
				before := ojson.Get(expected, field.key)
				if before.Type == ojson.String && before.String() != "" && ojson.Get(value.String(), field.key).String() != before.String() {
					partialFields[field.kind] = true
				}
			}
		} else if value.Type != ojson.String || value.String() != expected {
			partialFields[key] = true
		}
	}
}

func logCodexIdentityPartial(ctx context.Context, snapshot *CodexIdentitySnapshot, partialFields map[string]bool) {
	if len(partialFields) > 0 {
		fields := make([]string, 0, len(partialFields))
		for field := range partialFields {
			fields = append(fields, field)
		}
		sort.Strings(fields)
		LogWithRequestID(ctx).WithField("identity_mode", snapshot.mode).WithField("identity_reason", "explicit_override_or_filter").WithField("identity_fields", fields).Debug("codex identity partially applied")
	}
}

// Binding identifies the policy and subject without exposing account information.
func (s *CodexIdentitySnapshot) Binding() string {
	if s == nil || s.validationOnly {
		return ""
	}
	parts := s.subject
	if s.referenceProjection {
		parts = append(append([]string(nil), parts...), "trusted-owner", s.ownerBinding, "installation", s.values["installation"])
	}
	hash := codexIdentityDigest(parts, "connection", string(s.mode))
	return hex.EncodeToString(hash[:])
}

// MatchesLiveCodexIdentity checks a bound credential at a logical-turn boundary.
// The connection retains its configuration snapshot; credential overrides and
// trusted subjects are read from the current credential when a lookup is present.
func MatchesLiveCodexIdentity(ctx context.Context, cfg *config.Config, captured *coreauth.Auth, headers http.Header, snapshot *CodexIdentitySnapshot) bool {
	capturedMode, _ := CodexIdentityPolicy(cfg, captured, coreauth.IsCodexUseSIWCForRequest(ctx, captured, headers))
	if snapshot != nil {
		capturedMode = snapshot.mode
	}
	if snapshot != nil && snapshot.validationOnly {
		snapshot = nil
	}
	if captured == nil {
		return snapshot == nil
	}
	current, found, available := coreauth.WebsocketAuthSnapshot(ctx, captured.ID)
	if !available {
		return true
	}
	if !found || current == nil || current.Disabled || current.Status == coreauth.StatusDisabled {
		return false
	}
	useSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, current, headers)
	mode, _ := CodexIdentityPolicy(cfg, current, useSIWC)
	identityConfig := config.CodexIdentityConvergenceConfig{}
	if cfg != nil {
		identityConfig = cfg.Codex.IdentityConvergence
	}
	if live, ok := coreauth.WebsocketConvergencePolicy(ctx, current, useSIWC); ok {
		mode = live.Mode
		identityConfig = live.Identity
		if mode != config.CodexConvergenceOff {
			var capturedDefaults config.CodexHeaderDefaults
			if cfg != nil {
				capturedDefaults = cfg.CodexHeaderDefaults
			}
			if live.HeaderDefaults != capturedDefaults {
				return false
			}
		}
	}
	if capturedMode != mode {
		return false
	}
	if mode == config.CodexConvergenceOff {
		return snapshot == nil
	}
	if snapshot == nil {
		capturedSubject, _ := codexReferenceDeviceSubject(captured)
		currentSubject, _ := codexReferenceDeviceSubject(current)
		return capturedMode == mode && len(capturedSubject) == 0 && len(currentSubject) == 0
	}
	subject, _ := codexReferenceDeviceSubject(current)
	if len(subject) == 0 {
		return false
	}
	probe := &CodexIdentitySnapshot{subject: subject, mode: mode}
	{
		probe.referenceProjection = true
		probe.ownerBinding = codexReferenceOwnerBinding(current)
		probe.values = map[string]string{"installation": codexReferenceStableUUID("clirelay:codex-install-id:v1:" + codexReferenceSubjectID(subject))}
		if strings.TrimSpace(string(identityConfig.InstallationID)) != "" {
			probe.values["installation"] = strings.TrimSpace(string(identityConfig.InstallationID))
		}
	}
	return probe.Binding() == snapshot.Binding()
}

// ConnectionBinding includes the identity fields actually sent in the handshake.
// Per-turn IDs and the window counter are not connection ownership keys.
func (s *CodexIdentitySnapshot) ConnectionBinding(headers http.Header) string {
	if s == nil || s.validationOnly {
		return ""
	}
	parts := append([]string(nil), s.subject...)
	if s.referenceProjection {
		parts = append(parts, "trusted-owner", s.ownerBinding, "installation", s.values["installation"])
		// This value comes from the original handshake headers. Frame identities
		// vary per message and never participate in connection ownership.
		parts = append(parts, "projected-thread", s.values["thread"])
	}
	// Internal continuity always retains the original client session.
	parts = append(parts, "original-client-session", s.originalClientSession, "rule-version", CodexIdentityRuleVersion)
	for _, name := range []string{"X-Codex-Installation-Id", "Session-Id", "Session_id", "Conversation_id", "Thread-Id"} {
		parts = append(parts, name, codexIdentityHeaderValue(headers, name))
	}
	// Product headers are handshake facts. A source/config update must not
	// silently send new frames under a different candidate handshake profile.
	for _, name := range []string{"Version", "Originator", "OpenAI-Beta", "X-Codex-Beta-Features", "User-Agent"} {
		parts = append(parts, name, codexIdentityHeaderValue(headers, name))
	}
	hash := codexIdentityDigest(parts, "handshake", string(s.mode))
	return hex.EncodeToString(hash[:])
}

// CheckCodexIdentityFinal rejects duplicate JSON keys after the single final
// serialization. It is read-only, including for raw user payload overrides and
// enabled requests whose missing subject prevented identity projection.
func CheckCodexIdentityFinal(snapshot *CodexIdentitySnapshot, body []byte) error {
	if snapshot == nil {
		return nil
	}
	return codexIdentityCheckJSONKeys(body)
}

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
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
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

type codexIdentityOwnerKey struct{}

type codexIdentityOwnerState struct {
	inputs         codexIdentitySubjectInputs
	reason, owner  string
	subject        []string
	historySubject []string
}

// WithCodexIdentityOwner adds an authorization boundary to internal reasoning
// history. It never substitutes outbound identifiers for the original session.
func WithCodexIdentityOwner(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool) context.Context {
	var previous *codexIdentityOwnerState
	if ctx != nil {
		previous, _ = ctx.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
	}
	mode, _ := CodexIdentityPolicy(cfg, auth, useSIWC)
	if mode == config.CodexConvergenceOff {
		if previous != nil {
			return context.WithValue(ctx, codexIdentityOwnerKey{}, (*codexIdentityOwnerState)(nil))
		}
		return ctx
	}
	inputs := codexIdentityInputs(auth)
	if previous != nil && previous.inputs == inputs {
		return ctx
	}
	subject, reason := inputs.resolve()
	state := &codexIdentityOwnerState{inputs: inputs, reason: reason, subject: subject}
	state.historySubject = codexIdentityHistorySubject(inputs.credentialID, subject)
	if len(state.historySubject) > 0 {
		hash := codexIdentityDigest(state.historySubject, "reasoning-owner", "")
		state.owner = hex.EncodeToString(hash[:])
	}
	return context.WithValue(ctx, codexIdentityOwnerKey{}, state)
}

// A workspace-only subject cannot authorize history across credentials whose
// users are unknown. This refines internal ownership, never outbound identity.
func codexIdentityHistorySubject(credentialID string, subject []string) []string {
	if len(subject) == 2 && subject[0] == "account" {
		if credentialID == "" {
			return nil
		}
		return []string{subject[0], subject[1], "credential", credentialID}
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
var codexIdentityTurnFields = [...]struct{ key, kind string }{
	{"installation_id", "installation"}, {"session_id", "session"},
	{"thread_id", "thread"}, {"window_id", "window"},
}

// CodexIdentityPolicy resolves the request's actual authentication branch first.
func CodexIdentityPolicy(cfg *config.Config, auth *coreauth.Auth, useSIWC bool) (config.CodexConvergenceMode, string) {
	return coreauth.CodexConvergencePolicy(cfg, auth, useSIWC)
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
	return s.projectTurnValue(raw, ojson.Parse(raw))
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

// ObserveCodexIdentityFinal reports explicit payload overrides for frames without
// request-level headers. It never rewrites the finalized business payload.
func ObserveCodexIdentityFinal(ctx context.Context, snapshot *CodexIdentitySnapshot, body []byte) {
	if snapshot == nil || snapshot.validationOnly || !log.IsLevelEnabled(log.DebugLevel) {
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
	var local [12]string
	parts := s.subject
	if s.referenceProjection {
		parts = append(local[:0], s.subject...)
		parts = append(parts, "trusted-owner", s.ownerBinding, "installation", s.values["installation"])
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
		probe.ownerBinding = codexReferenceOwnerBinding(ctx, current)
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
	// Current subjects and header pairs fit locally; append still grows for
	// a longer future subject without mutating the immutable source slice.
	var local [40]string
	parts := append(local[:0], s.subject...)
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

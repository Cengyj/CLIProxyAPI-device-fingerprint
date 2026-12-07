package helps

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
	"golang.org/x/net/http/httpguts"
)

// CodexIdentityRuleVersion identifies the wire contract, independently of config aliases.
const CodexIdentityRuleVersion = "cliproxy-codex-device-v2"

const codexReferenceIdentityAlgorithm = "account-scoped-client-identifiers-v1"

func codexReferenceOwnerBinding(ctx context.Context, auth *coreauth.Auth) string {
	inputs := codexIdentityInputs(auth)
	subject, reason := inputs.resolvePrepared(ctx)
	if len(subject) > 0 {
		reason = ""
	} else {
		// An unresolved owner cannot authorize continuity across grant changes.
		// Bind the captured credential version internally without changing the
		// reference wire seed. The grant fingerprint excludes the ID token,
		// whose claims can independently introduce or change an owner conflict.
		subject = []string{"unresolved-owner", inputs.credentialID, coreauth.AuthGrantFingerprint(auth), inputs.idToken}
	}
	sum := codexIdentityDigest(subject, "trusted-owner", reason)
	return hex.EncodeToString(sum[:])
}

// Keep the wire subject separate from internal authorization and history keys.
// The reference's account/user metadata is the input to its subject resolver;
// token contents, client_id and scheduling properties are not part of this seed.
func codexReferenceDeviceSubject(auth *coreauth.Auth) ([]string, string) {
	if auth == nil {
		return nil, "missing_subject"
	}
	account, user := coreauth.CodexMetadataSubject(auth)
	if account != "" && user != "" {
		if codexIdentitySubjectHasSeparator(account, user) {
			return []string{codexEncodedSubjectDomain, "codex", "account_user_id", account, user}, "account_user_encoded"
		}
		return []string{"codex", "account_user_id", account + "\x1f" + user}, "account_user"
	}
	if account != "" {
		if codexIdentitySubjectHasSeparator(account) {
			return []string{codexEncodedSubjectDomain, "codex", "account_id", account}, "account_only_encoded"
		}
		return []string{"codex", "account_id", account}, "account_only"
	}
	// An email alone must not merge unrelated credentials in this application.
	// Auth.ID is an explicit credential-level fallback, never an account claim.
	if id := strings.TrimSpace(auth.ID); id != "" {
		if codexIdentitySubjectHasSeparator(id) {
			return []string{codexEncodedSubjectDomain, "codex", "auth_id", id}, "credential_only_encoded"
		}
		return []string{"codex", "auth_id", id}, "credential_only"
	}
	return nil, "missing_subject"
}

const codexEncodedSubjectDomain = "cliproxy:codex-auth-subject:v2"

func codexReferenceSubjectID(subject []string) string {
	if len(subject) > 0 && subject[0] == codexEncodedSubjectDomain {
		// Only inputs containing the reference delimiter use this namespace.
		// Lengths count UTF-8 bytes, and the field count and kind preserve all
		// boundaries without changing normal account-derived device identities.
		hash := sha256.New()
		_, _ = hash.Write([]byte(codexEncodedSubjectDomain + "\x00"))
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(subject)-1))
		_, _ = hash.Write(size[:])
		for _, part := range subject[1:] {
			binary.BigEndian.PutUint64(size[:], uint64(len(part)))
			_, _ = hash.Write(size[:])
			_, _ = hash.Write([]byte(part))
		}
		return "authsub_v2_" + hex.EncodeToString(hash.Sum(nil)[:16])
	}
	sum := sha256.Sum256([]byte(strings.Join(subject, "\x1f")))
	return "authsub_" + hex.EncodeToString(sum[:8])
}

func codexReferenceStableUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	id := uuid.UUID(sum[:16])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id.String()
}

// Hash the trimmed source spelling, not the normalized UUID. This detail is
// observable for uppercase, brace and URN spellings in the reference algorithm.
func codexReferenceScopedID(scope, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || scope == "" {
		return raw
	}
	value, suffix := raw, ""
	if split := strings.LastIndexByte(raw, ':'); split > 0 && split < len(raw)-1 {
		digits := true
		for _, ch := range raw[split+1:] {
			if ch < '0' || ch > '9' {
				digits = false
				break
			}
		}
		if digits {
			value, suffix = raw[:split], raw[split:]
		}
	}
	if original, err := uuid.Parse(value); err == nil {
		sum := sha256.Sum256([]byte(scope + "\x00" + value))
		id := uuid.UUID(sum[:16])
		if original.Version() == 7 {
			copy(id[:6], original[:6])
		}
		id[6] = id[6]&0x0f | original[6]&0xf0
		id[8] = id[8]&0x3f | original[8]&0xc0
		return id.String() + suffix
	}
	// JSON strings may contain control bytes that cannot travel in the cache
	// aliases or identity headers. Keep their complete account-scoped seed,
	// but use an ASCII representation consistently in every projected carrier.
	// Ordinary opaque values, Unicode and horizontal tabs retain their mapping.
	if !httpguts.ValidHeaderFieldValue(raw) {
		sum := sha256.Sum256([]byte("cliproxy:codex-opaque-id:v1\x00" + scope + "\x00" + raw))
		return "codex-opaque-" + hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256([]byte(scope + "\x00" + raw))
	return raw + "-" + hex.EncodeToString(sum[:8])
}

func prepareCodexReferenceIdentity(ctx context.Context, auth *coreauth.Auth, headers http.Header, doc *ojson.Doc, mode config.CodexConvergenceMode, source, pinned string, websocket bool) (*CodexIdentitySnapshot, error) {
	subject, reason := codexReferenceDeviceSubject(auth)
	if len(subject) == 0 {
		LogWithRequestID(ctx).WithField("identity_reason", reason).Warn("codex identity convergence skipped")
		return &CodexIdentitySnapshot{mode: mode, source: source, validationOnly: true}, nil
	}
	account := codexReferenceSubjectID(subject)
	snapshot := &CodexIdentitySnapshot{
		subject: subject, mode: mode, source: source,
		values:              make(map[string]string),
		referenceProjection: true, websocket: websocket, referenceScope: "account:" + account + ":" + account,
		ownerBinding: codexReferenceOwnerBinding(ctx, auth),
	}
	snapshot.values["installation"] = codexReferenceStableUUID("clirelay:codex-install-id:v1:" + account)
	if pinned != "" {
		snapshot.values["installation"] = pinned
	}
	snapshot.originalClientSession = codexIdentityHeaderValue(headers, "Session-Id")
	if snapshot.originalClientSession == "" {
		snapshot.originalClientSession = codexIdentityHeaderValue(headers, "Session_id")
	}
	snapshot.originalClientSession = codexIdentityConnectionSession(snapshot.originalClientSession)
	turn := codexIdentityHeaderValue(headers, "X-Codex-Turn-Metadata")
	if !ojson.Valid(turn) {
		turn = ""
	}
	input := func(metadataKey string, names ...string) string {
		for _, name := range names {
			if value := codexIdentityHeaderValue(headers, name); value != "" {
				return value
			}
		}
		if turn != "" && metadataKey != "" {
			return strings.TrimSpace(ojson.Get(turn, metadataKey).String())
		}
		return ""
	}
	snapshot.values["session"] = codexReferenceScopedID(snapshot.referenceScope, input("session_id", "Session-Id", "Session_id"))
	snapshot.values["conversation"] = snapshot.values["session"]
	snapshot.values["thread"] = codexReferenceScopedID(snapshot.referenceScope, input("thread_id", "Thread-Id"))
	snapshot.values["window"] = codexReferenceScopedID(snapshot.referenceScope, input("window_id", "X-Codex-Window-Id"))
	snapshot.values["request"] = codexReferenceScopedID(snapshot.referenceScope, input("", "X-Client-Request-Id"))
	if doc == nil {
		return snapshot, nil
	}
	if err := snapshot.projectClientMetadata(doc); err != nil {
		return nil, err
	}
	if log.IsLevelEnabled(log.DebugLevel) {
		LogWithRequestID(ctx).WithFields(log.Fields{
			"identity_mode": snapshot.mode, "identity_source": source,
			"identity_algorithm":    codexReferenceIdentityAlgorithm,
			"identity_rule_version": CodexIdentityRuleVersion, "identity_subject_kind": reason,
		}).Debug("codex identity prepared")
	}
	return snapshot, nil
}

// ScopeExplicitCacheID mirrors the reference Responses cache transform without
// altering the client's original cache key or any internal history lookup key.
func (s *CodexIdentitySnapshot) ScopeExplicitCacheID(raw string) string {
	if s == nil || !s.referenceProjection {
		return raw
	}
	return codexReferenceScopedID(s.referenceScope, raw)
}

// UsesReferenceProjection identifies the shared enabled request adapter.
func (s *CodexIdentitySnapshot) UsesReferenceProjection() bool {
	return s != nil && s.referenceProjection
}

// WebsocketSourceBinding binds the original connection identity independently
// of a business frame's cache key. Cache changes do not perform a new handshake.
func (s *CodexIdentitySnapshot) WebsocketSourceBinding(caller string) string {
	if !s.UsesReferenceProjection() {
		return ""
	}
	parts := []string{s.Binding(), caller, s.values["session"], s.values["thread"], s.originalClientSession, CodexIdentityRuleVersion}
	hash := codexIdentityDigest(parts, "websocket-source", string(s.mode))
	return hex.EncodeToString(hash[:])
}

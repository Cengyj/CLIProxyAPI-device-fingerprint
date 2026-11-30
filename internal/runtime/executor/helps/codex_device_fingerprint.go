package helps

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

const (
	codexDeviceSeedPrefix   = "cli-proxy-api:codex:device-fingerprint:v2:"
	codexDeviceCacheLimit   = 512
	codexDeviceInstallation = "x-codex-installation-id"
	codexDeviceTurnMetadata = "x-codex-turn-metadata"
)

// CodexDevicePolicy is an immutable snapshot for one attempt or physical socket.
// Its zero value disables all device processing, including parsing and logging.
type CodexDevicePolicy struct {
	Enabled       bool
	ID            string
	InjectMissing bool
	SIWC          bool
	// credentialSubject binds active sockets independently of administrator-chosen IDs.
	credentialSubject [32]byte
}

type codexDeviceAccount struct {
	account string
	user    string
	plan    string
}

func (i codexDeviceAccount) clone() codexDeviceAccount {
	return codexDeviceAccount{account: strings.Clone(i.account), user: strings.Clone(i.user), plan: strings.Clone(i.plan)}
}

type codexDeviceCacheKey struct {
	id                string
	registrationEpoch uint64
}

type codexDeviceCacheEntry struct {
	key               codexDeviceCacheKey
	identity          codexDeviceAccount
	credentialVersion uint64
	generation        uint64
}

// One bit for each possible 16-bit eviction hash. Allocated on first eviction.
type codexDeviceEvictions [1024]uint64

// CodexDeviceResolver retains at most 512 recent auth identities in one executor.
// It owns no goroutine, stores no tokens, and is discarded with the executor.
// Eviction or a restart can lose missing-field recovery; explicit IDs avoid it.
type CodexDeviceResolver struct {
	mu       sync.Mutex
	entries  map[codexDeviceCacheKey]*list.Element
	recent   list.List
	warnings uint32
	// An evicted ordering fence must not be reconstructed by a late snapshot.
	// This fixed-size history has no false negatives; collisions only disable
	// cross-version recovery, which follows the documented cold-start fallback.
	evicted *codexDeviceEvictions
}

const (
	codexDeviceWarnMode uint32 = 1 << iota
	codexDeviceWarnOverride
	codexDeviceWarnSIWC
	codexDeviceWarnTeamUser
	codexDeviceWarnFallback
	codexDeviceWarnJWT
)

func (r *CodexDeviceResolver) warn(kind uint32, reason string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	seen := r.warnings&kind != 0
	r.warnings |= kind
	r.mu.Unlock()
	if !seen {
		log.WithField("reason", reason).Warn("codex device fingerprint: identity fallback (further warnings of this kind suppressed for this executor)")
	}
}

func codexDeviceOAuth(auth *cliproxyauth.Auth) bool {
	return auth != nil && (auth.Provider == "" || strings.EqualFold(strings.TrimSpace(auth.Provider), "codex")) &&
		auth.AuthKind() != cliproxyauth.AuthKindAPIKey && strings.TrimSpace(auth.Attributes["api_key"]) == ""
}

// Resolve uses the selected credential and route to build the policy for a new attempt.
func (r *CodexDeviceResolver) Resolve(cfg *config.Config, auth *cliproxyauth.Auth, useSIWC bool, targetURL string) CodexDevicePolicy {
	if !codexDeviceOAuth(auth) {
		return CodexDevicePolicy{}
	}
	mode := codexDeviceAuthString(auth, "codex_device_fingerprint")
	if mode == "" && cfg != nil {
		mode = cfg.Codex.DeviceFingerprintMode
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "device":
	case "", "off":
		return CodexDevicePolicy{}
	default:
		r.warn(codexDeviceWarnMode, "unknown-mode")
		return CodexDevicePolicy{}
	}
	inject := cfg != nil && cfg.Codex.DeviceFingerprintInjectMissing != nil && *cfg.Codex.DeviceFingerprintInjectMissing
	return r.resolveEnabled(auth, useSIWC, targetURL, inject)
}

// A live duplex keeps its handshake policy, but must still resolve the current
// credential's identity and check its route before sending on that connection.
func (r *CodexDeviceResolver) resolveEnabled(auth *cliproxyauth.Auth, useSIWC bool, targetURL string, inject bool) CodexDevicePolicy {
	if !codexDeviceResponsesURL(targetURL) {
		return CodexDevicePolicy{}
	}
	_, accountPresent := auth.Metadata["account_id"]
	_, tokenPresent := auth.Metadata["id_token"]
	idToken := codexDeviceMetadataString(auth, "id_token")
	if !tokenPresent {
		idToken = strings.TrimSpace(auth.Attributes["id_token"])
	}
	_, memberPresent := auth.Metadata["chatgpt_user_id"]
	memberCleared := memberPresent && codexDeviceMetadataString(auth, "chatgpt_user_id") == ""
	identity := r.accountIdentity(auth, idToken, memberCleared)
	bearer := codexDeviceMetadataString(auth, "access_token")
	var siwc map[string]any
	if useSIWC {
		siwc, _ = auth.Metadata["siwc"].(map[string]any)
	}
	siwcBearer := codexauth.SIWCAccessToken(siwc)
	if siwcBearer != "" {
		// The outer bearer still guards cached member hints. Only the
		// selected nested tokens contribute to the socket subject.
		idToken = ""
	}
	subjects, hasSubject := codexSocketTokenSubjects(bearer, idToken)
	// Registration and version tracking use the exact record ID. Trimming here
	// would let distinct records borrow each other's cached member hints.
	key := codexDeviceCacheKey{id: auth.ID, registrationEpoch: auth.RegistrationEpoch}
	identity = r.remember(key, auth.CredentialVersion, auth.Generation, identity, subjects[0], accountPresent && tokenPresent && identity.account == "", memberCleared)
	policy := CodexDevicePolicy{Enabled: true, SIWC: useSIWC, InjectMissing: inject && !useSIWC}
	if siwcBearer != "" {
		siwcIDToken, _ := siwc["id_token"].(string)
		policy.credentialSubject = codexSIWCSocketSubject(siwcBearer, siwcIDToken)
	} else {
		policy.credentialSubject = identity.subject(bearer, subjects, hasSubject)
	}
	if raw, _ := siwc["device_id"].(string); strings.TrimSpace(raw) != "" {
		if id, valid := codexDeviceValidUUID(raw); valid {
			policy.ID = id
			return policy
		}
		r.warn(codexDeviceWarnSIWC, "invalid-siwc-device")
	}
	for _, raw := range []string{auth.Attributes["codex_installation_id"], codexDeviceMetadataString(auth, "codex_installation_id")} {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if id, valid := codexDeviceValidUUID(raw); valid {
			policy.ID = id
			return policy
		}
		r.warn(codexDeviceWarnOverride, "invalid-explicit-device")
	}
	if identity.account != "" {
		switch strings.ToLower(strings.TrimSpace(identity.plan)) {
		case "team", "business", "enterprise", "edu",
			"self_serve_business_prolite", "self_serve_business_usage_based",
			"free_workspace", "enterprise_cbp_usage_based", "enterprise_cbp_automation",
			"education":
			// Multi-seat workspace plans use account+member so each member gets its own
			// stable installation ID across records with the same complete identity.
			if identity.user != "" {
				policy.ID = codexDeviceUUID("account-user\x00" + identity.account + "\x00" + identity.user)
				return policy
			}
			r.warn(codexDeviceWarnTeamUser, "team-member-missing")
		default:
			policy.ID = codexDeviceUUID("account\x00" + identity.account)
			return policy
		}
	}
	if authID := strings.TrimSpace(auth.ID); authID != "" {
		r.warn(codexDeviceWarnFallback, "auth-id-fallback")
		policy.ID = codexDeviceUUID("auth-id\x00" + authID)
		return policy
	}
	return CodexDevicePolicy{}
}

// Bind only the selected SIWC credentials. A bearer that names its issuer,
// subject, workspace and member owns the socket identity. A consistent optional
// ID token must not change that identity by being omitted on a normal renewal.
func codexSIWCSocketSubject(bearer, idToken string) [32]byte {
	subjects, hasSubject := codexSocketTokenSubjects(bearer, idToken)
	// With no identifiable member, only the same bearer can reuse the socket.
	// Still include any known workspace so two workspace selections stay apart.
	return codexSocketSubjectDigest(subjects, bearer, !hasSubject)
}

func codexSocketTokenSubjects(bearer, idToken string) ([2]codexauth.JWTSubject, bool) {
	var access, id codexauth.JWTSubject
	var hasAccessSubject, hasIDSubject bool
	if strings.Contains(bearer, ".") {
		access, hasAccessSubject = codexauth.ParseJWTSubject(bearer)
	}
	if strings.Contains(idToken, ".") {
		id, hasIDSubject = codexauth.ParseJWTSubject(strings.TrimSpace(idToken))
	}
	complete := access.Issuer != "" && access.Subject != "" && access.Account != "" && access.User != ""
	consistent := (id.Issuer == "" || id.Issuer == access.Issuer) &&
		(id.Subject == "" || id.Subject == access.Subject) &&
		(id.Account == "" || id.Account == access.Account) &&
		(id.User == "" || id.User == access.User)
	if complete && consistent {
		id = codexauth.JWTSubject{}
	}
	// Incomplete or conflicting claims retain both tokens' identity dimensions.
	return [2]codexauth.JWTSubject{access, id}, hasAccessSubject || hasIDSubject
}

// accountIdentity reads only explicit metadata and token claims, never parser defaults.
func (r *CodexDeviceResolver) accountIdentity(auth *cliproxyauth.Auth, idToken string, memberCleared bool) codexDeviceAccount {
	// Match the executor's selected OAuth account header when metadata has it.
	// Explicit device overrides and mode use the separate Attributes-first rule.
	account := codexDeviceMetadataString(auth, "account_id")
	if _, present := auth.Metadata["account_id"]; !present {
		account = strings.TrimSpace(auth.Attributes["account_id"])
	}
	// Member hints are credential-owned too. A direct SDK update may leave
	// auxiliary attributes behind until the next persistence boundary.
	user := codexDeviceMetadataString(auth, "chatgpt_user_id")
	if _, present := auth.Metadata["chatgpt_user_id"]; !present {
		user = strings.TrimSpace(auth.Attributes["chatgpt_user_id"])
	}
	identity := codexDeviceAccount{account: account, user: user, plan: codexDevicePlanType(auth)}
	if identity.plan == "" {
		identity.plan = codexDeviceAuthString(auth, "chatgpt_plan_type")
	}
	// Full claims are a fallback for missing public installation inputs.
	// The independently selected socket subject still reads its identity claims.
	if idToken != "" && (identity.account == "" || identity.plan == "" || identity.user == "" && !memberCleared) {
		claims, errParse := codexauth.ParseJWTToken(idToken)
		if errParse != nil {
			r.warn(codexDeviceWarnJWT, "unreadable-id-token")
		} else if claims != nil {
			claimAccount := strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID)
			if identity.account == "" {
				identity.account = claimAccount
			}
			// A token from an old account must never contribute its member or plan.
			if claimAccount == "" || claimAccount == identity.account {
				if identity.user == "" && !memberCleared {
					identity.user = strings.TrimSpace(claims.CodexAuthInfo.ChatgptUserID)
				}
				// GetPlanType supplies a default; only explicit claims identify a plan.
				if identity.plan == "" {
					identity.plan = strings.TrimSpace(claims.CodexAuthInfo.ChatgptPlanType)
				}
			}
		}
	}
	return identity
}

// subject deliberately excludes the public installation ID: two administrators
// may choose one UUID, but a physical authenticated socket still has one subject.
func (i codexDeviceAccount) subject(bearer string, tokens [2]codexauth.JWTSubject, hasSubject bool) [32]byte {
	member := i.user
	if member == "" {
		for _, token := range tokens {
			if token.User != "" && (token.Account == "" || token.Account == i.account) {
				member = token.User
				break
			}
		}
	}
	// Resolved account/member metadata and matching claims describe the same
	// dimensions. Canonicalize duplicates so sparse metadata recovery does not
	// depend on which token originally supplied them.
	for index := range tokens {
		if tokens[index].Account == i.account {
			tokens[index].Account = ""
		}
		if tokens[index].User == member {
			tokens[index].User = ""
		}
	}
	// Legacy OAuth metadata can identify an account without parseable tokens.
	// Keep its renewal contract, but an entirely unknown subject cannot borrow
	// the record ID to keep a different bearer on an authenticated socket.
	return codexSocketSubjectDigest(tokens, bearer, i.account == "" && i.user == "" && !hasSubject, i.account, member)
}

// This private socket digest is never persisted. The field count separates
// SIWC from the outer account/member tuple, including when both are empty.
func codexSocketSubjectDigest(tokens [2]codexauth.JWTSubject, bearer string, bindBearer bool, outer ...string) [32]byte {
	var scratch [256]byte
	encoded := append(scratch[:0], byte(len(outer)))
	for _, field := range outer {
		encoded = appendCodexSubjectField(encoded, field)
	}
	for _, token := range tokens {
		for _, field := range [...]string{token.Issuer, token.Subject, token.Account, token.User} {
			encoded = appendCodexSubjectField(encoded, field)
		}
	}
	if bindBearer {
		digest := sha256.Sum256([]byte(bearer))
		encoded = append(encoded, digest[:]...)
	}
	return sha256.Sum256(encoded)
}

func appendCodexSubjectField(dst []byte, field string) []byte {
	// Direct SDK metadata may contain malformed UTF-8. Preserve the JSON
	// encoder's equivalence with replacement runes in either Go JSON mode.
	// The marker cannot occur in valid UTF-8 fields on the ordinary path.
	if strings.ContainsRune(field, utf8.RuneError) {
		quoted, _ := json.Marshal(field)
		field = "\xff" + string(quoted)
	}
	dst = binary.AppendUvarint(dst, uint64(len(field)))
	return append(dst, field...)
}

// codexDevicePlanType ignores only a documented default, preserving explicit free.
func codexDevicePlanType(auth *cliproxyauth.Auth) string {
	// A cleared canonical plan is persisted as a fallback plus an empty claim
	// alias. It blocks an older retained ID token or cache from reviving a plan.
	if raw, present := auth.Metadata["chatgpt_plan_type"]; present {
		claimPlan, _ := raw.(string)
		defaulted, _ := auth.Metadata["plan_type_defaulted"].(bool)
		if strings.TrimSpace(claimPlan) == "" && defaulted && codexDeviceMetadataString(auth, "plan_type") == codexauth.DefaultPlanType {
			return codexauth.DefaultPlanType
		}
	}
	if plan := strings.TrimSpace(auth.Attributes["plan_type"]); plan != "" {
		defaulted := strings.EqualFold(strings.TrimSpace(auth.Attributes["plan_type_defaulted"]), "true")
		if !defaulted || !strings.EqualFold(plan, codexauth.DefaultPlanType) {
			return plan
		}
	}
	plan := codexDeviceMetadataString(auth, "plan_type")
	defaulted, _ := auth.Metadata["plan_type_defaulted"].(bool)
	if defaulted && strings.EqualFold(plan, codexauth.DefaultPlanType) {
		return ""
	}
	return plan
}

func codexDeviceAuthString(auth *cliproxyauth.Auth, key string) string {
	if value := strings.TrimSpace(auth.Attributes[key]); value != "" {
		return value
	}
	return codexDeviceMetadataString(auth, key)
}

func codexDeviceMetadataString(auth *cliproxyauth.Auth, key string) string {
	value, _ := auth.Metadata[key].(string)
	return strings.TrimSpace(value)
}

func (r *CodexDeviceResolver) remember(key codexDeviceCacheKey, version, generation uint64, identity codexDeviceAccount, bearer codexauth.JWTSubject, clearedAccount, clearedMember bool) codexDeviceAccount {
	if r == nil || key.id == "" {
		return identity
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[codexDeviceCacheKey]*list.Element)
	}
	if element := r.entries[key]; element != nil {
		entry := element.Value.(*codexDeviceCacheEntry)
		// Direct SDK/file snapshots have no runtime ordering. Versioned Manager
		// snapshots must neither borrow newer hints nor displace their fence.
		ordered := version != 0 || generation != 0
		older := version < entry.credentialVersion || version == entry.credentialVersion && generation < entry.generation
		if ordered && older {
			return identity
		}
		if !ordered {
			version, generation = entry.credentialVersion, entry.generation
		}
		different := version != entry.credentialVersion || generation != entry.generation
		cached := entry.identity
		// The access token cannot supply the public ID, but positive evidence
		// of an account or member switch disqualifies the old recovery hints.
		bearerConflict := bearer.Account != "" && cached.account != "" && bearer.Account != cached.account ||
			bearer.User != "" && cached.user != "" && bearer.User != cached.user
		if clearedAccount || bearerConflict || different && r.wasEvicted(key) {
			cachedIdentity := identity
			if clearedAccount {
				cachedIdentity = codexDeviceAccount{}
			}
			r.storeIdentityLocked(element, key, version, generation, cachedIdentity)
			return identity
		}
		if identity.account == "" || identity.account == cached.account {
			// When the account is absent but a new member is present, we
			// cannot safely attach that member to the cached workspace.
			if identity.account == "" && identity.user != "" && identity.user != cached.user {
				r.storeIdentityLocked(element, key, version, generation, codexDeviceAccount{})
				return identity
			}
			if identity.account == "" {
				identity.account = cached.account
			}
			planChanged := identity.plan != "" && cached.plan != "" && !strings.EqualFold(identity.plan, cached.plan)
			if identity.user == "" && !planChanged && !clearedMember {
				identity.user = cached.user
			}
			if identity.plan == "" {
				identity.plan = cached.plan
			}
		}
		r.storeIdentityLocked(element, key, version, generation, identity)
		return identity
	}
	if identity.account == "" && version == 0 && generation == 0 {
		return identity
	}
	cachedIdentity := identity
	if clearedAccount {
		cachedIdentity = codexDeviceAccount{}
	}
	r.storeIdentityLocked(nil, key, version, generation, cachedIdentity)
	return identity
}

func (r *CodexDeviceResolver) storeIdentityLocked(element *list.Element, key codexDeviceCacheKey, version, generation uint64, identity codexDeviceAccount) {
	if identity.account == "" && version == 0 && generation == 0 {
		if element != nil {
			delete(r.entries, key)
			r.recent.Remove(element)
		}
		return
	}
	if element != nil {
		entry := element.Value.(*codexDeviceCacheEntry)
		if entry.identity != identity {
			entry.identity = identity.clone()
		}
		entry.credentialVersion, entry.generation = version, generation
		r.recent.MoveToFront(element)
		return
	}
	key.id = strings.Clone(key.id)
	var entry *codexDeviceCacheEntry
	if len(r.entries) >= codexDeviceCacheLimit {
		element = r.recent.Back()
		entry = element.Value.(*codexDeviceCacheEntry)
		if r.evicted == nil {
			r.evicted = new(codexDeviceEvictions)
		}
		bit := codexDeviceEvictionBit(entry.key)
		r.evicted[bit/64] |= 1 << (bit % 64)
		delete(r.entries, entry.key)
		r.recent.MoveToFront(element)
	} else {
		entry = new(codexDeviceCacheEntry)
		element = r.recent.PushFront(entry)
	}
	*entry = codexDeviceCacheEntry{key: key, identity: identity.clone(), credentialVersion: version, generation: generation}
	r.entries[key] = element
}

func codexDeviceEvictionBit(key codexDeviceCacheKey) uint16 {
	var scratch [64]byte
	buf := strconv.AppendUint(scratch[:0], key.registrationEpoch, 10)
	buf = append(buf, 0)
	sum := sha256.Sum256(append(buf, key.id...))
	return uint16(sum[0])<<8 | uint16(sum[1])
}

func (r *CodexDeviceResolver) wasEvicted(key codexDeviceCacheKey) bool {
	if r.evicted == nil {
		return false
	}
	bit := codexDeviceEvictionBit(key)
	return r.evicted[bit/64]&(1<<(bit%64)) != 0
}

func codexDeviceResponsesURL(rawURL string) bool {
	parsed, errParse := url.Parse(rawURL)
	if errParse != nil {
		return false
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	return strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/responses/compact")
}

func codexDeviceValidUUID(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) != 36 || raw[8] != '-' || raw[13] != '-' || raw[18] != '-' || raw[23] != '-' {
		return "", false
	}
	id, errParse := uuid.Parse(raw)
	if errParse != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		return "", false
	}
	return id.String(), true
}

func codexDeviceUUID(seed string) string {
	sum := sha256.Sum256([]byte(codexDeviceSeedPrefix + seed))
	id := uuid.UUID([16]byte(sum[:16]))
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id.String()
}

type codexDevicePolicyContextKey struct{}

// WithCodexDevicePolicy carries an immutable snapshot, including disabled mode.
// Callers replace it when an attempt selects a different credential.
func WithCodexDevicePolicy(ctx context.Context, policy CodexDevicePolicy) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, codexDevicePolicyContextKey{}, policy)
}

func CodexDevicePolicyFromContext(ctx context.Context) (CodexDevicePolicy, bool) {
	if ctx == nil {
		return CodexDevicePolicy{}, false
	}
	policy, ok := ctx.Value(codexDevicePolicyContextKey{}).(CodexDevicePolicy)
	return policy, ok
}

type codexDeviceInputError struct{}

func (*codexDeviceInputError) Error() string {
	return "codex device fingerprint: duplicate client_metadata objects are ambiguous"
}
func (*codexDeviceInputError) StatusCode() int       { return http.StatusBadRequest }
func (*codexDeviceInputError) IsRequestScoped() bool { return true }

// ValidateInput rejects ambiguous metadata before other built-ins can remove a
// duplicate. Other malformed shapes remain subject to existing request checks.
func (p CodexDevicePolicy) ValidateInput(raw []byte) error {
	if !p.Enabled {
		return nil
	}
	return codexDeviceCheckRoot(util.ParseGJSONBytesNoCopy(raw))
}

func codexDeviceCheckRoot(root ojson.Result) error {
	if !root.IsObject() {
		return nil
	}
	// Each spelling of this key needs an underscore, either literal or
	// encoded as a Unicode escape ending in 005f/005F. Exclude an impossible
	// duplicate without unquoting unrelated top-level strings.
	const name = "client_metadata"
	// Metadata often follows the full conversation. Two underscores near
	// the end already require the structural walk; avoid scanning history
	// just to reach the same decision.
	const tailSize = 128
	if len(root.Raw) <= tailSize || strings.Count(root.Raw[len(root.Raw)-tailSize:], "_") < 2 {
		first := strings.IndexByte(root.Raw, '_')
		if (first < 0 || strings.IndexByte(root.Raw[first+1:], '_') < 0) && !strings.Contains(root.Raw, "005") {
			return nil
		}
	}
	count := 0
	root.ForEach(func(key, value ojson.Result) bool {
		if key.String() == name {
			count++
		}
		return count < 2
	})
	if count > 1 {
		return &codexDeviceInputError{}
	}
	return nil
}

// ApplyDoc is a built-in mutation stage and MUST precede FinalizePayloadDoc.
// Control frames only rewrite existing device fields, never inject them.
func (p CodexDevicePolicy) ApplyDoc(doc *ojson.Doc, control bool, original ...[]byte) error {
	if !p.Enabled || p.ID == "" || doc == nil {
		return nil
	}
	// Executors supply the original object so inspecting its shape never flattens
	// a main Doc that already contains pending built-in mutations. Standalone
	// callers may omit it when applying to a fresh local Doc.
	var root ojson.Result
	if len(original) > 0 {
		root = util.ParseGJSONBytesNoCopy(original[0])
	} else {
		root = doc.Get("@this")
	}
	if !root.IsObject() {
		return nil
	}
	metadata := doc.Get("client_metadata")
	inject := p.InjectMissing && !p.SIWC && !control
	if !inject && !metadata.IsObject() {
		// A no-op still rejects an ambiguous valid original if an earlier
		// mutation removed the metadata. Other malformed inputs pass through.
		if errRoot := codexDeviceCheckRoot(root); errRoot != nil && ojson.Valid(root.Raw) {
			return errRoot
		}
		return nil
	}
	if !ojson.Valid(root.Raw) {
		return nil
	}
	if errRoot := codexDeviceCheckRoot(root); errRoot != nil {
		return errRoot
	}
	if !metadata.Exists() {
		return doc.Set("client_metadata."+codexDeviceInstallation, p.ID)
	}
	if !metadata.IsObject() {
		normalized, errSet := ojson.Set("{}", codexDeviceInstallation, p.ID)
		if errSet != nil {
			return errSet
		}
		return doc.SetRaw("client_metadata", normalized)
	}
	installationCount, turnCount := 0, 0
	var installation, turn ojson.Result
	metadata.ForEach(func(key, value ojson.Result) bool {
		switch key.String() {
		case codexDeviceInstallation:
			installationCount++
			installation = value
		case codexDeviceTurnMetadata:
			turnCount++
			turn = value
		}
		return true
	})
	// Mutating a local Doc preserves raw numbers and all unrelated members,
	// including duplicate unknown keys. Only target keys are normalized.
	local := ojson.NewDocString(metadata.Raw)
	changed := false
	if installationCount > 0 || inject {
		if installationCount != 1 || installation.Type != ojson.String || installation.Str != p.ID {
			if installationCount > 1 {
				if errDelete := codexDeviceDeleteAll(local, codexDeviceInstallation); errDelete != nil {
					return errDelete
				}
			}
			if errSet := local.Set(codexDeviceInstallation, p.ID); errSet != nil {
				return errSet
			}
			changed = true
		}
	}
	if turnCount > 0 {
		inner, keep := "", false
		if turn.Type == ojson.String {
			inner, keep = codexDeviceRewriteTurnWith(turn.Str, p.ID, inject)
		}
		if !keep || turnCount > 1 {
			if errDelete := codexDeviceDeleteAll(local, codexDeviceTurnMetadata); errDelete != nil {
				return errDelete
			}
			changed = true
		}
		if keep && (turnCount > 1 || inner != turn.Str) {
			if errSet := local.Set(codexDeviceTurnMetadata, inner); errSet != nil {
				return errSet
			}
			changed = true
		}
	}
	if changed {
		return doc.SetRaw("client_metadata", local.String())
	}
	return nil
}

func codexDeviceDeleteAll(doc *ojson.Doc, path string) error {
	for doc.Get(path).Exists() {
		before := doc.Len()
		if errDelete := doc.Delete(path); errDelete != nil {
			return errDelete
		}
		if doc.Len() >= before {
			return fmt.Errorf("codex device fingerprint: could not normalize duplicate device key")
		}
	}
	return nil
}

// codexDeviceRewriteTurn rewrites the installation_id inside a turn JSON string.
// When injectMissing is true and the key is absent, it is inserted.
// Values that are not valid JSON objects are dropped when injectMissing is false;
// when injectMissing is true, they are rebuilt as minimal metadata containing only
// the installation_id, matching sub2api's reconstruction semantics.
func codexDeviceRewriteTurn(raw, id string) (string, bool) {
	return codexDeviceRewriteTurnWith(raw, id, false)
}

func codexDeviceRewriteTurnWith(raw, id string, injectMissing bool) (string, bool) {
	root := ojson.Parse(raw)
	if !root.IsObject() || !ojson.Valid(raw) {
		if !injectMissing {
			return "", false
		}
		return codexDeviceBuildMinimalTurnMetadata(id), true
	}
	return codexDeviceRewriteTurnObject(raw, root, id, injectMissing)
}

// codexDeviceRewriteTurnObject rewrites a validated object, retaining its exact
// original representation when no installation key needs to change.
func codexDeviceRewriteTurnObject(raw string, root ojson.Result, id string, injectMissing bool) (string, bool) {
	count := 0
	already := true
	root.ForEach(func(key, value ojson.Result) bool {
		if key.String() == "installation_id" {
			count++
			already = already && value.Type == ojson.String && value.Str == id
		}
		return true
	})
	if count == 0 {
		if !injectMissing {
			return raw, true
		}
		// Key is absent and injection is requested: insert it.
	} else if count == 1 && already {
		return raw, true
	}
	if count <= 1 {
		result, err := ojson.Set(raw, "installation_id", id)
		return result, err == nil
	}
	doc := ojson.NewDocString(raw)
	if errDelete := codexDeviceDeleteAll(doc, "installation_id"); errDelete != nil {
		return "", false
	}
	if errSet := doc.Set("installation_id", id); errSet != nil {
		return "", false
	}
	return doc.String(), true
}

// codexDeviceBuildMinimalTurnMetadata constructs a minimal turn_metadata object
// containing only the installation_id field. Used when rebuilding malformed metadata.
func codexDeviceBuildMinimalTurnMetadata(id string) string {
	raw, _ := ojson.Set("{}", "installation_id", id)
	return raw
}

// ApplyHeaders runs before administrator header overrides. It does not mutate
// input slices shared with client headers; malformed values are dropped singly.
// When InjectMissing is true the independent installation header is written with
// the device ID, and turn-metadata values that have no installation_id receive
// one. The header key written for X-Codex-Installation-Id uses the canonical
// HTTP casing so downstream case-insensitive dedup finds exactly one value.
func (p CodexDevicePolicy) ApplyHeaders(headers http.Header) {
	if !p.Enabled || p.ID == "" {
		return
	}
	for key, values := range headers {
		switch {
		case strings.EqualFold(key, "X-Codex-Installation-Id"):
			// Always remove the client-supplied value; it will be replaced
			// below when InjectMissing is true, or omitted when false.
			delete(headers, key)
		case strings.EqualFold(key, "X-Codex-Turn-Metadata"):
			updated := make([]string, 0, len(values))
			for _, value := range values {
				// In the header context, non-JSON and non-object values are always
				// dropped; rebuilding them would silently discard unrelated fields.
				if !ojson.Valid(value) {
					continue
				}
				root := ojson.Parse(value)
				if !root.IsObject() {
					continue
				}
				if rewritten, keep := codexDeviceRewriteTurnObject(value, root, p.ID, p.InjectMissing); keep {
					updated = append(updated, rewritten)
				}
			}
			if len(updated) == 0 {
				delete(headers, key)
			} else {
				headers[key] = updated
			}
		}
	}
	// Write the independent installation header after removing all prior values
	// so there is exactly one outgoing entry in the canonical spelling.
	if p.InjectMissing {
		headers["X-Codex-Installation-Id"] = []string{p.ID}
	}
}

// CodexDeviceIdentity describes the authenticated subject and effective device
// values on the wire, without session, thread, turn, or cache identifiers.
// Missing values impose no new device identity. Values in different locations
// remain separate so explicit conflicting administrator rules stay observable.
type CodexDeviceIdentity struct {
	Enabled           bool
	SIWC              bool
	values            [4]string
	single            string
	conflicting       bool
	credentialSubject [32]byte
	handshakeAuth     [32]byte
	hasHandshakeAuth  bool
}

// EffectiveID reports a single UUID device actually represented by final values.
// Conflicting or non-UUID administrator overrides have no unambiguous control ID.
func (i CodexDeviceIdentity) EffectiveID() (string, bool) {
	if !i.Enabled || i.conflicting || !strings.HasPrefix(i.single, "s:") {
		return "", false
	}
	return codexDeviceValidUUID(strings.TrimPrefix(i.single, "s:"))
}

// Identity is read-only and may be called after the final user payload barrier.
// It intentionally ignores the derived ID when final rules replace every ID.
func (p CodexDevicePolicy) Identity(doc *ojson.Doc, headers http.Header) CodexDeviceIdentity {
	identity := CodexDeviceIdentity{Enabled: p.Enabled, SIWC: p.SIWC, credentialSubject: p.credentialSubject}
	if !p.Enabled {
		return identity
	}
	var values [4][]string
	if doc != nil {
		metadata := doc.Get("client_metadata")
		if metadata.IsObject() {
			metadata.ForEach(func(key, value ojson.Result) bool {
				switch key.String() {
				case codexDeviceInstallation:
					values[0] = append(values[0], codexDeviceIdentityValue(value))
				case codexDeviceTurnMetadata:
					if value.Type == ojson.String {
						values[1] = codexDeviceAppendTurnIdentityValues(values[1], value.Str)
					}
				}
				return true
			})
		}
	}
	// net/http writes the original header names in sorted order and preserves
	// each value slice's order. Case variants must follow that same wire order.
	var headerKeyBuffer [2]string
	headerKeys := headerKeyBuffer[:0]
	for key := range headers {
		if strings.EqualFold(key, "X-Codex-Installation-Id") || strings.EqualFold(key, "X-Codex-Turn-Metadata") {
			headerKeys = append(headerKeys, key)
		}
	}
	sort.Strings(headerKeys)
	for _, key := range headerKeys {
		list := headers[key]
		if strings.EqualFold(key, "X-Codex-Installation-Id") {
			for _, value := range list {
				if id, valid := codexDeviceValidUUID(value); valid {
					value = id
				}
				values[2] = append(values[2], "s:"+value)
			}
		} else {
			for _, value := range list {
				values[3] = codexDeviceAppendTurnIdentityValues(values[3], value)
			}
		}
	}
	for i, list := range values {
		if len(list) == 0 {
			continue
		}
		for _, value := range list {
			if identity.single == "" {
				identity.single = value
			} else if identity.single != value {
				identity.conflicting = true
			}
		}
		// A single typed value already starts with "s:" or "j:". Arrays
		// preserve the wire order of duplicate keys and the JSON encoder's
		// equivalence for malformed UTF-8 and literal replacement runes.
		if len(list) == 1 && !strings.ContainsRune(list[0], utf8.RuneError) {
			identity.values[i] = list[0]
		} else {
			encoded, _ := json.Marshal(list)
			identity.values[i] = string(encoded)
		}
	}
	return identity
}

func codexDeviceIdentityValue(value ojson.Result) string {
	if value.Type == ojson.String {
		if id, valid := codexDeviceValidUUID(value.Str); valid {
			return "s:" + id
		}
		return "s:" + value.Str
	}
	return "j:" + value.Raw
}

func codexDeviceAppendTurnIdentityValues(values []string, raw string) []string {
	if !ojson.Valid(raw) {
		return values
	}
	root := ojson.Parse(raw)
	if !root.IsObject() {
		return values
	}
	root.ForEach(func(key, value ojson.Result) bool {
		if key.String() == "installation_id" {
			values = append(values, codexDeviceIdentityValue(value))
		}
		return true
	})
	return values
}

func codexDeviceVisitFieldValues(field string, visit func(string) bool) {
	if field == "" {
		return
	}
	if field[0] != '[' {
		visit(field)
		return
	}
	ojson.Parse(field).ForEach(func(_, member ojson.Result) bool {
		return visit(member.String())
	})
}

func (i CodexDeviceIdentity) Compatible(other CodexDeviceIdentity) bool {
	if i.Enabled != other.Enabled || i.SIWC != other.SIWC {
		return false
	}
	if i.Enabled && i.credentialSubject != other.credentialSubject {
		return false
	}
	if i.Enabled && i.hasHandshakeAuth && other.hasHandshakeAuth && i.handshakeAuth != other.handshakeAuth {
		return false
	}
	if !i.conflicting && !other.conflicting && i.single != "" && other.single != "" && i.single != other.single {
		return false
	}
	for field, value := range i.values {
		if value != "" && other.values[field] != "" && value != other.values[field] {
			return false
		}
	}
	// A newly present location may repeat an established device, but must not
	// introduce a third identity into an explicitly conflicting connection.
	if i.single != "" && (i.conflicting || other.conflicting) {
		newLocation := false
		for field, value := range other.values {
			newLocation = newLocation || (i.values[field] == "" && value != "")
		}
		if !newLocation {
			return true
		}
		known := make(map[string]bool)
		for _, value := range i.values {
			codexDeviceVisitFieldValues(value, func(member string) bool {
				known[member] = true
				return true
			})
		}
		for field, value := range other.values {
			if i.values[field] != "" || value == "" {
				continue
			}
			compatible := true
			codexDeviceVisitFieldValues(value, func(member string) bool {
				compatible = known[member]
				return compatible
			})
			if !compatible {
				return false
			}
		}
	}
	return true
}

// Merge remembers values first observed on a reused physical connection. Call
// only after Compatible; absent fields never erase an established identity.
func (i CodexDeviceIdentity) Merge(other CodexDeviceIdentity) CodexDeviceIdentity {
	if !i.hasHandshakeAuth && other.hasHandshakeAuth {
		i.handshakeAuth, i.hasHandshakeAuth = other.handshakeAuth, true
	}
	for field, value := range other.values {
		if i.values[field] == "" {
			i.values[field] = value
		}
	}
	if i.single == "" {
		i.single = other.single
	} else if other.single != "" && i.single != other.single {
		i.conflicting = true
	}
	i.conflicting = i.conflicting || other.conflicting
	return i
}

package helps

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

// Session and thread are public identifiers. Domain-separated, length-framed
// inputs keep them independent of the installation and the private socket guard.
func codexSessionDigest(purpose string, fields ...string) [sha256.Size]byte {
	var scratch [256]byte
	encoded := append(scratch[:0], "cli-proxy-api:codex:"...)
	encoded = appendCodexSubjectField(encoded, purpose)
	for _, field := range fields {
		encoded = appendCodexSubjectField(encoded, field)
	}
	return sha256.Sum256(encoded)
}

func (r *CodexDeviceResolver) publicSessionAccount(auth *cliproxyauth.Auth, idToken string, memberCleared bool) (codexDeviceAccount, bool) {
	// The installation reader intentionally recovers missing account/member/plan
	// from the ID token. Keep those hints out of the public principal here: claims
	// are merged separately, after checking whether the member was cleared.
	identity := r.accountIdentity(auth, "", memberCleared)
	plan := strings.ToLower(codexDeviceMetadataString(auth, "plan_type"))
	_, planPresent := auth.Metadata["plan_type"]
	_, tokenPresent := auth.Metadata["id_token"]
	if plan == "" && (idToken != "" || planPresent || tokenPresent) {
		// File synthesis and persistence project the ID-token plan to Attributes.
		// It is not independent evidence when that token or plan has been disowned.
		identity.plan = ""
	}
	if defaulted, _ := auth.Metadata["plan_type_defaulted"].(bool); defaulted && strings.EqualFold(plan, codexauth.DefaultPlanType) {
		identity.plan = ""
		plan = ""
	}
	identity.plan = strings.ToLower(strings.TrimSpace(identity.plan))
	alias := strings.ToLower(codexDeviceMetadataString(auth, "chatgpt_plan_type"))
	consistent := codexMergeClaim(&identity.plan, plan) && codexMergeClaim(&identity.plan, alias)
	return identity, consistent
}

func (r *CodexDeviceResolver) stablePrincipal(auth *cliproxyauth.Auth, subjects [2]codexauth.JWTSubject, memberCleared, useSIWC bool, siwc map[string]any, bearer, idToken string) [sha256.Size]byte {
	var identity codexDeviceAccount
	if useSIWC {
		// Nested credentials can represent a different principal from the outer
		// OAuth file. Opaque nested tokens provide no public continuity proof.
		bearer = codexauth.SIWCAccessToken(siwc)
		idToken, _ = siwc["id_token"].(string)
		subjects, _ = codexSocketTokenSubjects(bearer, idToken)
	} else {
		var consistent bool
		identity, consistent = r.publicSessionAccount(auth, idToken, memberCleared)
		if !consistent {
			r.warn(codexWarnSessionConflict, "session-conflicting-identity")
			return [sha256.Size]byte{}
		}
		_, accountPresent := auth.Metadata["account_id"]
		if memberCleared || accountPresent && identity.account == "" {
			// A retained ID token cannot reassert a revoked account or member.
			// The selected bearer can still provide current grant evidence.
			idToken = ""
			subjects[1] = codexauth.JWTSubject{}
		}
		plan := codexDeviceMetadataString(auth, "plan_type")
		_, planPresent := auth.Metadata["plan_type"]
		defaulted, _ := auth.Metadata["plan_type_defaulted"].(bool)
		if (planPresent && plan == "") || (defaulted && strings.EqualFold(plan, codexauth.DefaultPlanType) && codexDeviceMetadataString(auth, "chatgpt_plan_type") == "") {
			// Clearing the plan disowns its ID-token projection. Other
			// current account/member evidence can still establish a session.
			idToken = ""
		}
	}
	// Use the exact tokens of the selected grant. A sparse personal file
	// can carry its only explicit plan in the access token.
	identity.plan = strings.ToLower(strings.TrimSpace(identity.plan))
	var issuer, sub string
	for index, token := range [...]string{bearer, idToken} {
		claims := subjects[index]
		if !codexMergeClaim(&identity.account, claims.Account) ||
			!codexMergeClaim(&identity.user, claims.User) ||
			!codexMergeClaim(&issuer, claims.Issuer) ||
			!codexMergeClaim(&sub, claims.Subject) {
			r.warn(codexWarnSessionConflict, "session-conflicting-identity")
			return [sha256.Size]byte{}
		}
		if !strings.Contains(token, ".") {
			continue
		}
		tokenClaims, err := codexauth.ParseJWTToken(token)
		if err != nil || tokenClaims == nil || strings.TrimSpace(tokenClaims.CodexAuthInfo.ChatgptAccountID) == "" {
			continue
		}
		plan := strings.ToLower(strings.TrimSpace(tokenClaims.CodexAuthInfo.ChatgptPlanType))
		if !codexMergeClaim(&identity.plan, plan) {
			r.warn(codexWarnSessionConflict, "session-conflicting-identity")
			return [sha256.Size]byte{}
		}
	}
	if identity.account != "" {
		switch strings.ToLower(identity.plan) {
		case "free", "go", "plus", "pro", "prolite":
			return codexSessionDigest("session-account", identity.account)
		}
	}
	if identity.account != "" && identity.user != "" {
		return codexSessionDigest("session-member", identity.account, identity.user)
	}
	if issuer != "" && sub != "" {
		return codexSessionDigest("session-oidc", issuer, sub, identity.account)
	}
	switch {
	case useSIWC:
		r.warn(codexWarnSessionSIWC, "session-siwc-principal-missing")
	case identity.account == "":
		r.warn(codexWarnSessionAccount, "session-account-missing")
	default:
		r.warn(codexWarnSessionMember, "session-member-unproved")
	}
	return [sha256.Size]byte{}
}

// PrepareResponsesHeaders binds only this ordinary HTTP attempt to its original
// cache source. Installation fallback and socket continuity cannot prove a member.
func (r *CodexDeviceResolver) PrepareResponsesHeaders(p *CodexDevicePolicy, auth *cliproxyauth.Auth, caller, cacheKey string) {
	p.OrdinaryHTTPHeaders = true
	if caller == "" || cacheKey == "" || p.sessionDowngraded {
		return
	}
	principal := p.stablePrincipal
	if p.Mode == CodexDeviceModeDevice {
		bearer := codexDeviceMetadataString(auth, "access_token")
		idToken, memberCleared := codexDeviceGrantIdentity(auth)
		subjects, _ := codexSocketTokenSubjects(bearer, idToken)
		principal = r.stablePrincipal(auth, subjects, memberCleared, false, nil, bearer, idToken)
	}
	if principal != ([sha256.Size]byte{}) {
		digest := codexSessionDigest("responses-conversation", caller, hex.EncodeToString(principal[:]), cacheKey)
		p.conversationID = hex.EncodeToString(digest[:])
	}
}

func codexMergeClaim(resolved *string, claim string) bool {
	if claim == "" {
		return true
	}
	if *resolved != "" {
		return *resolved == claim
	}
	*resolved = claim
	return true
}

type CodexSessionRoot = cliproxysession.CodexSessionRoot
type CodexLogicalTurn = cliproxysession.CodexLogicalTurn

func codexSourceString(value ojson.Result) string {
	if value.Type != ojson.String {
		return ""
	}
	return strings.TrimSpace(value.Str)
}

func codexHeaderKeys(headers http.Header, field string) []string {
	var keys []string
	for key := range headers {
		if strings.EqualFold(key, field) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func firstCodexHeader(headers http.Header, aliases ...string) string {
	for _, alias := range aliases {
		for _, key := range codexHeaderKeys(headers, alias) {
			for _, value := range headers[key] {
				if v := strings.TrimSpace(value); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func codexStartedMS(value ojson.Result) int64 {
	if value.Type != ojson.Number {
		return 0
	}
	ms, err := strconv.ParseInt(value.Raw, 10, 64)
	if err != nil || ms <= 0 {
		return 0
	}
	return ms
}

// NewCodexLogicalTurn is called once per logical input, before translation or
// cache prefill. executionSession is a caller-owned execution hint. Neither a
// client-supplied owner nor a cache key can establish callerScope.
func NewCodexLogicalTurn(body []byte, headers http.Header, callerScope, executionSession string) CodexLogicalTurn {
	return newCodexLogicalTurn(body, headers, callerScope, executionSession, false)
}

func NewCodexChatLogicalTurn(body []byte, headers http.Header, callerScope, executionSession string) CodexLogicalTurn {
	return newCodexLogicalTurn(body, headers, callerScope, executionSession, true)
}

func newCodexLogicalTurn(body []byte, headers http.Header, callerScope, executionSession string, chat bool) CodexLogicalTurn {
	meta := ojson.GetBytesNoCopy(body, "client_metadata")
	flatSession := codexSourceString(meta.Get(codexDeviceSessionKey))
	flatThread := codexSourceString(meta.Get(codexDeviceThreadKey))
	bodyTurn := meta.Get(codexDeviceTurnMetadata)
	var embedded ojson.Result
	if bodyTurn.Type == ojson.String && ojson.Valid(bodyTurn.Str) {
		embedded = ojson.Parse(bodyTurn.Str)
	}
	turn := CodexLogicalTurn{
		TurnID:    codexSourceString(embedded.Get(codexTurnID)),
		StartedMS: codexStartedMS(embedded.Get(codexTurnStartedMS)),
	}
	if turn.TurnID == "" {
		turn.TurnID = codexSourceString(meta.Get(codexTurnID))
	}
	needsTurn := bodyTurn.Type == ojson.String || meta.Get(codexTurnID).Exists()
	if flatSession == "" {
		flatSession = codexSourceString(embedded.Get(codexTurnSession))
	}
	if flatSession == "" {
		flatSession = firstCodexHeader(headers, "Session-Id", "Session_id")
	}
	parentThread := codexSourceString(embedded.Get("parent_thread_id"))
	if parentThread == "" {
		parentThread = firstCodexHeader(headers, "X-Codex-Parent-Thread-Id")
	}
	if flatThread == "" {
		flatThread = codexSourceString(embedded.Get(codexTurnThread))
	}
	if flatThread == "" {
		flatThread = firstCodexHeader(headers, "Thread-Id")
	}

	for _, key := range codexHeaderKeys(headers, "X-Codex-Turn-Metadata") {
		for _, raw := range headers[key] {
			hdrTurn := ojson.Parse(raw)
			if !hdrTurn.IsObject() || !ojson.Valid(raw) {
				continue
			}
			needsTurn = true
			if turn.TurnID == "" {
				turn.TurnID = codexSourceString(hdrTurn.Get(codexTurnID))
			}
			if turn.StartedMS == 0 {
				turn.StartedMS = codexStartedMS(hdrTurn.Get(codexTurnStartedMS))
			}
			if flatSession == "" {
				flatSession = codexSourceString(hdrTurn.Get(codexTurnSession))
			}
			if parentThread == "" {
				parentThread = codexSourceString(hdrTurn.Get("parent_thread_id"))
			}
			if flatThread == "" {
				flatThread = codexSourceString(hdrTurn.Get(codexTurnThread))
			}
		}
	}
	var chatRoot string
	if chat && callerScope != "" && flatSession == "" {
		chatRoot = cliproxysession.CodexChatConversation(headers, body)
	}
	kind, source := "session", flatSession
	switch {
	case callerScope == "":
		// No authenticated namespace. Assign a private root per logical call,
		// even when the client supplies a reusable identifier.
		turn.CallScoped = true
		kind, source = "unscoped-call", uuid.NewString()
	case flatSession != "":
	case chatRoot != "":
		kind, source = "openai", chatRoot
	case parentThread != "":
		kind, source = "thread", parentThread
	case flatThread != "":
		kind, source = "thread", flatThread
	case strings.TrimSpace(executionSession) != "":
		kind, source = "execution", strings.TrimSpace(executionSession)
	default:
		turn.CallScoped = true
		kind, source = "anonymous-call", uuid.NewString()
	}
	turn.Root = codexSessionDigest("root", callerScope, kind, source)
	if needsTurn {
		if turn.TurnID == "" {
			turn.TurnID = uuid.NewString()
		}
		if turn.StartedMS == 0 {
			turn.StartedMS = time.Now().UnixMilli()
		}
	}
	return turn
}

type CodexDeviceSessionIDs struct {
	SessionID string
	ThreadID  string
	WindowID  string
	TurnID    string
	StartedMS int64
	// Set exclusively on native, regular OAuth HTTP Responses attempts.
	OrdinaryResponses       bool
	OriginalSessionCacheKey string
}

func (s CodexDeviceSessionIDs) IsZero() bool { return s.SessionID == "" }

func (p CodexDevicePolicy) SessionIDs(turn CodexLogicalTurn) CodexDeviceSessionIDs {
	if !p.SessionMode() || p.sessionID == "" || turn.Root == (CodexSessionRoot{}) {
		return CodexDeviceSessionIDs{}
	}
	thread := p.sessionID
	if !p.FullMode() {
		thread = codexDeviceStableSessionUUID(codexDeviceSourceDigest([32]byte(turn.Root), p.sessionID))
	}
	return CodexDeviceSessionIDs{SessionID: p.sessionID, ThreadID: thread, WindowID: thread + ":0", TurnID: turn.TurnID, StartedMS: turn.StartedMS}
}

// WebsocketToolOwner partitions the public handler's repair cache by the
// original caller/root, selected grant and execution. It never uses a wire ID.
func (p CodexDevicePolicy) WebsocketToolOwner(auth *cliproxyauth.Auth, root CodexSessionRoot, execution, route string) string {
	digest := codexSessionDigest("websocket-tools", string(root[:]), string(p.credentialSubject[:]), auth.ID,
		strconv.FormatUint(auth.RegistrationEpoch, 10), strconv.Itoa(int(p.Mode)), strconv.FormatBool(p.SIWC), execution, route)
	return hex.EncodeToString(digest[:])
}

// ApplySessionDoc runs between the device stage and final payload rules.
func (p CodexDevicePolicy) ApplySessionDoc(doc *ojson.Doc, ids CodexDeviceSessionIDs, original ...[]byte) error {
	return p.applySessionDoc(doc, ids, !p.SIWC, original...)
}

// ApplyControlSessionDoc only updates carriers present on the control frame.
func (p CodexDevicePolicy) ApplyControlSessionDoc(doc *ojson.Doc, ids CodexDeviceSessionIDs, original ...[]byte) error {
	return p.applySessionDoc(doc, ids, false, original...)
}

func (p CodexDevicePolicy) applySessionDoc(doc *ojson.Doc, ids CodexDeviceSessionIDs, fill bool, original ...[]byte) error {
	if !p.SessionMode() || ids.IsZero() || doc == nil {
		return nil
	}
	if len(original) != 0 {
		root := util.ParseGJSONBytesNoCopy(original[0])
		if !root.IsObject() || !ojson.Valid(root.Raw) {
			return nil
		}
	}
	meta := doc.Get("client_metadata")
	if !meta.IsObject() {
		return nil
	} // ApplyDoc fills a valid OAuth object.
	local := ojson.NewDocString(meta.Raw)
	if err := ids.setFields(local, meta, fill, false); err != nil {
		return err
	}
	turn := meta.Get(codexDeviceTurnMetadata)
	if turn.Type == ojson.String {
		updated, err := ids.rewriteTurn(turn.Str, fill)
		if err != nil {
			return err
		}
		if turn.Str != updated {
			if err := local.Set(codexDeviceTurnMetadata, updated); err != nil {
				return err
			}
		}
	}
	if modified := local.String(); modified != meta.Raw {
		return doc.SetRaw("client_metadata", modified)
	}
	return nil
}

func (ids CodexDeviceSessionIDs) rewriteTurn(raw string, fill bool) (string, error) {
	obj := ojson.Parse(raw)
	if !obj.IsObject() || !ojson.Valid(raw) {
		return raw, nil
	}
	doc := ojson.NewDocString(raw)
	if err := ids.setFields(doc, obj, fill, true); err != nil {
		return "", err
	}
	return doc.String(), nil
}

func (ids CodexDeviceSessionIDs) setFields(doc *ojson.Doc, obj ojson.Result, fill, nested bool) error {
	window := codexDeviceWindowKey
	if nested {
		window = codexTurnWindow
	}
	names := [...]string{codexDeviceSessionKey, codexDeviceThreadKey, window, codexTurnID, codexTurnStartedMS}
	texts := [...]string{ids.SessionID, ids.ThreadID, ids.WindowID, ids.TurnID}
	var counts [5]int
	var previous [5]ojson.Result
	obj.ForEach(func(key, value ojson.Result) bool {
		for i, name := range names {
			if key.Str == name {
				counts[i]++
				previous[i] = value
				break
			}
		}
		return true
	})
	for i, name := range names {
		if counts[i] == 0 && (!fill || !nested && i == 3 && !ids.OrdinaryResponses) {
			continue
		}
		if i == 4 && (!nested || ids.StartedMS == 0) || i == 3 && ids.TurnID == "" {
			continue
		}
		if counts[i] > 1 {
			if err := codexDeviceDeleteAll(doc, name); err != nil {
				return err
			}
		}
		if i == 4 {
			if counts[i] == 1 && codexStartedMS(previous[i]) == ids.StartedMS {
				continue
			}
			if err := doc.Set(name, ids.StartedMS); err != nil {
				return err
			}
		} else {
			if counts[i] == 1 && previous[i].Type == ojson.String && previous[i].Str == texts[i] {
				continue
			}
			if err := doc.Set(name, texts[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p CodexDevicePolicy) ApplySessionHeaders(target http.Header, ids CodexDeviceSessionIDs) {
	if !p.SessionMode() || ids.IsZero() || target == nil {
		return
	}
	if ids.OrdinaryResponses {
		target.Set("X-Client-Request-Id", ids.ThreadID)
	}
	var session, thread, window bool
	for key, values := range target {
		var replacement string
		switch {
		case strings.EqualFold(key, "session_id"), strings.EqualFold(key, "Session-Id"):
			session, replacement = true, ids.SessionID
		case strings.EqualFold(key, "Thread-Id"):
			thread, replacement = true, ids.ThreadID
		case strings.EqualFold(key, "X-Codex-Window-Id"):
			window, replacement = true, ids.WindowID
		case strings.EqualFold(key, "X-Codex-Turn-Metadata"):
			rewritten := make([]string, 0, len(values))
			for _, raw := range values {
				if updated, err := ids.rewriteTurn(raw, !p.SIWC); err == nil {
					rewritten = append(rewritten, updated)
				}
			}
			target[key] = rewritten
			continue
		default:
			continue
		}
		// Preserve wire spelling and multiplicity, independently of client slices.
		next := make([]string, len(values))
		for i := range next {
			next[i] = replacement
		}
		target[key] = next
	}
	if !p.SIWC {
		if !session {
			target["session_id"] = []string{ids.SessionID}
		}
		if !thread {
			target.Set("Thread-Id", ids.ThreadID)
		}
		if !window {
			target.Set("X-Codex-Window-Id", ids.WindowID)
		}
	}
}

// ApplyResponsesHeaders replaces the five standalone fields on the upstream
// copy. The original headers remain available to dynamic credential rules.
func (p CodexDevicePolicy) ApplyResponsesHeaders(target http.Header, ids CodexDeviceSessionIDs) {
	if !p.OrdinaryHTTPHeaders {
		return
	}
	for key := range target {
		switch strings.ToLower(key) {
		case "session-id", "session_id", "conversation_id", "thread-id", "x-client-request-id":
			delete(target, key)
		}
	}
	if p.conversationID != "" {
		target.Set("Conversation_id", p.conversationID)
	}
	if !ids.IsZero() {
		target.Set("Session-Id", ids.SessionID)
		target.Set("Session_id", ids.SessionID)
		target.Set("Thread-Id", ids.ThreadID)
		target.Set("X-Client-Request-Id", ids.ThreadID)
	} else if p.conversationID != "" {
		target.Set("Session_id", p.conversationID)
	}
}

// ResolveSessionIDs prepares one standalone SDK call without an authenticated
// caller namespace. Transports handling retries share a CodexLogicalTurn.
func (p CodexDevicePolicy) ResolveSessionIDs(body []byte, headers http.Header) CodexDeviceSessionIDs {
	if !p.SessionMode() {
		return CodexDeviceSessionIDs{}
	}
	return p.SessionIDs(NewCodexLogicalTurn(body, headers, "", ""))
}

// CodexSourceSessionRoot accepts an original root session traced by another
// protocol's ingress adapter. A caller without authentication keeps its
// per-call fallback.
func CodexSourceSessionRoot(callerScope, session string) CodexSessionRoot {
	if strings.TrimSpace(callerScope) == "" || strings.TrimSpace(session) == "" {
		return CodexSessionRoot{}
	}
	return codexSessionDigest("root", callerScope, "session", strings.TrimSpace(session))
}

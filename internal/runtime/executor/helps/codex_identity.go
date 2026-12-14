package helps

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// CodexIdentitySnapshot belongs to one selected Responses attempt. No mapped
// identifier is used to select a credential, a caller or a history entry.
type CodexIdentitySnapshot struct {
	referenceScope                  string
	values                          codexIdentityValues
	websocket                       bool
	foldHistory                     bool
	failover                        bool
	owner                           string
	historyOwner                    string
	hasCaller                       bool
	thread                          *codexThreadProjection
	threadHeaders                   [32]byte
	checkedArray                    *codexCheckedArray
	scope                           CodexSocketScope
	cacheID                         string
	cacheSession, cacheConversation string
}

type codexIdentityKey struct{}
type codexUnmappedHistoryKey struct{}
type codexRebuildKey struct{}

// Only a Responses attempt that crosses a grant boundary needs this check.
// Remember the requirement, never the original request, for final validation.
func requireCodexRebuild(ctx context.Context, req *coreexecutor.Request, opts *coreexecutor.Options, history coreauth.CodexWebsocketHistory, websocket bool) (context.Context, error) {
	if !websocket && history.Prepare == nil && opts.SourceFormat != sdktranslator.FormatOpenAIResponse {
		return ctx, nil
	}
	for _, input := range [][]byte{req.Payload, opts.OriginalRequest, history.Original} {
		if len(input) != 0 && !CodexFullContext(input) {
			return ctx, codexRebuildError()
		}
	}
	if len(req.Payload) == 0 {
		return ctx, codexRebuildError()
	}
	return WithCodexRebuild(ctx), nil
}

// WithCodexRebuild carries the fallback handler's pending recovery across
// translation and payload rules. The handler has checked the original frame.
func WithCodexRebuild(ctx context.Context) context.Context {
	return context.WithValue(ctx, codexRebuildKey{}, true)
}

// CheckCodexRebuild is read-only. A payload rule can remove input or set
// a previous_response_id after the original caller input was inspected.
func CheckCodexRebuild(ctx context.Context, body []byte) error {
	if required, _ := ctx.Value(codexRebuildKey{}).(bool); required && !CodexFullContext(body) {
		return codexRebuildError()
	}
	return nil
}

func codexRebuildError() error {
	return &coreexecutor.UpstreamWebsocketTurnError{
		FullContextRequired: true, NotSent: true,
		Cause: &codexIdentityError{"credential changed, full input required"},
	}
}

type codexIdentityValues struct {
	installation, session, thread, window, request string
}

func (v codexIdentityValues) get(kind string) string {
	switch kind {
	case "installation":
		return v.installation
	case "session", "conversation":
		return v.session
	case "thread":
		return v.thread
	case "window":
		return v.window
	case "request":
		return v.request
	}
	return ""
}

func CodexIdentity(ctx context.Context) *CodexIdentitySnapshot {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(codexIdentityKey{}).(*CodexIdentitySnapshot)
	return s
}

func (s *CodexIdentitySnapshot) Projects() bool { return s != nil && s.referenceScope != "" }

// Match both Codex header builders without changing the caller's options.
func codexIdentityOptions(ctx context.Context, req coreexecutor.Request, opts coreexecutor.Options) coreexecutor.Options {
	if opts.Headers == nil {
		opts.Headers = util.ResolveClientHeaders((&http.Request{}).WithContext(ctx))
	}
	// SDK callers can supply the scope on the request alone. Keep that fallback
	// local to ownership checks, without changing routing or cache metadata.
	if opts.WebsocketCallerScope == nil && metadataString(opts.Metadata, coreexecutor.CallerScopeMetadataKey) == "" {
		if caller := metadataString(req.Metadata, coreexecutor.CallerScopeMetadataKey); caller != "" {
			opts.WebsocketCallerScope = &caller
		}
	}
	return opts
}

// WithCodexIdentity checks the untouched input before translation. A missing
// subject still requires validation of both the original and final payloads.
func WithCodexIdentity(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool, req *coreexecutor.Request, opts *coreexecutor.Options, websocket bool, socket ...func() CodexHandshake) (context.Context, error) {
	history := coreauth.CodexHistoryFromContext(ctx)
	ordinary, device := coreauth.CodexResponsesIdentity(cfg, auth, useSIWC)
	if websocket && ordinary && (auth.Disabled || auth.Status == coreauth.StatusDisabled || coreauth.CodexOAuthRevoked(auth)) {
		return ctx, errCodexWebsocketDisabled
	}
	if !device {
		if !ordinary && history.Prepare == nil {
			return (*CodexIdentitySnapshot)(nil).Context(ctx), nil
		}
		var owner string
		previous := coreauth.CodexRefreshSource(ctx)
		replay := strings.EqualFold(opts.SourceFormat.String(), sdktranslator.FormatClaude.String())
		failover, _ := opts.Metadata[coreexecutor.CrossAccountFailoverMetadataKey].(bool)
		other, _ := req.Metadata[coreexecutor.CrossAccountFailoverMetadataKey].(bool)
		if ordinary && (history.Prepare != nil || previous != nil || replay || failover || other) {
			input := codexIdentityOptions(ctx, *req, *opts)
			id := codexIdentityOwner(auth, input)
			if previous != nil {
				wasSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, previous, opts.Headers)
				failover = failover || !coreauth.CodexOrdinaryOAuth(previous, wasSIWC) || coreauth.CodexConvergenceEnabled(cfg, previous, wasSIWC) || id != codexIdentityOwner(previous, input)
			}
			if (failover || other) && !replay {
				var err error
				ctx, err = requireCodexRebuild(ctx, req, opts, history, websocket)
				if err != nil {
					return ctx, err
				}
			}
			owner = codexHistoryOwner("off:"+id, input)
			if replay {
				ctx = context.WithValue(ctx, codexUnmappedHistoryKey{}, owner)
			}
		}
		if history.Prepare != nil {
			current, ok := history.Prepare(owner, ordinary, req.Payload)
			if !ok {
				return ctx, codexContextRequired()
			}
			if ordinary && !bytes.Equal(current, req.Payload) {
				req.Payload, opts.OriginalRequest = current, current
			}
		}
		return (*CodexIdentitySnapshot)(nil).Context(ctx), nil
	}
	input := codexIdentityOptions(ctx, *req, *opts)
	s := newCodexIdentity(cfg, auth, input, websocket)
	failover, _ := opts.Metadata[coreexecutor.CrossAccountFailoverMetadataKey].(bool)
	other, _ := req.Metadata[coreexecutor.CrossAccountFailoverMetadataKey].(bool)
	if previous := coreauth.CodexRefreshSource(ctx); previous != nil {
		wasSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, previous, opts.Headers)
		failover = failover || !coreauth.CodexConvergenceEnabled(cfg, previous, wasSIWC) ||
			!s.Projects() || s.owner != codexIdentityOwner(previous, input)
	}
	s.failover = failover || other
	s.foldHistory = websocket || history.Prepare != nil || s.failover
	if s.failover && opts.SourceFormat != sdktranslator.FormatClaude {
		var err error
		ctx, err = requireCodexRebuild(ctx, req, opts, history, websocket)
		if err != nil {
			return ctx, err
		}
	}
	var fields codexInputFields
	if err := s.checkOriginal(req.Payload, &fields); err != nil {
		return ctx, err
	}
	if len(opts.OriginalRequest) > 0 && !bytes.Equal(req.Payload, opts.OriginalRequest) {
		if err := s.CheckOriginal(opts.OriginalRequest); err != nil {
			return ctx, err
		}
	}
	if history.Prepare != nil {
		if !bytes.Equal(history.Original, req.Payload) && !bytes.Equal(history.Original, opts.OriginalRequest) {
			if err := s.CheckOriginal(history.Original); err != nil {
				return ctx, err
			}
		}
		current, ok := history.Prepare(s.historyOwner, true, req.Payload)
		if !ok {
			return ctx, codexContextRequired()
		}
		if !bytes.Equal(current, req.Payload) {
			req.Payload, opts.OriginalRequest = current, current
			fields = codexInputFields{}
			if err := s.checkOriginal(current, &fields); err != nil {
				return ctx, err
			}
		}
	}
	if s.Projects() {
		if !fields.invalid {
			s.checkedArray = checkedCodexArray(req.Payload, fields.input, fields.tools)
		}
		var lookup func() CodexHandshake
		if len(socket) != 0 {
			lookup = socket[0]
		}
		if !websocket || ctx.Value(codexThreadInterceptKey{}) == nil {
			s.prepareThread(input, &fields.codexThreadFields, lookup)
		}
		if err := s.prepareCache(ctx, *req, input, &fields); err != nil {
			return ctx, err
		}
	}
	return s.Context(ctx), nil
}

// A self-reported session is never sufficient to share a transcript.
func codexHistoryOwner(owner string, opts coreexecutor.Options) string {
	if strings.TrimSpace(codexIdentityCaller(opts)) != "" {
		return owner
	}
	if execution := metadataString(opts.Metadata, coreexecutor.ExecutionSessionMetadataKey); execution != "" {
		return codexIdentityHash("execution", owner, execution)
	}
	return ""
}

func newCodexIdentity(cfg *config.Config, auth *coreauth.Auth, opts coreexecutor.Options, websocket bool) *CodexIdentitySnapshot {
	subject := codexReferenceDeviceSubject(auth)
	snapshot := &CodexIdentitySnapshot{websocket: websocket}
	if len(subject) == 0 {
		// A validation-only SDK request still belongs to its caller.
		if websocket && auth != nil {
			snapshot.scope = codexSocketScope(codexGrant(auth), opts, true)
		}
		return snapshot
	}
	grant := codexGrant(auth)
	snapshot.owner = codexCallerOwner(grant, opts)
	snapshot.hasCaller = strings.TrimSpace(codexIdentityCaller(opts)) != ""
	snapshot.historyOwner = codexHistoryOwner(snapshot.owner, opts)
	account := codexReferenceSubjectID(subject)
	snapshot.referenceScope = "account:" + account + ":" + account
	input := codexIdentityInputs(opts.Headers)
	if websocket {
		snapshot.scope = input.scope(grant, codexIdentityCaller(opts), true)
	}
	session := codexReferenceScopedID(snapshot.referenceScope, input.session)
	snapshot.values = codexIdentityValues{
		installation: codexInstallationID(cfg, account),
		session:      session,
		thread:       codexReferenceScopedID(snapshot.referenceScope, input.thread),
		window:       codexReferenceScopedID(snapshot.referenceScope, input.window),
		request:      codexReferenceScopedID(snapshot.referenceScope, codexIdentityHeaderValue(opts.Headers, "X-Client-Request-Id")),
	}
	return snapshot
}

func codexInstallationID(cfg *config.Config, account string) string {
	if cfg != nil {
		if pin := strings.TrimSpace(string(cfg.Codex.IdentityConvergence.InstallationID)); pin != "" {
			return pin
		}
	}
	return codexReferenceStableUUID("clirelay:codex-install-id:v1:" + account)
}

// The original header and the turn fallback have different continuity semantics.
type codexIdentityInput struct{ originalSession, session, thread, window string }

func (in codexIdentityInput) scope(grant [32]byte, caller string, device bool) CodexSocketScope {
	mode := "off"
	if device {
		mode = "device"
	}
	return CodexSocketScope{grant: grant, source: codexIdentityDigest(mode, caller, in.originalSession, in.session, in.thread)}
}

func codexIdentityInputs(headers http.Header) codexIdentityInput {
	return readCodexIdentityInputs(headers, true)
}

// Window changes do not identify a connection. Inspect the turn fallback
// only for missing inputs at the current checkpoint.
func readCodexIdentityInputs(headers http.Header, windowNeeded bool) codexIdentityInput {
	// Scan the map once per checkpoint. SDK callers may supply several
	// spellings of a header, including a deliberately empty first value.
	var session, alias, thread, window, metadata string
	for name, values := range headers {
		if len(values) == 0 {
			continue
		}
		var key *string
		switch {
		case strings.EqualFold(name, "Session-Id"):
			key = &session
		case strings.EqualFold(name, "Session_id"):
			key = &alias
		case strings.EqualFold(name, "Thread-Id"):
			key = &thread
		case windowNeeded && strings.EqualFold(name, "X-Codex-Window-Id"):
			key = &window
		case strings.EqualFold(name, "X-Codex-Turn-Metadata"):
			key = &metadata
		default:
			continue
		}
		if *key == "" || name < *key {
			*key = name
		}
	}
	first := func(name string) string {
		if name == "" {
			return ""
		}
		return strings.TrimSpace(headers[name][0])
	}
	original := first(session)
	if original == "" {
		original = first(alias)
	}
	result := codexIdentityInput{originalSession: original, session: original, thread: first(thread), window: first(window)}
	if metadata == "" || result.session != "" && result.thread != "" && (!windowNeeded || result.window != "") {
		return result
	}
	turn := first(metadata)
	if !ojson.Valid(turn) {
		return result
	}
	if result.session == "" {
		result.session = strings.TrimSpace(ojson.Get(turn, "session_id").String())
	}
	if result.thread == "" {
		result.thread = strings.TrimSpace(ojson.Get(turn, "thread_id").String())
	}
	if windowNeeded && result.window == "" {
		result.window = strings.TrimSpace(ojson.Get(turn, "window_id").String())
	}
	return result
}

// HistoryKey adds a trusted owner to the application's original session key.
func (s *CodexIdentitySnapshot) HistoryKey(original string) string {
	if s == nil || original == "" {
		return original
	}
	return codexScopedHistory(s.historyOwner, original)
}

func CodexReplayHistoryKey(ctx context.Context, original string) string {
	if s := CodexIdentity(ctx); s != nil {
		return s.HistoryKey(original)
	}
	if owner, ok := ctx.Value(codexUnmappedHistoryKey{}).(string); ok {
		return codexScopedHistory(owner, original)
	}
	return original
}

func codexScopedHistory(owner, original string) string {
	if owner == "" || original == "" {
		return ""
	}
	return "codex-owner:" + owner + ":" + original
}

func codexIdentityHash(parts ...string) string {
	sum := codexIdentityDigest(parts...)
	return hex.EncodeToString(sum[:])
}

func codexIdentityDigest(parts ...string) [32]byte {
	h := sha256.New()
	// Keep the length prefix and typical IDs in one stack buffer. Long
	// components stream through it without a request-sized byte copy.
	var buf [256]byte
	for _, part := range parts {
		chunk := binary.BigEndian.AppendUint64(buf[:0], uint64(len(part)))
		for len(part) > cap(chunk)-len(chunk) {
			n := cap(chunk) - len(chunk)
			_, _ = h.Write(append(chunk, part[:n]...))
			part = part[n:]
			chunk = buf[:0]
		}
		_, _ = h.Write(append(chunk, part...))
	}
	var digest [32]byte
	h.Sum(digest[:0])
	return digest
}

// Keep the wire subject separate from internal authorization and history keys.
// The reference's account/user metadata is the input to its subject resolver;
// token contents, client_id and scheduling properties are not part of this seed.
func codexReferenceDeviceSubject(auth *coreauth.Auth) []string {
	if auth == nil {
		return nil
	}
	account, user := coreauth.CodexMetadataSubject(auth)
	if account != "" && user != "" {
		if codexIdentitySubjectHasSeparator(account, user) {
			return []string{codexEncodedSubjectDomain, "codex", "account_user_id", account, user}
		}
		return []string{"codex", "account_user_id", account + "\x1f" + user}
	}
	if account != "" {
		if codexIdentitySubjectHasSeparator(account) {
			return []string{codexEncodedSubjectDomain, "codex", "account_id", account}
		}
		return []string{"codex", "account_id", account}
	}
	// An email alone must not merge unrelated credentials in this application.
	// Auth.ID is an explicit credential-level fallback, never an account claim.
	if id := strings.TrimSpace(auth.ID); id != "" {
		if codexIdentitySubjectHasSeparator(id) {
			return []string{codexEncodedSubjectDomain, "codex", "auth_id", id}
		}
		return []string{"codex", "auth_id", id}
	}
	return nil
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
			id = uuid.UUID(slices.Concat(original[:6], id[6:]))
		}
		id[6] = id[6]&0x0f | original[6]&0xf0
		id[8] = id[8]&0x3f | original[8]&0xc0
		return id.String() + suffix
	}
	sum := sha256.Sum256([]byte(scope + "\x00" + raw))
	return raw + "-" + hex.EncodeToString(sum[:8])
}

var codexIdentityTurnFields = []struct{ key, kind string }{
	{"installation_id", "installation"}, {"session_id", "session"},
	{"thread_id", "thread"}, {"window_id", "window"},
}
var codexIdentityHeaderFields = [...]struct{ key, kind string }{
	{"X-Codex-Installation-Id", "installation"}, {"Session-Id", "session"},
	{"Session_id", "session"}, {"Conversation_id", "conversation"},
	{"Thread-Id", "thread"}, {"X-Codex-Window-Id", "window"},
	{"X-Client-Request-Id", "request"}, {"X-Codex-Turn-Metadata", "turn"},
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

// Select all requested names during one map walk. As in
// codexIdentityHeaderValue, a blank first value wins and nil slices do not.
func readCodexHeaderValues(headers http.Header, names, values []string) {
	for key, vv := range headers {
		if len(vv) == 0 {
			continue
		}
		for i, name := range names {
			if strings.EqualFold(key, name) {
				if values[i] == "" || key < values[i] {
					values[i] = key
				}
				break
			}
		}
	}
	for i, key := range values {
		if key != "" {
			values[i] = strings.TrimSpace(headers[key][0])
		}
	}
}

// clientValue never promotes a body-only identifier into the header snapshot.
// Each carrier falls back to its own original value under the same account scope.
func (s *CodexIdentitySnapshot) clientValue(kind string, original ojson.Result) string {
	if value := s.values.get(kind); value != "" || kind == "installation" {
		return value
	}
	raw := strings.TrimSpace(original.String())
	if p := s.thread; p != nil {
		if kind == "session" && raw == p.input.session {
			return p.output.session
		}
		if kind == "thread" && raw == p.input.thread {
			return p.output.thread
		}
	}
	return codexReferenceScopedID(s.referenceScope, raw)
}

// Only an unambiguous, typed client session can refine grouping. Invalid
// carriers still follow the existing field projection and validation rules.
func codexBodySession(meta ojson.Result) (string, ojson.Result) {
	session := meta.Get("session_id")
	if session.Type != ojson.String || strings.TrimSpace(session.String()) == "" {
		return "", ojson.Result{}
	}
	id := strings.TrimSpace(session.String())
	raw := meta.Get("x-codex-turn-metadata")
	if !raw.Exists() {
		return id, ojson.Result{}
	}
	if raw.Type != ojson.String || !ojson.Valid(raw.String()) {
		return "", ojson.Result{}
	}
	turn := ojson.Parse(raw.String())
	inner := turn.Get("session_id")
	if !turn.IsObject() || duplicateCodexTurnKey(turn) || inner.Exists() && (inner.Type != ojson.String || strings.TrimSpace(inner.String()) != id) {
		return "", ojson.Result{}
	}
	return id, turn
}

func (s *CodexIdentitySnapshot) projectTurn(raw string) (string, error) {
	if !ojson.Valid(raw) {
		return raw, nil
	}
	doc := ojson.NewDocString(strings.TrimSpace(raw))
	root := ojson.Parse(raw)
	if err := codexIdentityNormalizeTurnDoc(doc, root); err != nil {
		return "", err
	}
	if p := s.thread; p != nil && p.output.parent != "" && codexTurnThread(root) == p.input {
		for _, field := range codexTurnParents {
			if doc.Get(field).Exists() {
				if err := doc.Set(field, p.output.parent); err != nil {
					return "", err
				}
			}
		}
	}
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
			return "", err
		}
	}
	return doc.String(), nil
}

// ProjectBody rewrites existing identity carriers before payload rules.
// A WS frame owns its per-message identifiers: connection headers cannot replace
// them, and frame values never become handshake, cache, or internal history keys.
func (s *CodexIdentitySnapshot) ProjectBody(doc *ojson.Doc) error {
	if !s.Projects() || doc == nil || !doc.Get("client_metadata").IsObject() {
		return nil
	}
	projection := s
	if s.websocket {
		frame := *s
		frame.values = codexIdentityValues{installation: s.values.installation}
		projection = &frame
	} else if p := s.thread; p != nil && p.output.parent != "" && codexBodyThread(doc.Get("client_metadata")) == p.input {
		// A parent HTTP header describes the caller. The body describes
		// the child, including the thread duplicated in the turn string.
		child := *s
		child.values.thread = p.output.thread
		projection = &child
	}
	for _, field := range []struct{ key, kind string }{
		{"x-codex-installation-id", "installation"}, {"session_id", "session"},
		{"thread_id", "thread"}, {"x-codex-window-id", "window"},
	} {
		path := "client_metadata." + field.key
		original := doc.Get(path)
		if !original.Exists() {
			continue
		}
		value := projection.clientValue(field.kind, original)
		if value == "" {
			continue
		}
		if err := doc.Set(path, value); err != nil {
			return err
		}
	}
	carrier := doc.Get("client_metadata.x-codex-turn-metadata")
	// Native frames carry turn metadata as a JSON string. Do not introduce a
	// new coercion for malformed/non-string carriers on this existing path.
	if s.websocket && carrier.Type != ojson.String {
		return nil
	}
	raw := carrier.String()
	if strings.TrimSpace(raw) == "" || !ojson.Valid(raw) {
		return nil
	}
	rewritten, err := projection.projectTurn(raw)
	if err != nil {
		return err
	}
	return doc.Set("client_metadata.x-codex-turn-metadata", rewritten)
}

// ApplyHeaders runs on a private header map before credential and model overrides.
func (s *CodexIdentitySnapshot) ApplyHeaders(headers, original http.Header) {
	if !s.Projects() {
		return
	}
	var names, values, fallback [len(codexIdentityHeaderFields)]string
	for i, field := range codexIdentityHeaderFields {
		names[i] = field.key
	}
	readCodexHeaderValues(headers, names[:], values[:])
	readCodexHeaderValues(original, names[:], fallback[:])
	var mapped [len(codexIdentityHeaderFields)]string
	for i, field := range codexIdentityHeaderFields {
		old := values[i]
		if old == "" {
			if s.websocket && field.kind == "turn" {
				continue
			}
			old = fallback[i]
			if old == "" {
				continue
			}
		}
		switch field.kind {
		case "turn":
			value, err := s.projectTurn(old)
			if err == nil {
				mapped[i] = value
			}
		default:
			mapped[i] = s.values.get(field.kind)
			if mapped[i] == "" && field.key == "Session_id" {
				// Canonicalize the WS cache alias before explicit Header.Set overrides.
				mapped[i] = old
			}
		}
	}
	// Drop every alternate spelling only for fields actually replaced.
	for key := range headers {
		for i, name := range names {
			if mapped[i] != "" && strings.EqualFold(key, name) {
				delete(headers, key)
				break
			}
		}
	}
	for i, value := range mapped {
		if value != "" {
			headers.Set(names[i], value)
		}
	}
}

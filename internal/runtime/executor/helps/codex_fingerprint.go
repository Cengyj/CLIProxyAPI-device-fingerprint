package helps

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"iter"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

const (
	CodexFingerprintApplicationProfile = "codex-tui-0.154.0-v1"
	CodexFingerprintUserAgent          = "codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)"
)

// CodexFingerprintField declares only protocol identity carriers. Business input,
// tool arguments, response ownership and conversation state are never traversed.
type CodexFingerprintField struct {
	Kind           string
	Headers        []string
	Metadata       []string
	Embedded       []string
	Capability     string
	CarrierPolicy  string
	SupplementRule string
	SourcePriority string
	Tests          []string
}

type fingerprintRule struct {
	CodexFingerprintField
	paths []string
}

func (f *fingerprintRule) objectPaths(embedded bool) []string {
	if embedded {
		return f.Embedded
	}
	return f.paths
}

var codexFingerprintFields = []fingerprintRule{
	newCodexFingerprintField("installation", []string{"X-Codex-Installation-Id"}, []string{"x-codex-installation-id", "installation_id"}, []string{"installation_id", "x-codex-installation-id"}, "device", "credential installation override, then seed installation domain"),
	newCodexFingerprintField("session", []string{"Session-Id", "session_id"}, []string{"session_id", "session-id"}, []string{"session_id", "session-id"}, "session", "hyphen header, underscore header, flat metadata, root, embedded, explicit logical session; isolated device retains an unambiguous child metadata session"),
	newCodexFingerprintField("thread", []string{"Thread-Id", "thread_id"}, []string{"thread_id", "thread-id"}, []string{"thread_id", "thread-id"}, "thread", "hyphen header, underscore header, metadata aliases, isolated root aliases, header embedded, body embedded; isolated session separates parent/child and caller, full collapses to S"),
	newCodexFingerprintField("window", []string{"X-Codex-Window-Id"}, []string{"x-codex-window-id", "window_id"}, []string{"window_id", "x-codex-window-id"}, "thread", "device preserves supplied windows, with a task-local override on an unambiguous child; session/full use T plus :0"),
	newCodexFingerprintField("turn", nil, []string{"turn_id", "turn-id"}, []string{"turn_id", "turn-id"}, "turn", "isolated device uses the first valid turn_id or turn-id in each object; generated turns belong to the logical create or child, retries and steer reuse them"),
	newCodexFingerprintField("time", nil, []string{"turn_started_at_unix_ms"}, []string{"turn_started_at_unix_ms"}, "turn", "device preserves each supplied time; generated time shares the UUIDv7 clock sample"),
	newCodexFingerprintField("request", []string{"X-Client-Request-Id"}, []string{"x-client-request-id", "client_request_id"}, []string{"x-client-request-id", "client_request_id"}, "thread", "device preserves supplied correlations, with a task-local override on an unambiguous child; session/full use external T, never the internal execution key"),
	newCodexFingerprintApplicationField("user-agent", "User-Agent"),
	newCodexFingerprintApplicationField("originator", "Originator"),
	newCodexFingerprintApplicationField("version", "Version"),
}

func newCodexFingerprintApplicationField(kind, header string) fingerprintRule {
	return fingerprintRule{CodexFingerprintField: CodexFingerprintField{
		Kind: kind, Headers: []string{header}, Capability: "enabled",
		CarrierPolicy:  "HTTP and WebSocket handshake headers only; no inferred body aliases",
		SupplementRule: "set the versioned application profile; explicit auth/model header overrides remain final",
		SourcePriority: CodexFingerprintApplicationProfile,
		Tests:          []string{"TestCodexFingerprintHTTPModesAndSourceProtocols", "TestCodexFingerprintHTTPPayloadAndAuthHeadersStayFinal"},
	}}
}

func newCodexFingerprintField(kind string, headers, metadata, embedded []string, capability, priority string) fingerprintRule {
	paths := make([]string, len(metadata))
	for i, name := range metadata {
		paths[i] = "client_metadata." + name
	}
	return fingerprintRule{paths: paths, CodexFingerprintField: CodexFingerprintField{
		Kind: kind, Headers: headers, Metadata: metadata, Embedded: embedded, Capability: capability,
		CarrierPolicy:  "headers; Responses client_metadata; existing endpoint-permitted metadata and embedded objects; no recursive business traversal",
		SupplementRule: "add first canonical carrier and update present aliases; embedded request correlations update existing carriers only; session adds both header aliases; do not create absent embedded objects; explicit auth/model/payload overrides remain final",
		SourcePriority: priority,
		Tests:          []string{"TestCodexFingerprintHTTPModesAndSourceProtocols", "TestCodexFingerprintHTTPPayloadAndAuthHeadersStayFinal", "TestCodexFingerprintDuplexCreatesAndSteerUseCorrectTurn"},
	}}
}

// CodexFingerprintFields returns a detached registry for documentation tools.
func CodexFingerprintFields() []CodexFingerprintField {
	result := make([]CodexFingerprintField, len(codexFingerprintFields))
	for i, f := range codexFingerprintFields {
		f.Headers = append([]string(nil), f.Headers...)
		f.Metadata = append([]string(nil), f.Metadata...)
		f.Embedded = append([]string(nil), f.Embedded...)
		f.Tests = append([]string(nil), f.Tests...)
		result[i] = f.CodexFingerprintField
	}
	return result
}

// CodexFingerprintInput holds the original source decision, before translation.
// Spelling and transport aliases do not become identity salts.
type CodexFingerprintInput struct {
	Session, Thread                                       string
	ChildSession, ChildThread                             string
	childWindow, childRequest                             string
	SessionSource, ThreadSource                           string
	WindowHeader, RequestHeader                           bool
	SessionConflict, ThreadConflict                       bool
	MetadataState, HeaderEmbeddedState, BodyEmbeddedState string
	CacheSource                                           string
	Window, Request                                       string
	// Turn records the first observed source for diagnostics. Device projection
	// resolves each object independently, including frames on a pinned socket.
	Turn string
}

// CodexFingerprintSnapshot is a value-only immutable turn snapshot. It contains
// no seed or token and never replaces the internal execution session identity.
type CodexFingerprintSnapshot struct {
	CredentialID, Generation                    string
	Mode                                        config.CodexFingerprintMode
	Installation, Session, Thread, Window, Turn string
	StartedAtUnixMS                             int64
	ApplicationProfile                          string
	Source                                      CodexFingerprintInput
	ParentTurn                                  string
	IdentityProfile, Namespace, Caller, Account string
}

// CodexFingerprintInputError rejects ambiguous managed identity carriers before
// they can leave the gateway, without cooling or rotating the credential.
type CodexFingerprintInputError struct{ message string }

func (e *CodexFingerprintInputError) Error() string         { return e.message }
func (e *CodexFingerprintInputError) StatusCode() int       { return http.StatusBadRequest }
func (e *CodexFingerprintInputError) IsRequestScoped() bool { return true }

type codexFingerprintSnapshotKey struct{}
type codexFingerprintContextSnapshot struct {
	snapshot  *CodexFingerprintSnapshot
	operation *cliproxyexecutor.CodexFingerprintOperation
}
type codexFingerprintSuboperationKey struct{}
type codexFingerprintParentTurnKey struct{}
type codexFingerprintParentSnapshotKey struct{}

// WithCodexFingerprintSuboperation gives a genuine internal generation its own
// retry-stable turn while retaining its parent's request-owned operation scope.
func WithCodexFingerprintSuboperation(ctx context.Context, name string) context.Context {
	parent := fingerprintView(ctx)
	if parent == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, codexFingerprintParentTurnKey{}, parent.Turn)
	ctx = context.WithValue(ctx, codexFingerprintParentSnapshotKey{}, parent)
	ctx = WithCodexFingerprintSnapshot(ctx, nil)
	ctx = context.WithValue(ctx, codexFingerprintConnectionPinKey{}, false)
	return context.WithValue(ctx, codexFingerprintSuboperationKey{}, name+"\x00"+parent.Turn)
}

// NewCodexFingerprintTurn starts a new explicit WS create on an existing socket.
func NewCodexFingerprintTurn(ctx context.Context) context.Context {
	if fingerprintView(ctx) == nil {
		return ctx
	}
	ctx = cliproxyexecutor.WithCodexFingerprintOperation(ctx, &cliproxyexecutor.CodexFingerprintOperation{})
	return clearCodexFingerprintOperationState(ctx)
}

func clearCodexFingerprintOperationState(ctx context.Context) context.Context {
	ctx = WithCodexFingerprintSnapshot(ctx, nil)
	ctx = context.WithValue(ctx, codexFingerprintConnectionPinKey{}, false)
	ctx = context.WithValue(ctx, codexFingerprintSuboperationKey{}, "")
	ctx = context.WithValue(ctx, codexFingerprintParentTurnKey{}, "")
	return context.WithValue(ctx, codexFingerprintParentSnapshotKey{}, (*CodexFingerprintSnapshot)(nil))
}

func WithCodexFingerprintSnapshot(ctx context.Context, snapshot *CodexFingerprintSnapshot) context.Context {
	if snapshot != nil {
		copied := *snapshot
		snapshot = &copied
	}
	return withFingerprintView(ctx, snapshot)
}

// Only publish snapshots whose contents are frozen for the operation's lifetime.
func withFingerprintView(ctx context.Context, snapshot *CodexFingerprintSnapshot) context.Context {
	return context.WithValue(ctx, codexFingerprintSnapshotKey{}, codexFingerprintContextSnapshot{
		snapshot: snapshot, operation: cliproxyexecutor.CodexFingerprintOperationFromContext(ctx),
	})
}

// CodexFingerprintFromContext gives callers their own copy, including the source.
func CodexFingerprintFromContext(ctx context.Context) *CodexFingerprintSnapshot {
	s := fingerprintView(ctx)
	if s == nil {
		return nil
	}
	detached := *s
	return &detached
}

// fingerprintView is read-only. Never expose or mutate a published snapshot.
func fingerprintView(ctx context.Context) *CodexFingerprintSnapshot {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(codexFingerprintSnapshotKey{}).(codexFingerprintContextSnapshot)
	if state.snapshot == nil || state.operation != cliproxyexecutor.CodexFingerprintOperationFromContext(ctx) {
		return nil
	}
	return state.snapshot
}

func firstNonemptyFingerprintHeader(headers http.Header, name string) string {
	return fingerprintHeaderValue(headers, name, true)
}

func firstFingerprintHeader(headers http.Header, name string) string {
	return fingerprintHeaderValue(headers, name, false)
}

func fingerprintHeaderValue(headers http.Header, name string, skipBlank bool) string {
	for values := range fingerprintHeaderValues(headers, http.CanonicalHeaderKey(name)) {
		for _, value := range values {
			if value = strings.TrimSpace(value); value != "" || !skipBlank {
				return value
			}
		}
		if !skipBlank {
			return ""
		}
	}
	return ""
}

// SDK callers can populate multiple spellings directly. Read the canonical
// key first, then other spellings in lexical order without reordering values.
func fingerprintHeaderValues(headers http.Header, canonical string) iter.Seq[[]string] {
	return func(yield func([]string) bool) {
		if values, ok := headers[canonical]; ok && !yield(values) {
			return
		}
		var keys []string
		for key := range headers {
			if key != canonical && strings.EqualFold(key, canonical) {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			if !yield(headers[key]) {
				return
			}
		}
	}
}

func fingerprintString(value ojson.Result) string {
	if value.Type != ojson.String {
		return ""
	}
	return strings.TrimSpace(value.String())
}

// DeriveCodexFingerprintID uses the v1 length-delimited HMAC domain. Its UUID
// version bits are a compatibility shape, not a claim of random UUIDv4 entropy.
func DeriveCodexFingerprintID(seed uuid.UUID, kind string, values ...string) string {
	ids := fingerprintIDs{seed: seed}
	return ids.derive(kind, values...)
}

// Copy the truncated digest before the workspace is reused for the next ID.
func codexFingerprintUUID(digest []byte) string {
	var id uuid.UUID
	copy(id[:], digest)
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id.String()
}

// NewCodexFingerprintSnapshot accepts injectable time and randomness. UUIDv7
// and the metadata timestamp use exactly the same clock sample.
func NewCodexFingerprintSnapshot(settings cliproxyauth.CodexFingerprintSettings, credentialID string, input CodexFingerprintInput, now func() time.Time, random io.Reader) (*CodexFingerprintSnapshot, error) {
	return newCodexFingerprintSnapshot(settings, credentialID, input, nil, now, random)
}

func newCodexFingerprintSnapshot(settings cliproxyauth.CodexFingerprintSettings, credentialID string, input CodexFingerprintInput, owner *fingerprintOwner, now func() time.Time, random io.Reader) (*CodexFingerprintSnapshot, error) {
	if settings.Mode == "" || settings.Mode == config.CodexFingerprintOff {
		return nil, nil
	}
	if now == nil {
		now = time.Now
	}
	if random == nil {
		random = rand.Reader
	}
	s := &CodexFingerprintSnapshot{CredentialID: credentialID, Generation: settings.Generation, Mode: settings.Mode, Source: input,
		ApplicationProfile: CodexFingerprintApplicationProfile}
	ids := fingerprintIDs{seed: settings.Seed}
	s.Installation = settings.InstallationID
	if s.Installation == "" {
		s.Installation = ids.derive("installation")
	}
	capabilities := settings.Mode.Capabilities()
	if capabilities.Session {
		s.Session = ids.derive("session")
		s.Thread = s.Session
	}
	if owner != nil {
		s.IdentityProfile = settings.IdentityProfile
	}
	if s.isolated() {
		owner.bind(s, settings, &ids)
	} else if capabilities.Session && !capabilities.CollapseThread {
		if input.Thread != "" {
			s.Thread = ids.derive("thread", input.Session, input.Thread)
		} else if input.Session != "" {
			s.Thread = ids.derive("thread", input.Session)
		}
	}
	if !capabilities.Session {
		return s, nil
	}
	s.Window = s.Thread + ":0"
	if errTurn := assignCodexFingerprintTurn(s, now, random); errTurn != nil {
		return nil, errTurn
	}
	return s, nil
}

// PrepareCodexFingerprint gates before touching original carriers or randomness.
// An operation registry is supplied by the credential execution lifecycle, so
// retrying a selected credential cannot roll the turn identity again.
func PrepareCodexFingerprint(ctx context.Context, cfg *config.Config, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (context.Context, error) {
	operation := cliproxyexecutor.CodexFingerprintOperationFromContext(ctx)
	if ctx != nil {
		if state, ok := ctx.Value(codexFingerprintSnapshotKey{}).(codexFingerprintContextSnapshot); ok && state.operation != operation {
			// An explicit new operation cannot inherit a turn, child association,
			// or live-connection pin owned by the caller's previous operation.
			ctx = clearCodexFingerprintOperationState(ctx)
		}
	}
	if pinned, ok := pinnedCodexFingerprintTurn(ctx); ok {
		if pinned != nil && (auth == nil || auth.ID != pinned.CredentialID || !cliproxyauth.IsCodexFingerprintOAuth(auth)) {
			return ctx, fmt.Errorf("codex fingerprint: connection identity belongs to a different OAuth credential")
		}
		return withFingerprintView(ctx, pinned), nil
	}
	var owner fingerprintOwner
	var suboperation, scopedKey string
	// Retry lookup precedes current configuration. A hot switch is visible to
	// new operations only. An ordinary off request has no operation registry.
	if operation != nil && cliproxyauth.IsCodexFingerprintOAuth(auth) {
		owner = newFingerprintOwner(auth, APIKeyFromContext(ctx))
		suboperation, _ = ctx.Value(codexFingerprintSuboperationKey{}).(string)
		baseKey := auth.ID + "\x00" + suboperation
		scopedKey = owner.key(baseKey)
		value, ok := operation.Load(scopedKey)
		if !ok {
			value, ok = operation.Load(baseKey)
		}
		if ok {
			previous := value.(*CodexFingerprintSnapshot)
			if owner.matches(previous) {
				return withFingerprintView(ctx, previous), nil
			}
		}
	}
	if childCtx, handled, errChild := prepareCodexFingerprintSuboperation(ctx, auth, owner); handled {
		return childCtx, errChild
	}
	settings, err := cliproxyauth.ResolveCodexFingerprint(cfg, auth)
	if err != nil {
		return ctx, err
	}
	if settings.Mode == "" || settings.Mode == config.CodexFingerprintOff {
		if fingerprintView(ctx) != nil {
			ctx = WithCodexFingerprintSnapshot(ctx, nil)
		}
		return ctx, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if settings.IdentityProfile == CodexFingerprintIdentityProfile && owner.account == "" {
		owner = newFingerprintOwner(auth, APIKeyFromContext(ctx))
	}
	if s := fingerprintView(ctx); s != nil && s.CredentialID == auth.ID && s.Generation == settings.Generation && s.Mode == settings.Mode && s.IdentityProfile == settings.IdentityProfile && owner.matches(s) {
		return ctx, nil
	}
	body := opts.OriginalRequest
	if len(body) == 0 {
		body = req.Payload
	}
	// The public WebSocket handler uses its connection owner as the execution
	// ID for routing. Only an independently supplied ID can be a logical source.
	socketOwner := cliproxyexecutor.DownstreamWebsocketSessionID(ctx)
	logical := metadataString(opts.Metadata, cliproxyexecutor.ExecutionSessionMetadataKey)
	if logical == "" || logical == socketOwner {
		logical = metadataString(req.Metadata, cliproxyexecutor.ExecutionSessionMetadataKey)
	}
	if logical == socketOwner {
		logical = ""
	}
	if scope, ok := ClaudeCodeExecutionScope(ctx, body, opts.Headers); ok {
		logical = scope
	}
	input, errInput := CaptureCodexFingerprintInput(opts.Headers, body, logical, settings.IdentityProfile == CodexFingerprintIdentityProfile)
	if errInput != nil {
		return ctx, errInput
	}
	if input.CacheSource == "absent" {
		_, hasClaudeScope := ClaudeCodeExecutionScope(ctx, req.Payload, opts.Headers)
		if opts.SourceFormat.String() == "claude" && hasClaudeScope {
			input.CacheSource = "gateway-session-default"
		} else if source := codexExecutionCacheSource(ctx, req.Metadata); source != "" {
			input.CacheSource = source
		} else if ProviderSessionUUID("codex", req.Metadata) != "" {
			input.CacheSource = "gateway-derived-default"
		} else if opts.SourceFormat.String() == "openai" && APIKeyFromContext(ctx) != "" {
			input.CacheSource = "http-caller-default-available"
		} else if metadataString(req.Metadata, cliproxyexecutor.ParentSessionIDMetadataKey) != "" {
			input.CacheSource = "unproven-parent-context"
		}
	}
	if operation != nil && settings.IdentityProfile != CodexFingerprintIdentityProfile {
		scopedKey = auth.ID + "\x00" + suboperation
	}
	value, errSnapshot := operation.LoadOrCreate(scopedKey, func() (any, error) {
		snapshot, errCreate := newCodexFingerprintSnapshot(settings, auth.ID, input, &owner, nil, nil)
		if errCreate != nil {
			return nil, errCreate
		}
		snapshot.ParentTurn, _ = ctx.Value(codexFingerprintParentTurnKey{}).(string)
		return snapshot, nil
	})
	if errSnapshot != nil {
		return ctx, errSnapshot
	}
	return withFingerprintView(ctx, value.(*CodexFingerprintSnapshot)), nil
}

func codexExecutionCacheSource(ctx context.Context, metadata map[string]any) string {
	executionID := metadataString(metadata, cliproxyexecutor.ExecutionSessionMetadataKey)
	if executionID == "" {
		return ""
	}
	if executionID == cliproxyexecutor.DownstreamWebsocketSessionID(ctx) {
		return "gateway-socket-default"
	}
	return "gateway-session-default"
}

// CodexFingerprintLogicalCacheDefault applies only at the point where a cache
// key has just been derived from execution metadata. A socket owner or content
// fallback keeps its own cache namespace.
func CodexFingerprintLogicalCacheDefault(ctx context.Context, metadata map[string]any) bool {
	return codexExecutionCacheSource(ctx, metadata) == "gateway-session-default"
}

// ApplyCodexFingerprintBody operates before the user payload barrier. SIWC,
// compact and direct image contracts may forbid synthesizing client_metadata;
// callers explicitly choose whether the endpoint allows its creation.
func ApplyCodexFingerprintBody(ctx context.Context, doc *ojson.Doc, createMetadata bool, automaticSessionCache bool) error {
	s := fingerprintView(ctx)
	if s == nil || doc == nil {
		return nil
	}
	if s.isolated() {
		// Root aliases are input-only. Responses carries them in client_metadata;
		// restricted endpoints must not gain a new identity object.
		for _, name := range []string{"session_id", "session-id", "thread_id", "thread-id"} {
			if doc.Get(name).Exists() {
				if err := doc.Delete(name); err != nil {
					return err
				}
			}
		}
		if s.Mode == config.CodexFingerprintDevice && s.Source.ChildSession != "" {
			// Only the body belongs to this child. The transport and cache
			// still use the parent's immutable snapshot.
			child := *s
			child.Source.Session = s.Source.ChildSession
			child.Source.Thread = s.Source.taskThread()
			if s.Source.childWindow != "" {
				child.Source.Window = s.Source.childWindow
			}
			if s.Source.childRequest != "" {
				child.Source.Request = s.Source.childRequest
			}
			s = &child
		}
	}
	metadata := doc.Get("client_metadata")
	if err := validateFingerprintObject(metadata.Raw); err != nil {
		return err
	}
	if createMetadata || metadata.Exists() {
		if !metadata.IsObject() {
			if !createMetadata {
				return applyCodexFingerprintAutomaticCache(doc, s, automaticSessionCache)
			}
			if err := doc.SetRaw("client_metadata", "{}"); err != nil {
				return err
			}
		}
		if s.isolated() && s.Mode == config.CodexFingerprintDevice && createMetadata {
			// Relocate existing identity signals when ordinary HTTP omits their
			// legacy header carriers. No missing session or turn is invented.
			src := s.Source
			for _, carrier := range []struct {
				name, alias, value string
				migrate            bool
			}{
				{"session_id", "session-id", src.Session, src.SessionSource == "header:session-id" || src.SessionSource == "header:session_id" || src.SessionSource == "body:session_id" || src.SessionSource == "body:session-id"},
				{"thread_id", "thread-id", src.Thread, src.ThreadSource == "header:thread-id" || src.ThreadSource == "header:thread_id" || src.ThreadSource == "body:thread_id" || src.ThreadSource == "body:thread-id"},
				{"x-codex-window-id", "window_id", src.Window, src.WindowHeader},
				{"x-client-request-id", "client_request_id", src.Request, src.RequestHeader},
			} {
				if carrier.migrate && carrier.value != "" && !doc.Get("client_metadata."+carrier.name).Exists() && !doc.Get("client_metadata."+carrier.alias).Exists() {
					if err := doc.Set("client_metadata."+carrier.name, carrier.value); err != nil {
						return err
					}
				}
			}
		}
		if err := applyFingerprintObject(doc, s, false, createMetadata); err != nil {
			return err
		}
		embedded := doc.Get("client_metadata.x-codex-turn-metadata")
		if embedded.Exists() {
			raw := embedded.String()
			if embedded.Type != ojson.String {
				raw = ""
			}
			encoded, err := rewriteFingerprintEmbedded(raw, s)
			if err != nil {
				return err
			}
			if errSet := doc.Set("client_metadata.x-codex-turn-metadata", encoded); errSet != nil {
				return errSet
			}
		}
	}
	return applyCodexFingerprintAutomaticCache(doc, s, automaticSessionCache)
}

func applyCodexFingerprintAutomaticCache(doc *ojson.Doc, snapshot *CodexFingerprintSnapshot, automatic bool) error {
	if automatic && snapshot.Session != "" && !snapshot.isolated() {
		return doc.Set("prompt_cache_key", snapshot.Session)
	}
	if snapshot.isolated() {
		value := doc.Get("prompt_cache_key")
		if value.Type == ojson.String && strings.TrimSpace(value.Str) != "" {
			return doc.Set("prompt_cache_key", snapshot.namespaceValue("prompt-cache", value.Str))
		}
	}
	return nil
}

func (s *CodexFingerprintSnapshot) fieldValue(kind string) (string, bool) {
	switch kind {
	case "installation":
		return s.Installation, true
	case "session":
		return s.Session, s.Session != ""
	case "thread", "request":
		return s.Thread, s.Thread != ""
	case "window":
		return s.Window, s.Window != ""
	case "turn":
		return s.Turn, s.Turn != ""
	case "user-agent":
		return CodexFingerprintUserAgent, true
	case "originator":
		return "codex-tui", true
	case "version":
		return "0.154.0", true
	}
	return "", false
}

func applyFingerprintObject(doc *ojson.Doc, snapshot *CodexFingerprintSnapshot, embedded, supplement bool) error {
	if err := applyCodexDeviceNamespace(doc, snapshot, embedded, supplement); err != nil {
		return err
	}
	for i := range codexFingerprintFields {
		field := &codexFingerprintFields[i]
		names := field.objectPaths(embedded)
		if len(names) == 0 {
			continue
		}
		var value any
		if field.Kind == "time" {
			if snapshot.Turn == "" {
				continue
			}
			value = snapshot.StartedAtUnixMS
		} else {
			text, enabled := snapshot.fieldValue(field.Kind)
			if !enabled {
				continue
			}
			value = text
		}
		for n, path := range names {
			canonical := supplement && n == 0 && !(embedded && field.Kind == "request")
			if canonical || doc.Get(path).Exists() {
				if err := doc.Set(path, value); err != nil {
					return fmt.Errorf("codex fingerprint: set %s: %w", path, err)
				}
			}
		}
	}
	return nil
}

func rewriteFingerprintEmbedded(raw string, snapshot *CodexFingerprintSnapshot) (string, error) {
	root := ojson.Parse(raw)
	if !root.IsObject() || !ojson.Valid(raw) {
		raw = "{}"
	} else if err := readIdentityObject(root, &fingerprintCarriers{}); err != nil {
		return "", err
	}
	doc := ojson.NewDocString(raw)
	if err := applyFingerprintObject(doc, snapshot, true, true); err != nil {
		return "", err
	}
	return asciiFingerprintJSON(doc.String())
}

// HTTP header JSON uses ASCII JSON escapes, preserving Unicode without an
// invalid header byte or a CR/LF injection opportunity.
func asciiFingerprintJSON(raw string) (string, error) {
	var compact bytes.Buffer
	if errCompact := json.Compact(&compact, []byte(raw)); errCompact != nil {
		return "", fmt.Errorf("codex fingerprint: encode embedded header JSON: %w", errCompact)
	}
	data := compact.String()
	// Compact JSON already escapes C0 controls. Only DEL and non-ASCII
	// characters require a second encoding pass for the HTTP header.
	first := strings.IndexFunc(data, func(r rune) bool { return r >= 0x7f })
	if first < 0 {
		return data, nil
	}
	var out strings.Builder
	// Count only the suffix. Leave the fast path and existing JSON escapes alone.
	size := first
	for _, r := range data[first:] {
		switch {
		case r < 0x7f:
			size++
		case r <= 0xffff:
			size += 6
		default:
			size += 12
		}
	}
	out.Grow(size)
	out.WriteString(data[:first])
	for _, r := range data[first:] {
		if r < 0x7f {
			out.WriteByte(byte(r))
			continue
		}
		if r > 0xffff {
			hi, lo := utf16.EncodeRune(r)
			writeFingerprintEscape(&out, hi)
			r = lo
		}
		writeFingerprintEscape(&out, r)
	}
	return out.String(), nil
}

// Each JSON Unicode escape encodes exactly one UTF-16 code unit.
func writeFingerprintEscape(out *strings.Builder, u rune) {
	const digits = "0123456789abcdef"
	escape := [6]byte{'\\', 'u', digits[u>>12], digits[(u>>8)&15], digits[(u>>4)&15], digits[u&15]}
	out.Write(escape[:])
}

// ApplyCodexFingerprintHeaders runs after legacy cloaking and before explicit
// auth/model overrides. It returns errors instead of silently downgrading.
func ApplyCodexFingerprintHeaders(ctx context.Context, headers http.Header) error {
	s := fingerprintView(ctx)
	if s == nil {
		return nil
	}
	if s.isolated() {
		if s.Mode == config.CodexFingerprintDevice {
			ids := namespaceIDs{snapshot: s}
			associationRaw := firstFingerprintHeader(headers, "Session_id")
			for _, field := range codexFingerprintFields {
				if field.Kind == "installation" || field.Capability == "enabled" {
					continue
				}
				for _, name := range field.Headers {
					if fingerprintHasHeader(headers, name) {
						value := firstNonemptyFingerprintHeader(headers, name)
						if strings.EqualFold(name, "session_id") {
							value = associationRaw
						}
						if value != "" {
							value = ids.deviceValue(field.Kind, value)
						}
						setFingerprintHeader(headers, name, value)
					}
				}
			}
			if associationRaw != "" {
				setFingerprintHeader(headers, "session_id", s.association(associationRaw))
			}
		}
		if fingerprintHasHeader(headers, "conversation_id") {
			raw := firstFingerprintHeader(headers, "Conversation_id")
			setFingerprintHeader(headers, "conversation_id", s.association(raw))
		}
	}
	for _, f := range codexFingerprintFields {
		value, enabled := s.fieldValue(f.Kind)
		if !enabled {
			continue
		}
		for i, name := range f.Headers {
			if i == 0 || fingerprintHasHeader(headers, name) || f.Kind == "session" {
				setFingerprintHeader(headers, name, value)
			}
		}
	}
	if fingerprintHasHeader(headers, "X-Codex-Turn-Metadata") {
		first := firstFingerprintHeader
		if s.isolated() {
			first = firstNonemptyFingerprintHeader
		}
		raw, err := rewriteFingerprintEmbedded(first(headers, "X-Codex-Turn-Metadata"), s)
		if err != nil {
			return err
		}
		setFingerprintHeader(headers, "X-Codex-Turn-Metadata", raw)
	}
	return nil
}

func fingerprintHasHeader(headers http.Header, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func setFingerprintHeader(headers http.Header, name, value string) {
	for key := range headers {
		if strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
	headers[http.CanonicalHeaderKey(name)] = []string{value}
}

// MarshalCodexFingerprintSnapshot excludes private identity material by design.
func MarshalCodexFingerprintSnapshot(snapshot CodexFingerprintSnapshot) ([]byte, error) {
	return json.Marshal(snapshot)
}

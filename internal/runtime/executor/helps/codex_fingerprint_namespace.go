package helps

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const CodexFingerprintIdentityProfile = "isolated-v2"

// The workspace and key live only during preparation of a single snapshot.
type fingerprintIDs struct {
	seed uuid.UUID
	mac  hash.Hash
	buf  []byte
}

func (ids *fingerprintIDs) derive(kind string, values ...string) string {
	if ids.mac == nil {
		ids.mac = hmac.New(sha256.New, ids.seed[:])
		ids.buf = make([]byte, 0, 256)
	} else {
		ids.mac.Reset()
	}
	ids.buf = append(ids.buf[:0], "cliproxyapi:codex-fingerprint:v1\x00"...)
	ids.buf = appendCodexIdentityParts(ids.buf, kind)
	ids.buf = appendCodexIdentityParts(ids.buf, values...)
	_, _ = ids.mac.Write(ids.buf)
	return codexFingerprintUUID(ids.mac.Sum(ids.buf[:0]))
}

func appendCodexIdentityParts(dst []byte, parts ...string) []byte {
	for _, part := range parts {
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(part)))
		dst = append(dst, part...)
	}
	return dst
}

func codexIdentityDigest(parts ...string) [32]byte {
	var buf [128]byte
	return sha256.Sum256(appendCodexIdentityParts(buf[:0], parts...))
}

// The lookup owner excludes token material and local credential IDs. The
// namespace falls back to the seed only when both account claims are absent.
type fingerprintOwner struct {
	account, caller string
	needsSeed       bool
}

func fingerprintDigest(parts ...string) string {
	sum := codexIdentityDigest(parts...)
	return hex.EncodeToString(sum[:])
}

func newFingerprintOwner(auth *cliproxyauth.Auth, caller string) fingerprintOwner {
	account, _ := auth.Metadata["account_id"].(string)
	user, _ := auth.Metadata["chatgpt_user_id"].(string)
	account, user = strings.TrimSpace(account), strings.TrimSpace(user)
	return fingerprintOwner{
		account:   fingerprintDigest("cliproxyapi:codex-account:v2", account, user),
		caller:    fingerprintDigest("cliproxyapi:codex-caller:v2", caller),
		needsSeed: account == "" && user == "",
	}
}

func (o fingerprintOwner) matches(s *CodexFingerprintSnapshot) bool {
	return !s.isolated() || s.Account == o.account && s.Caller == o.caller
}

func (o fingerprintOwner) key(base string) string {
	return base + "\x00" + o.caller + "\x00" + o.account
}

func (o fingerprintOwner) bind(s *CodexFingerprintSnapshot, settings cliproxyauth.CodexFingerprintSettings, ids *fingerprintIDs) {
	s.Account, s.Caller, s.Namespace = o.account, o.caller, o.account
	if o.needsSeed {
		s.Namespace = fingerprintDigest("cliproxyapi:codex-account-seed:v2", settings.Seed.String())
	}
	if s.Mode == config.CodexFingerprintSession && (s.Source.Session != "" || s.Source.Thread != "") {
		if s.Source.ChildSession != "" {
			s.Thread = ids.derive("thread-fork-isolated-v2", s.Namespace, s.Caller, s.Source.Session, s.Source.ChildSession, s.Source.taskThread())
		} else {
			s.Thread = ids.derive("thread-isolated-v2", s.Namespace, s.Caller, s.Source.Session, s.Source.Thread)
		}
	}
}

func (s *CodexFingerprintSnapshot) isolated() bool {
	return s != nil && s.IdentityProfile == CodexFingerprintIdentityProfile
}

// A projection owns this workspace for just one object or header set. It is
// never shared across operations and never attached to a published snapshot.
type namespaceIDs struct {
	snapshot *CodexFingerprintSnapshot
	mac      hash.Hash
	buf      []byte
}

func (s *CodexFingerprintSnapshot) namespaceValue(kind, raw string) string {
	ids := namespaceIDs{snapshot: s}
	return ids.value(kind, raw)
}

// Preserve the account, caller and kind domains on every reset. The UUID is
// detached from the scratch space before the next derivation.
func (ids *namespaceIDs) value(kind, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if ids.mac == nil {
		key, _ := hex.DecodeString(ids.snapshot.Namespace)
		ids.mac = hmac.New(sha256.New, key)
		ids.buf = make([]byte, 0, 128+len(raw))
	} else {
		ids.mac.Reset()
	}
	ids.buf = appendCodexIdentityParts(ids.buf[:0], "cliproxyapi:codex-namespace:v2", ids.snapshot.Caller, kind, raw)
	_, _ = ids.mac.Write(ids.buf)
	return codexFingerprintUUID(ids.mac.Sum(ids.buf[:0]))
}

func (s *CodexFingerprintSnapshot) association(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	key, _ := hex.DecodeString(s.Namespace)
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(appendCodexIdentityParts(make([]byte, 0, 128+len(raw)), "cliproxyapi:codex-upstream-association:v2", s.Caller, strings.TrimSpace(raw)))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// Each turn carrier keeps its own source. A parent handshake turn must not
// replace a child turn found in the current request body.
func (ids *namespaceIDs) deviceValue(kind, raw string) string {
	s := ids.snapshot
	switch kind {
	case "session":
		if s.Source.Session != "" {
			raw = s.Source.Session
		}
	case "thread":
		if s.Source.Thread != "" {
			raw = s.Source.Thread
		}
	case "window":
		if s.Source.Window != "" {
			raw = s.Source.Window
		}
	case "request":
		if s.Source.Request != "" {
			raw = s.Source.Request
		}
	}
	if kind == "window" && s.Source.Thread != "" && strings.TrimSpace(raw) == s.Source.Thread+":0" {
		return ids.value("thread", s.Source.Thread) + ":0"
	}
	return ids.value(kind, raw)
}

// Only declared identity objects are traversed. A malformed body slot must
// not suppress an unambiguous identity when ordinary HTTP drops its header.
func applyCodexDeviceNamespace(doc *ojson.Doc, s *CodexFingerprintSnapshot, embedded, supplement bool) error {
	if !s.isolated() || s.Mode != config.CodexFingerprintDevice {
		return nil
	}
	ids := namespaceIDs{snapshot: s}
	for i := range codexFingerprintFields {
		field := &codexFingerprintFields[i]
		if field.Kind == "installation" || field.Kind == "time" {
			continue
		}
		// Turn aliases use the first valid spelling within this object only.
		// Other fields may share a derivation only for an identical input.
		var previous, projected string
		for _, name := range field.objectPaths(embedded) {
			value := doc.Get(name)
			if !value.Exists() {
				continue
			}
			raw := fingerprintString(value)
			if raw == "" && supplement && !embedded {
				switch field.Kind {
				case "session":
					if !s.Source.SessionConflict && s.Source.SessionSource != "explicit-logical-session" {
						raw = s.Source.Session
					}
				case "thread":
					if !s.Source.ThreadConflict {
						raw = s.Source.Thread
					}
				}
			}
			if raw != "" {
				if projected == "" || (field.Kind != "turn" && raw != previous) {
					previous, projected = raw, ids.deviceValue(field.Kind, raw)
				}
				if err := doc.Set(name, projected); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Correlation is chosen at the existing cache-construction boundary, before
// final user payload rules. It is never recovered from rewritten output.
type codexFingerprintCorrelationKey struct{}

func WithCodexFingerprintCorrelation(ctx context.Context, raw string) context.Context {
	if !fingerprintView(ctx).isolated() {
		return ctx
	}
	return context.WithValue(ctx, codexFingerprintCorrelationKey{}, raw)
}

// Ordinary HTTP uses canonical association headers. WS and restricted endpoints
// keep their own carrier sets. Explicit operator headers are applied afterwards.
func ProjectCodexFingerprintHTTPHeaders(ctx context.Context, headers http.Header) {
	s := fingerprintView(ctx)
	if !s.isolated() {
		return
	}
	raw, _ := ctx.Value(codexFingerprintCorrelationKey{}).(string)
	if raw == "" {
		raw = s.Source.Session
	}
	if raw != "" {
		session := s.association(raw)
		setFingerprintHeader(headers, "conversation_id", session)
		if s.Session != "" {
			session = s.Session
		}
		setFingerprintHeader(headers, "session_id", session)
	}
	if s.Mode == config.CodexFingerprintDevice {
		if raw == "" {
			for key := range headers {
				if strings.EqualFold(key, "session_id") {
					delete(headers, key)
				}
			}
		}
		for _, name := range []string{"session-id", "thread-id", "thread_id", "x-client-request-id"} {
			for key := range headers {
				if strings.EqualFold(name, key) {
					delete(headers, key)
				}
			}
		}
	}
}

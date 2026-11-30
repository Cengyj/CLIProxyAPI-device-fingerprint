package helps

import (
	"crypto/sha256"
	"net/http"
	"net/textproto"
	"slices"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// CredentialSubject identifies the selected grant for internal state ownership.
// It remains stable through proven same-subject renewal, including a sparse refresh.
func (p CodexDevicePolicy) CredentialSubject() [sha256.Size]byte { return p.credentialSubject }

// IdentityForHandshake binds final authentication headers after administrator
// overrides. Controls have no handshake and continue to use Identity. Only
// digests are retained; normal selected-token renewal uses the subject guard,
// while opaque custom credentials cannot claim that same renewal contract.
func (p CodexDevicePolicy) IdentityForHandshake(doc *ojson.Doc, headers http.Header, selectedBearer string) CodexDeviceIdentity {
	identity := p.Identity(doc, headers)
	if !p.Enabled || headers == nil {
		return identity
	}
	// net/http writes case variants in key order and preserves each value
	// slice's order. Group the two independent fields in a fixed order.
	var authKeyBuf, accountKeyBuf [2]string
	authKeys, accountKeys := authKeyBuf[:0], accountKeyBuf[:0]
	for key := range headers {
		switch {
		case strings.EqualFold(key, "Authorization"):
			authKeys = append(authKeys, key)
		case strings.EqualFold(key, "ChatGPT-Account-ID"):
			accountKeys = append(accountKeys, key)
		}
	}
	slices.Sort(authKeys)
	slices.Sort(accountKeys)
	selectedBearer = strings.TrimSpace(selectedBearer)
	h := sha256.New()
	// A one-byte domain and a fixed-width digest preserve value boundaries
	// without serializing every digest byte as a JSON number.
	for _, key := range authKeys {
		for _, value := range headers[key] {
			kind, digest := p.handshakeAuthorization(value, selectedBearer)
			h.Write([]byte{kind})
			h.Write(digest[:])
		}
	}
	for _, key := range accountKeys {
		for _, value := range headers[key] {
			digest := sha256.Sum256([]byte(strings.TrimSpace(value)))
			h.Write([]byte{handshakeAccount})
			h.Write(digest[:])
		}
	}
	h.Sum(identity.handshakeAuth[:0])
	identity.hasHandshakeAuth = true
	if p.SessionMode() {
		identity.sessionHandshake = codexSessionHandshakeValues(headers)
	}
	return identity
}

const (
	handshakeAuthorizationRaw byte = iota + 1
	handshakeSelectedBearer
	handshakeJWTSubject
	handshakeAccount
)

func (p CodexDevicePolicy) handshakeAuthorization(value, selectedBearer string) (byte, [sha256.Size]byte) {
	const prefix = "Bearer "
	value = strings.TrimSpace(value)
	if len(value) >= len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
		bearer := strings.TrimSpace(value[len(prefix):])
		if strings.Contains(bearer, ".") {
			if subject, known := codexauth.ParseJWTSubject(bearer); known {
				encoded, _ := json.Marshal(subject)
				return handshakeJWTSubject, sha256.Sum256(encoded)
			}
		}
		if bearer == selectedBearer {
			return handshakeSelectedBearer, p.credentialSubject
		}
	}
	return handshakeAuthorizationRaw, sha256.Sum256([]byte(value))
}

// HandshakeHeaders keeps only the identity actually transmitted by a successful
// upgrade. The candidate already hashed final authentication; do not parse its
// bearer a second time. The first business frame binds its own body at write.
func (p CodexDevicePolicy) HandshakeHeaders(headers http.Header, candidate CodexDeviceIdentity) CodexDeviceIdentity {
	if candidate.values[0] == "" && candidate.values[1] == "" {
		return candidate
	}
	wire := p.Identity(nil, headers)
	wire.hasHandshakeAuth = candidate.hasHandshakeAuth
	wire.handshakeAuth = candidate.handshakeAuth
	wire.sessionHandshake = candidate.sessionHandshake
	return wire
}

// CompatibleHandshake checks a candidate handshake against the headers actually
// sent on a retained socket. A newly requested device header needs a new socket;
// it cannot be learned from a business frame that never transmits those headers.
// Missing candidate fields impose no new identity requirement.
func (i CodexDeviceIdentity) CompatibleHandshake(other CodexDeviceIdentity) bool {
	return i.Compatible(other) && i.hasRequestedHandshakeFields(other)
}

// AcceptsFirstFrame checks the captured 101 before any business frame starts.
// Final user rules may deliberately give the first body and handshake different
// IDs. A header requested by the candidate still had to be sent on the wire.
func (i CodexDeviceIdentity) AcceptsFirstFrame(other CodexDeviceIdentity) bool {
	if i.Enabled != other.Enabled || i.SIWC != other.SIWC || i.credentialSubject != other.credentialSubject {
		return false
	}
	if i.hasHandshakeAuth && other.hasHandshakeAuth && i.handshakeAuth != other.handshakeAuth {
		return false
	}
	return i.hasRequestedHandshakeFields(other) && i.sessionHandshake.matches(other.sessionHandshake, true)
}

func (i CodexDeviceIdentity) hasRequestedHandshakeFields(other CodexDeviceIdentity) bool {
	for field := 2; field < len(i.values); field++ {
		if other.values[field] != "" && i.values[field] != other.values[field] {
			return false
		}
	}
	return i.sessionHandshake.matches(other.sessionHandshake, false)
}

// An upgrade carries one set of headers for the lifetime of a socket. Only
// the first business frame represents its turn. Subsequent turns may compare
// the stable fields but must not bind a socket to a timestamp or turn ID.
type codexSessionHandshake struct {
	digest [9][sha256.Size]byte
}

func (h *codexSessionHandshake) matches(other *codexSessionHandshake, firstFrame bool) bool {
	if other == nil {
		return true
	} // device-only check, including controls
	fields := 7
	if firstFrame {
		fields = len(other.digest)
	}
	for i, v := range other.digest[:fields] {
		if v != ([sha256.Size]byte{}) && (h == nil || h.digest[i] != v) {
			return false
		}
	}
	return true
}

func codexSessionHandshakeValues(headers http.Header) *codexSessionHandshake {
	var values [9][]byte
	for i, name := range [...]string{"Session-Id", "Session_id", "Thread-Id", "X-Codex-Window-Id"} {
		for _, key := range codexHeaderKeys(headers, name) {
			for _, value := range headers[key] {
				values[i] = appendCodexSubjectField(values[i], textproto.TrimString(value))
			}
		}
	}
	for _, key := range codexHeaderKeys(headers, "X-Codex-Turn-Metadata") {
		for _, raw := range headers[key] {
			root := ojson.Parse(raw)
			if !root.IsObject() || !ojson.Valid(raw) {
				continue
			}
			root.ForEach(func(field, value ojson.Result) bool {
				for i, name := range [...]string{codexTurnSession, codexTurnThread, codexTurnWindow, codexTurnID, codexTurnStartedMS} {
					if field.Str == name {
						repr := "j:" + value.Raw
						if value.Type == ojson.String {
							repr = "s:" + value.Str
						}
						values[4+i] = appendCodexSubjectField(values[4+i], repr)
						break
					}
				}
				return true
			})
		}
	}
	var result *codexSessionHandshake
	for i, encoded := range values {
		if encoded != nil {
			if result == nil {
				result = new(codexSessionHandshake)
			}
			result.digest[i] = sha256.Sum256(encoded)
		}
	}
	return result
}

// ApplyHeadersFromSource preserves every caller turn-metadata value before the
// built-in rewrite. Other headers keep the executor's existing forwarding rules.
// Neither the caller map nor its slices are mutated. Administrator overrides
// must run after this method.
func (p CodexDevicePolicy) ApplyHeadersFromSource(target, source http.Header) {
	if !p.Enabled || target == nil {
		return
	}
	var keyBuffer [2]string
	keys := keyBuffer[:0]
	for key := range source {
		if strings.EqualFold(key, "X-Codex-Turn-Metadata") {
			keys = append(keys, key)
		}
	}
	if len(keys) > 0 {
		// Preserve each key's value order and make case-variant merging stable
		// across retries that rebuild headers from the same caller snapshot.
		slices.Sort(keys)
		var values []string
		if len(keys) == 1 && p.ID != "" {
			// ApplyHeaders below reads this slice and always replaces or drops it.
			values = source[keys[0]]
		} else {
			for _, key := range keys {
				values = append(values, source[key]...)
			}
		}
		for key := range target {
			if strings.EqualFold(key, "X-Codex-Turn-Metadata") {
				delete(target, key)
			}
		}
		target["X-Codex-Turn-Metadata"] = values
	}
	p.ApplyHeaders(target)
}

// CompatibleFrozenAuth checks the current subject and route against the frozen
// duplex handshake even after global or credential-level mode changes.
func (r *CodexDeviceResolver) CompatibleFrozenAuth(policy CodexDevicePolicy, auth *cliproxyauth.Auth, useSIWC bool, targetURL string) bool {
	if !policy.Enabled {
		return true
	}
	if !auth.IsActiveCodexFileCredential() || useSIWC != policy.SIWC {
		return false
	}
	current := r.resolveEnabled(auth, useSIWC, targetURL, policy.Mode)
	return current.Enabled && current.ID == policy.ID && current.credentialSubject == policy.credentialSubject && current.sessionID == policy.sessionID
}

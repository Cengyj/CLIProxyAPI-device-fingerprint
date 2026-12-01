package helps

import (
	"strings"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

// codexDeviceToken is local to one resolution of the selected grant. It never
// enters the recovery cache or a policy retained by a connection. Full claims
// and socket subjects have deliberately different acceptance rules: a malformed
// optional claim must not hide an otherwise usable socket subject.
type codexDeviceToken struct {
	raw    string
	parsed bool
	full   *codexauth.JWTClaims
	err    error
}

type codexDeviceTokens [2]codexDeviceToken

func codexDeviceGrantTokens(bearer, idToken string) codexDeviceTokens {
	return codexDeviceTokens{{raw: bearer}, {raw: strings.TrimSpace(idToken)}}
}

func (t *codexDeviceToken) claims() (*codexauth.JWTClaims, error) {
	if !t.parsed {
		t.full, t.err = codexauth.ParseJWTToken(t.raw)
		t.parsed = true
	}
	return t.full, t.err
}

func (t *codexDeviceTokens) parseClaims() {
	for i := range t {
		if strings.Contains(t[i].raw, ".") {
			_, _ = t[i].claims()
		}
	}
}

func (t *codexDeviceToken) subject() (codexauth.JWTSubject, bool) {
	if t.full != nil {
		c := t.full
		user := strings.TrimSpace(c.CodexAuthInfo.ChatgptUserID)
		if user == "" {
			user = strings.TrimSpace(c.CodexAuthInfo.UserID)
		}
		subject := codexauth.JWTSubject{Issuer: strings.TrimSpace(c.Iss), Subject: strings.TrimSpace(c.Sub), Account: strings.TrimSpace(c.CodexAuthInfo.ChatgptAccountID), User: user}
		return subject, subject.Subject != "" || subject.User != ""
	}
	if strings.Contains(t.raw, ".") {
		return codexauth.ParseJWTSubject(t.raw)
	}
	return codexauth.JWTSubject{}, false
}

// A complete selected bearer makes a consistent ID token redundant for the
// private digest. Plan evidence still uses both tokens independently.
func (t *codexDeviceTokens) socketSubjects() ([2]codexauth.JWTSubject, bool) {
	access, hasAccess := t[0].subject()
	id, hasID := t[1].subject()
	complete := access.Issuer != "" && access.Subject != "" && access.Account != "" && access.User != ""
	consistent := (id.Issuer == "" || id.Issuer == access.Issuer) &&
		(id.Subject == "" || id.Subject == access.Subject) &&
		(id.Account == "" || id.Account == access.Account) &&
		(id.User == "" || id.User == access.User)
	if complete && consistent {
		id = codexauth.JWTSubject{}
	}
	return [2]codexauth.JWTSubject{access, id}, hasAccess || hasID
}

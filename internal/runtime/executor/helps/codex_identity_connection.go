package helps

import (
	"errors"

	"github.com/google/uuid"
)

// CodexIdentityErrorStatus identifies validation failures without changing the
// classification of transport, authorization or cache-generation failures.
func CodexIdentityErrorStatus(err error) int {
	var validation *codexIdentityError
	if errors.As(err, &validation) {
		return validation.StatusCode()
	}
	return 0
}

// Internal ownership preserves UUID alias comparison. The wire derivation
// separately hashes the original trimmed spelling from each carrier.
func codexIdentityConnectionSession(raw string) string {
	if id, err := uuid.Parse(raw); err == nil {
		return id.String()
	}
	return raw
}

// MatchesConversation prevents steering from rebinding an existing handshake.
// Missing steering fields do not replace captured identities or authorize a new
// caller; caller and owner checks remain outside this wire comparison.
func (s *CodexIdentitySnapshot) MatchesConversation(other *CodexIdentitySnapshot) bool {
	if s.Binding() != other.Binding() {
		return false
	}
	if s == nil {
		return true
	}
	for _, kind := range []string{"session", "thread"} {
		if value := s.values[kind]; value != "" && value != other.values[kind] {
			return false
		}
	}
	return s.originalClientSession == other.originalClientSession
}

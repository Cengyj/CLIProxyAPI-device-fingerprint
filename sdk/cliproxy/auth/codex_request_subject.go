package auth

import (
	"context"
	"strings"
)

type codexRequestSubjectKey struct{}

// CodexRequestSubject is the immutable credential input at the beginning of one
// selected-credential cycle. Refresh retries retain it; a new selection replaces it.
// Capturing it performs no token parsing, derivation, or persistence.
type CodexRequestSubject struct {
	AuthID, AccountID, ChatgptUserID, AccessToken, IDToken string
}

func withCodexRequestSubject(ctx context.Context, auth *Auth) context.Context {
	if auth == nil || !strings.EqualFold(auth.Provider, "codex") {
		return ctx
	}
	str := func(key string) string { value, _ := auth.Metadata[key].(string); return value }
	account, user := CodexMetadataSubject(auth)
	baseline := &CodexRequestSubject{
		AuthID: auth.ID, AccountID: account, ChatgptUserID: user,
		AccessToken: str("access_token"), IDToken: str("id_token"),
	}
	return context.WithValue(ctx, codexRequestSubjectKey{}, baseline)
}

func CodexRequestSubjectFromContext(ctx context.Context) *CodexRequestSubject {
	if ctx == nil {
		return nil
	}
	baseline, _ := ctx.Value(codexRequestSubjectKey{}).(*CodexRequestSubject)
	return baseline
}

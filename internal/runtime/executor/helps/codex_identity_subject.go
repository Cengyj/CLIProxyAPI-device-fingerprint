package helps

import (
	"context"
	"strings"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// codexIdentitySubjectInputs captures only the scalar facts used by trusted
// subject resolution. It is not a grant fingerprint or a wire identity seed.
// Comparing values allows reuse within preparation without retaining mutable
// credentials, treating Auth.ID as a version, or borrowing a refresh baseline.
type codexIdentitySubjectInputs struct {
	credentialID, account, user string
	accessToken, idToken        string
}

func codexIdentityInputs(auth *coreauth.Auth) codexIdentitySubjectInputs {
	if auth == nil {
		return codexIdentitySubjectInputs{}
	}
	account, user := coreauth.CodexMetadataSubject(auth)
	accessToken, _ := auth.Metadata["access_token"].(string)
	idToken, _ := auth.Metadata["id_token"].(string)
	return codexIdentitySubjectInputs{
		credentialID: strings.TrimSpace(auth.ID), account: account, user: user,
		accessToken: strings.TrimSpace(accessToken), idToken: strings.TrimSpace(idToken),
	}
}

func codexIdentitySubject(auth *coreauth.Auth) ([]string, string) {
	return codexIdentityInputs(auth).resolve()
}

// resolvePrepared reuses parsing, never a purpose-specific owner or binding.
// Every caller supplies current inputs, including live WS credential lookups.
func (inputs codexIdentitySubjectInputs) resolvePrepared(ctx context.Context) ([]string, string) {
	if ctx != nil {
		if state, _ := ctx.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState); state != nil && state.inputs == inputs {
			return state.subject, state.reason
		}
	}
	return inputs.resolve()
}

func (inputs codexIdentitySubjectInputs) resolve() ([]string, string) {
	account, user := inputs.account, inputs.user
	var access, id *codexauth.JWTClaims
	if inputs.accessToken != "" {
		access, _ = codexauth.ParseJWTToken(inputs.accessToken)
	}
	if inputs.idToken != "" {
		id, _ = codexauth.ParseJWTToken(inputs.idToken)
	}
	for _, claims := range []*codexauth.JWTClaims{access, id} {
		if claims == nil {
			continue
		}
		candidate := strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID)
		if candidate == "" {
			continue
		}
		if account == "" {
			account = candidate
		} else if account != candidate {
			return nil, "subject_conflict"
		}
	}
	reason := "account_user"
	for _, claims := range []*codexauth.JWTClaims{access, id} {
		if claims == nil || strings.TrimSpace(claims.CodexAuthInfo.ChatgptAccountID) != account {
			continue
		}
		if candidate := strings.TrimSpace(claims.CodexAuthInfo.ChatgptUserID); candidate != "" {
			if user != "" && user != candidate {
				reason = "metadata_user_superseded"
			}
			user = candidate
			break
		}
	}
	if access != nil && id != nil && strings.TrimSpace(access.CodexAuthInfo.ChatgptUserID) != "" &&
		strings.TrimSpace(id.CodexAuthInfo.ChatgptUserID) != "" && strings.TrimSpace(access.CodexAuthInfo.ChatgptUserID) != strings.TrimSpace(id.CodexAuthInfo.ChatgptUserID) {
		reason = "id_user_superseded"
	}
	if account != "" {
		if user != "" {
			return []string{"account", account, "user", user}, reason
		}
		return []string{"account", account}, "account_only"
	}
	if inputs.credentialID != "" {
		return []string{"credential", inputs.credentialID}, "credential_only"
	}
	return nil, "missing_subject"
}

package codex

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
)

type refreshIdentityKey struct{}

// WithRefreshIdentity binds recovery to the subject observed before dispatch.
// The journal key remains grant-based: changing local identity must never allow
// a consumed refresh token to be sent again. Only digests enter the receipt.
func WithRefreshIdentity(ctx context.Context, metadata map[string]any) context.Context {
	return context.WithValue(ctx, refreshIdentityKey{}, refreshIdentity(metadata))
}

// WithSIWCRefreshIdentity uses the same selected bearer as SIWC dispatch,
// including its historical access alias. The caller's metadata remains owned
// by its credential snapshot; outer OAuth does not interpret this alias.
func WithSIWCRefreshIdentity(ctx context.Context, metadata map[string]any) context.Context {
	selected := make(map[string]any, len(metadata)+1)
	for key, value := range metadata {
		selected[key] = value
	}
	selected["access_token"] = SIWCAccessToken(metadata)
	return WithRefreshIdentity(ctx, selected)
}

func refreshIdentity(metadata map[string]any) map[string]string {
	values := make(map[string][]string)
	add := func(key, value string) { values[key] = append(values[key], "string:"+strings.TrimSpace(value)) }
	addClaim := func(key, value string) {
		if strings.TrimSpace(value) != "" {
			add(key, value)
		}
	}
	for _, key := range []string{"account_id", "chatgpt_user_id"} {
		if value, present := metadata[key]; present {
			text, ok := value.(string)
			if ok {
				add(key, text)
			} else {
				values[key] = append(values[key], "invalid-type")
			}
		}
	}
	for _, key := range []string{"id_token", "access_token"} {
		raw, _ := metadata[key].(string)
		if key == "id_token" {
			if _, present := metadata[key]; present {
				state := "present"
				if strings.TrimSpace(raw) == "" {
					state = "cleared"
				}
				add("id_token_state", state)
			}
		}
		claims, _ := ParseJWTSubject(raw)
		addClaim("issuer", claims.Issuer)
		addClaim("subject", claims.Subject)
		addClaim("account_id", claims.Account)
		addClaim("chatgpt_user_id", claims.User)
	}
	out := make(map[string]string, len(values))
	for key, candidates := range values {
		sort.Strings(candidates)
		unique := candidates[:0]
		for _, candidate := range candidates {
			if len(unique) == 0 || unique[len(unique)-1] != candidate {
				unique = append(unique, candidate)
			}
		}
		out[key] = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", unique))))
	}
	return out
}

func refreshIdentityFromContext(ctx context.Context) map[string]string {
	identity, _ := ctx.Value(refreshIdentityKey{}).(map[string]string)
	return identity
}

func refreshIdentityFlightKey(ctx context.Context) string {
	identity := refreshIdentityFromContext(ctx)
	if len(identity) == 0 {
		return ""
	}
	return fmt.Sprintf(":identity:%x", sha256.Sum256([]byte(fmt.Sprint(identity))))
}

func refreshIdentityCompatible(expected, recorded map[string]string) bool {
	for key, value := range expected {
		if previous := recorded[key]; previous != "" && previous != value {
			return false
		}
	}
	return true
}

// Sparse receipts retain dimensions already established by their predecessor.
// Present fields, including explicit clears and actual subject changes, replace
// their dimensions. Returned evidence does not authorize a different chain.
func advanceRefreshIdentity(previous map[string]string, metadata map[string]any) map[string]string {
	next := make(map[string]string, len(previous))
	for key, value := range previous {
		next[key] = value
	}
	for key, value := range refreshIdentity(metadata) {
		next[key] = value
	}
	return next
}

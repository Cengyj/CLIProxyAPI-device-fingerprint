package helps

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// PrepareCodexIdentityWebsocketHistory restores the un-repaired input and applies
// the public WS cache under the actual OAuth owner. Other request fields survive.
func PrepareCodexIdentityWebsocketHistory(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, req core.Request, opts core.Options, native ...bool) (context.Context, core.Request, core.Options, error) {
	prepare := core.WebsocketHistoryPreparationFromContext(ctx)
	if prepare == nil {
		return ctx, req, opts, nil
	}
	useSIWC := coreauth.IsCodexUseSIWCForRequest(ctx, auth, opts.Headers)
	mode, _ := CodexIdentityPolicy(cfg, auth, useSIWC)
	if mode == config.CodexConvergenceOff {
		core.ResetWebsocketHistoryPreparation(ctx)
		return ctx, req, opts, nil
	}
	ctx = WithCodexIdentityOwner(ctx, cfg, auth, useSIWC)
	state, _ := ctx.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState)
	subject := state.historySubject
	owner := ""
	if len(subject) > 0 {
		caller, _ := opts.Metadata[core.CallerScopeMetadataKey].(string)
		if opts.WebsocketCallerScope != nil {
			caller = *opts.WebsocketCallerScope
		}
		digest := codexIdentityDigest(subject, "websocket-history-owner", caller)
		owner = hex.EncodeToString(digest[:])
	}
	nativePassthrough := mode != config.CodexConvergenceOff && len(native) > 0 && native[0]
	payload, errPrepare := prepare(owner, req.Payload, nativePassthrough)
	if errPrepare != nil {
		return ctx, req, opts, errPrepare
	}
	req.Payload = payload
	opts.OriginalRequest = payload
	return core.WithWebsocketHistoryPreparation(ctx, nil), req, opts, nil
}

// ApplyCodexIdentityHistoryBoundaryDoc removes credential-bound original history
// before replay insertion and user payload rules when the manager changes auth.
// A response pointer cannot prove that the accompanying input is self-contained.
func ApplyCodexIdentityHistoryBoundaryDoc(ctx context.Context, cfg *config.Config, auth *coreauth.Auth, useSIWC bool, req core.Request, opts core.Options, doc *ojson.Doc) error {
	mode, _ := CodexIdentityPolicy(cfg, auth, useSIWC)
	if mode == config.CodexConvergenceOff || doc == nil {
		return nil
	}
	if baseline := coreauth.CodexRequestSubjectFromContext(ctx); baseline != nil && auth != nil && baseline.AuthID == auth.ID {
		str := func(key string) string { value, _ := auth.Metadata[key].(string); return value }
		account, user := coreauth.CodexMetadataSubject(auth)
		if baseline.AccountID != account || baseline.ChatgptUserID != user || baseline.AccessToken != str("access_token") || baseline.IDToken != str("id_token") {
			initial := &coreauth.Auth{ID: baseline.AuthID, Metadata: map[string]any{
				"account_id": baseline.AccountID, "chatgpt_user_id": baseline.ChatgptUserID,
				"access_token": baseline.AccessToken, "id_token": baseline.IDToken,
			}}
			before, _ := codexIdentitySubject(initial)
			var after []string
			if state, _ := ctx.Value(codexIdentityOwnerKey{}).(*codexIdentityOwnerState); state != nil && state.auth == auth {
				after = state.subject
			} else {
				after, _ = codexIdentitySubject(auth)
			}
			if !slices.Equal(before, after) && (codexIdentityHasCredentialHistory(doc) || codexIdentityAmbiguousHistory(req.Payload) || codexIdentityAmbiguousHistory(opts.OriginalRequest)) {
				return &codexIdentityError{"credential subject changed during refresh; resend full conversation input"}
			}
		}
	}
	failover, _ := opts.Metadata[core.CrossAccountFailoverMetadataKey].(bool)
	requestFailover, _ := req.Metadata[core.CrossAccountFailoverMetadataKey].(bool)
	if !failover && !requestFailover {
		return nil
	}
	if codexIdentityAmbiguousHistory(req.Payload) || codexIdentityAmbiguousHistory(opts.OriginalRequest) {
		return &codexIdentityError{"ambiguous history during credential failover; resend full conversation input"}
	}
	if strings.TrimSpace(doc.Get("previous_response_id").String()) != "" {
		return &codexIdentityError{"credential changed; resend full conversation input without previous_response_id"}
	}
	input := doc.Get("input")
	if !input.IsArray() {
		return nil
	}
	items := input.Array()
	removed := 0
	for index := len(items) - 1; index >= 0; index-- {
		item := items[index]
		if item.Get("type").String() != "reasoning" || !item.Get("encrypted_content").Exists() {
			continue
		}
		if errDelete := doc.Delete(fmt.Sprintf("input.%d", index)); errDelete != nil {
			return fmt.Errorf("remove foreign codex reasoning: %w", errDelete)
		}
		removed++
	}
	if removed > 0 {
		LogWithRequestID(ctx).WithField("identity_mode", mode).WithField("identity_reason", "credential_failover_history").Debug("removed credential-bound reasoning before replay")
	}
	return nil
}

func codexIdentityAmbiguousHistory(payload []byte) bool {
	inputCount, previousCount := 0, 0
	ambiguous := false
	ojson.ParseBytes(payload).ForEach(func(key, _ ojson.Result) bool {
		switch name := key.String(); {
		case strings.EqualFold(name, "input"):
			inputCount++
		case strings.EqualFold(name, "previous_response_id"):
			previousCount++
		}
		ambiguous = inputCount > 1 || previousCount > 1
		return !ambiguous
	})
	return ambiguous
}

func codexIdentityHasCredentialHistory(doc *ojson.Doc) bool {
	if strings.TrimSpace(doc.Get("previous_response_id").String()) != "" {
		return true
	}
	for _, item := range doc.Get("input").Array() {
		if item.Get("type").String() == "reasoning" && item.Get("encrypted_content").Exists() {
			return true
		}
	}
	return false
}

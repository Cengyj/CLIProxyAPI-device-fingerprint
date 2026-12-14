package helps

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func prepareCodexFingerprintSuboperation(ctx context.Context, auth *cliproxyauth.Auth, owner fingerprintOwner) (context.Context, bool, error) {
	if ctx == nil || !cliproxyauth.IsCodexFingerprintOAuth(auth) {
		return ctx, false, nil
	}
	parent, _ := ctx.Value(codexFingerprintParentSnapshotKey{}).(*CodexFingerprintSnapshot)
	if parent == nil || parent.CredentialID != auth.ID {
		return ctx, false, nil
	}
	if parent.isolated() && owner.account == "" {
		owner = newFingerprintOwner(auth, APIKeyFromContext(ctx))
	}
	if !owner.matches(parent) {
		return ctx, true, fmt.Errorf("codex fingerprint: child operation belongs to a different authenticated caller or account")
	}
	if child := fingerprintView(ctx); child != nil && child.CredentialID == parent.CredentialID && child.ParentTurn == parent.Turn {
		return ctx, true, nil
	}
	suboperation, _ := ctx.Value(codexFingerprintSuboperationKey{}).(string)
	value, errChild := cliproxyexecutor.CodexFingerprintOperationFromContext(ctx).LoadOrCreate(auth.ID+"\x00"+suboperation, func() (any, error) {
		child := *parent
		child.ParentTurn = parent.Turn
		if child.Mode.Capabilities().Turn {
			if errTurn := assignCodexFingerprintTurn(&child, time.Now, rand.Reader); errTurn != nil {
				return nil, errTurn
			}
		}
		return &child, nil
	})
	if errChild != nil {
		return ctx, true, errChild
	}
	return withFingerprintView(ctx, value.(*CodexFingerprintSnapshot)), true, nil
}

type codexFingerprintConnectionPin struct {
	snapshot *CodexFingerprintSnapshot
	pending  bool
}

type codexFingerprintConnectionPinKey struct{}

// WithPinnedCodexFingerprintTurn preserves a live connection's stable identity,
// including an original off snapshot represented by nil. It never changes a
// handshake already sent. Each logical create gets a new turn; its retries
// reuse request-owned snapshot storage. Steer should reuse its parent's complete
// snapshot rather than call this function.
func WithPinnedCodexFingerprintTurn(ctx context.Context, stable *CodexFingerprintSnapshot) (context.Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	current := fingerprintView(ctx)
	if stable.isolated() && current.isolated() && (stable.Caller != current.Caller || stable.Account != current.Account) {
		return ctx, fmt.Errorf("codex fingerprint: bound connection belongs to a different authenticated caller or account")
	}
	pending := (stable == nil) != (current == nil)
	if stable != nil && current != nil {
		pending = stable.CredentialID != current.CredentialID || stable.Generation != current.Generation || stable.Mode != current.Mode || stable.ApplicationProfile != current.ApplicationProfile || stable.IdentityProfile != current.IdentityProfile || stable.Namespace != current.Namespace || stable.Caller != current.Caller
	}
	if stable == nil {
		ctx = WithCodexFingerprintSnapshot(ctx, nil)
		return context.WithValue(ctx, codexFingerprintConnectionPinKey{}, codexFingerprintConnectionPin{pending: pending}), nil
	}
	base := *stable
	key := "pinned-connection\x00" + base.CredentialID + "\x00" + base.Generation + "\x00" + string(base.Mode)
	value, errTurn := cliproxyexecutor.CodexFingerprintOperationFromContext(ctx).LoadOrCreate(key, func() (any, error) {
		next := base
		if !next.Mode.Capabilities().Turn {
			next.Turn, next.StartedAtUnixMS = "", 0
			return &next, nil
		}
		if current != nil && current.CredentialID == next.CredentialID && current.Turn != "" && current.Turn != stable.Turn {
			next.Turn, next.StartedAtUnixMS = current.Turn, current.StartedAtUnixMS
			return &next, nil
		}
		if errNext := assignCodexFingerprintTurn(&next, time.Now, rand.Reader); errNext != nil {
			return nil, errNext
		}
		return &next, nil
	})
	if errTurn != nil {
		return ctx, errTurn
	}
	snapshot := value.(*CodexFingerprintSnapshot)
	ctx = withFingerprintView(ctx, snapshot)
	return context.WithValue(ctx, codexFingerprintConnectionPinKey{}, codexFingerprintConnectionPin{snapshot: snapshot, pending: pending}), nil
}

// CodexFingerprintPendingUpdate reports an identity update waiting for a safe
// connection boundary. It is diagnostic state, never an upstream payload field.
func CodexFingerprintPendingUpdate(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	pin, _ := ctx.Value(codexFingerprintConnectionPinKey{}).(codexFingerprintConnectionPin)
	return pin.pending
}

// CodexFingerprintConnectionPinned reports a real live-connection identity
// anchor, including an off connection whose snapshot is nil.
func CodexFingerprintConnectionPinned(ctx context.Context) bool {
	_, pinned := pinnedCodexFingerprintTurn(ctx)
	return pinned
}

func pinnedCodexFingerprintTurn(ctx context.Context) (*CodexFingerprintSnapshot, bool) {
	if ctx == nil {
		return nil, false
	}
	pin, ok := ctx.Value(codexFingerprintConnectionPinKey{}).(codexFingerprintConnectionPin)
	if !ok || pin.snapshot == nil {
		return nil, ok
	}
	return pin.snapshot, true
}

func assignCodexFingerprintTurn(snapshot *CodexFingerprintSnapshot, now func() time.Time, random io.Reader) error {
	snapshot.StartedAtUnixMS = now().UnixMilli()
	if snapshot.StartedAtUnixMS < 0 || snapshot.StartedAtUnixMS > (1<<48)-1 {
		return fmt.Errorf("codex fingerprint: turn time outside UUIDv7 range")
	}
	var turn uuid.UUID
	if _, errRandom := io.ReadFull(random, turn[6:]); errRandom != nil {
		return fmt.Errorf("codex fingerprint: generate turn identity: %w", errRandom)
	}
	var timestamp [8]byte
	binary.BigEndian.PutUint64(timestamp[:], uint64(snapshot.StartedAtUnixMS))
	copy(turn[:6], timestamp[2:])
	turn[6] = (turn[6] & 0x0f) | 0x70
	turn[8] = (turn[8] & 0x3f) | 0x80
	snapshot.Turn = turn.String()
	return nil
}

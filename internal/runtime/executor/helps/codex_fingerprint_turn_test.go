package helps

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFingerprintSuboperationKeepsActiveIdentityAcrossConfigurationUpdate(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			auth := fingerprintFixtureAuth(mode)
			req := cliproxyexecutor.Request{Payload: []byte(`{"input":"source"}`)}
			opts := cliproxyexecutor.Options{Headers: http.Header{"Session-Id": {"source-session"}, "Thread-Id": {"source-thread"}}}
			ctx := cliproxyexecutor.WithCodexFingerprintOperation(t.Context(), &cliproxyexecutor.CodexFingerprintOperation{})
			initialCtx, errInitial := PrepareCodexFingerprint(ctx, nil, auth, req, opts)
			if errInitial != nil {
				t.Fatal(errInitial)
			}
			initial := CodexFingerprintFromContext(initialCtx)
			changed := auth.Clone()
			changed.Metadata["codex_fingerprint"] = map[string]any{
				"mode": "off", "seed": "12345678-1234-4234-9234-123456789abc", "algorithm_version": 1, "installation_id": "changed-installation",
			}
			seenParents, seenChildren := make(map[string]bool), make(map[string]bool)
			for range 2 {
				parentCtx, errPin := WithPinnedCodexFingerprintTurn(NewCodexFingerprintTurn(initialCtx), initial)
				if errPin != nil {
					t.Fatal(errPin)
				}
				parent := CodexFingerprintFromContext(parentCtx)
				childCtx, errChild := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "compaction-summary"), nil, changed, req, opts)
				if errChild != nil {
					t.Fatal(errChild)
				}
				child := CodexFingerprintFromContext(childCtx)
				if child == nil || child.Mode != parent.Mode || child.Generation != parent.Generation || child.Installation != parent.Installation || child.Session != parent.Session || child.Thread != parent.Thread || child.Window != parent.Window || child.ParentTurn != parent.Turn {
					t.Fatal("internal summary adopted a pending configuration instead of its active parent's identity")
				}
				if CodexFingerprintConnectionPinned(childCtx) {
					t.Fatal("internal summary inherited the parent connection's transport pin")
				}
				if child.Mode.Capabilities().Turn {
					if child.Turn == parent.Turn || seenParents[parent.Turn] || seenChildren[child.Turn] {
						t.Fatal("separate compaction operations reused parent or child turn identities")
					}
					seenParents[parent.Turn], seenChildren[child.Turn] = true, true
				} else if child.Turn != "" || child.StartedAtUnixMS != 0 {
					t.Fatal("device suboperation generated a turn")
				}
				retryCtx, errRetry := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "compaction-summary"), nil, changed, req, opts)
				if errRetry != nil || !reflect.DeepEqual(CodexFingerprintFromContext(retryCtx), child) {
					t.Fatal("summary retry did not retain the child snapshot")
				}
				other := changed.Clone()
				other.ID = "different-credential"
				other.Metadata["codex_fingerprint"].(map[string]any)["mode"] = "full"
				otherCtx, errOther := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "other-summary"), nil, other, req, opts)
				otherSnapshot := CodexFingerprintFromContext(otherCtx)
				if errOther != nil || otherSnapshot == nil || otherSnapshot.Installation != "changed-installation" || otherSnapshot.Mode != config.CodexFingerprintFull {
					t.Fatal("credential switch inherited the parent's credential identity")
				}
				other.Attributes = make(map[string]string)
				other.Attributes[cliproxyauth.AttributeAuthKind] = cliproxyauth.AuthKindAPIKey
				keyCtx, errKey := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "key-summary"), nil, other, req, opts)
				if errKey != nil || CodexFingerprintFromContext(keyCtx) != nil {
					t.Fatal("API-key suboperation retained OAuth identity")
				}
			}
		})
	}
	if WithCodexFingerprintSuboperation(t.Context(), "off-summary") != t.Context() {
		t.Fatal("off suboperation allocated fingerprint state")
	}
}

func TestCodexFingerprintSuboperationPreparedContextRetryWithoutRegistry(t *testing.T) {
	auth := fingerprintFixtureAuth("session")
	req := cliproxyexecutor.Request{Payload: []byte(`{"input":"source"}`)}
	parentCtx, errParent := PrepareCodexFingerprint(t.Context(), nil, auth, req, cliproxyexecutor.Options{})
	if errParent != nil {
		t.Fatal(errParent)
	}
	childCtx, errChild := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(parentCtx, "summary"), nil, auth, req, cliproxyexecutor.Options{})
	if errChild != nil {
		t.Fatal(errChild)
	}
	changed := auth.Clone()
	changed.Metadata["codex_fingerprint"].(map[string]any)["mode"] = "off"
	retryCtx, errRetry := PrepareCodexFingerprint(childCtx, nil, changed, req, cliproxyexecutor.Options{})
	if errRetry != nil || !reflect.DeepEqual(CodexFingerprintFromContext(childCtx), CodexFingerprintFromContext(retryCtx)) {
		t.Fatal("a prepared child context rerolled its retry identity without a registry")
	}
}

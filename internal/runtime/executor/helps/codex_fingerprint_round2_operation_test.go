package helps

import (
	"context"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFingerprintRound2ExplicitOperationDiscardsInheritedTurnState(t *testing.T) {
	auth := fingerprintFixtureAuth("session")
	req := cliproxyexecutor.Request{Payload: []byte(`{"input":"first operation"}`)}
	options := cliproxyexecutor.Options{Headers: http.Header{"Session-Id": {"source-session"}, "Thread-Id": {"source-thread"}}}
	original := cliproxyexecutor.WithCodexFingerprintOperation(t.Context(), &cliproxyexecutor.CodexFingerprintOperation{})
	parentCtx, errParent := PrepareCodexFingerprint(original, nil, auth, req, options)
	if errParent != nil {
		t.Fatal(errParent)
	}
	parent := CodexFingerprintFromContext(parentCtx)
	pinnedCtx, errPin := WithPinnedCodexFingerprintTurn(parentCtx, parent)
	if errPin != nil {
		t.Fatal(errPin)
	}
	childCtx, errChild := PrepareCodexFingerprint(WithCodexFingerprintSuboperation(pinnedCtx, "summary"), nil, auth, req, options)
	if errChild != nil {
		t.Fatal(errChild)
	}
	for name, inherited := range map[string]context.Context{"parent": parentCtx, "connection-pin": pinnedCtx, "internal-child": childCtx} {
		t.Run(name, func(t *testing.T) {
			previous := CodexFingerprintFromContext(inherited)
			fresh := cliproxyexecutor.WithCodexFingerprintOperation(inherited, &cliproxyexecutor.CodexFingerprintOperation{})
			prepared, errPrepare := PrepareCodexFingerprint(fresh, nil, auth, req, options)
			if errPrepare != nil {
				t.Fatal(errPrepare)
			}
			snapshot := CodexFingerprintFromContext(prepared)
			if snapshot == nil || snapshot.Turn == previous.Turn || snapshot.ParentTurn != "" || CodexFingerprintConnectionPinned(prepared) {
				t.Fatal("new operation inherited a prior turn, parent association, or connection pin")
			}
			retry, errRetry := PrepareCodexFingerprint(fresh, nil, auth, req, options)
			if errRetry != nil || CodexFingerprintFromContext(retry).Turn != snapshot.Turn {
				t.Fatal("new operation did not retain its own snapshot across retries")
			}
			negative := auth.Clone()
			negative.Metadata["codex_fingerprint"].(map[string]any)["mode"] = "off"
			off := cliproxyexecutor.WithCodexFingerprintOperation(inherited, nil)
			preparedOff, errOff := PrepareCodexFingerprint(off, &config.Config{}, negative, req, options)
			if errOff != nil || CodexFingerprintFromContext(preparedOff) != nil || CodexFingerprintConnectionPinned(preparedOff) {
				t.Fatal("disabled new operation retained a prior active identity")
			}
		})
	}
}

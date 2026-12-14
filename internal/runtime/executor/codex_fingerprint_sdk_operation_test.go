package executor

import (
	"context"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFingerprintSDKExplicitOperationHandoff(t *testing.T) {
	for _, phase := range []string{"prepared", "sent"} {
		for _, caller := range []string{"derived", "fresh"} {
			t.Run(phase+"/"+caller, func(t *testing.T) {
				server, captures := fingerprintArbitraryServer(t)
				defer server.Close()
				cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
				manager := cliproxyauth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				manager.RegisterExecutor(NewCodexExecutor(cfg))
				auth, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), fingerprintExecutorAuth(server.URL))
				if errRegister != nil {
					t.Fatal(errRegister)
				}
				request, errRequest := manager.NewHttpRequest(t.Context(), auth, http.MethodGet, server.URL+"/opaque", nil,
					http.Header{"Thread-Id": {"original-thread"}, "X-Codex-Turn-Metadata": {"{}"}})
				if errRequest != nil {
					t.Fatal(errRequest)
				}
				old := helps.CodexFingerprintFromContext(request.Context())
				send := func(ctx context.Context) string {
					t.Helper()
					response, errSend := manager.HttpRequest(ctx, auth, request)
					if errSend != nil {
						t.Fatal(errSend)
					}
					closeFingerprintHTTPResponse(t, response)
					got := <-captures
					if got.headers.Get("Thread-Id") != old.Thread {
						t.Fatal("lost original thread source")
					}
					return ojson.Get(got.headers.Get("X-Codex-Turn-Metadata"), "turn_id").String()
				}
				if phase == "sent" && send(request.Context()) != old.Turn {
					t.Fatal("original operation changed")
				}
				base := t.Context()
				if caller == "derived" {
					base = request.Context()
				}
				operation := &core.CodexFingerprintOperation{}
				ctx := core.WithCodexFingerprintOperation(base, operation)
				turn := send(ctx)
				retry := send(ctx)
				if turn == "" || turn == old.Turn || retry != turn {
					t.Fatalf("explicit operation: prepared=%q, sent=%q, retry=%q", old.Turn, turn, retry)
				}
				if _, ok := operation.Load(auth.ID + "\x00"); !ok {
					t.Fatal("turn was not stored on the caller's operation")
				}
			})
		}
	}
}

package helps

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	log "github.com/sirupsen/logrus"
)

// Stage measures the public header adapter on a fresh request with an immutable
// prepared identity. PrepareAndApply additionally includes identity preparation
// and its Doc. Neither variant includes product headers, translation or network.
// All candidate indexes, writes, slice copies and retry restores remain timed.
func BenchmarkCodexIdentityHeaderStage(b *testing.B) {
	const client = "stage-header-bench-client"
	const model = "stage-header-bench-model"
	registry.GetGlobalRegistry().RegisterClient(client, "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{
		OverrideHeader: map[string]string{"Thread-Id": "model-thread", "Conversation_id": ""},
	}}})
	b.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(client) })
	typical := http.Header{
		"Session-Id": {"a"}, "Thread-Id": {"thread"}, "X-Codex-Installation-Id": {"installation"},
		"X-Codex-Window-Id": {"window:7"}, "X-Client-Request-Id": {"request"},
		"X-Codex-Turn-Metadata": {`{"session_id":"a","turn_id":"original"}`},
	}
	multi := typical.Clone()
	multi["SESSION-ID"] = []string{" ", "unused-second"}
	multi["session-id"] = []string{"unselected-spelling"}
	multi["Session_id"] = []string{"underscore-fallback"}
	extra := typical.Clone()
	for i := range 64 {
		extra[fmt.Sprintf("X-Extension-%02d", i)] = []string{"opaque-extension"}
	}
	for _, level := range []log.Level{log.InfoLevel, log.DebugLevel} {
		b.Run(level.String(), func(b *testing.B) {
			oldLevel, oldOutput := log.GetLevel(), log.StandardLogger().Out
			log.SetLevel(level)
			log.SetOutput(io.Discard)
			b.Cleanup(func() { log.SetLevel(oldLevel); log.SetOutput(oldOutput) })
			for _, prepare := range []bool{false, true} {
				phase := "Stage"
				if prepare {
					phase = "PrepareAndApply"
				}
				b.Run(phase, func(b *testing.B) {
					for _, tc := range []struct {
						name                      string
						headers                   http.Header
						off, noSubject, overrides bool
						retry                     bool
					}{
						{name: "Empty"},
						{name: "Typical", headers: typical},
						{name: "CaseAndMulti", headers: multi},
						{name: "Extensions64", headers: extra},
						{name: "OperatorModel", headers: typical, overrides: true},
						{name: "EncodingRestore", headers: typical, retry: true},
						{name: "Off", headers: typical, off: true},
						{name: "NoSubject", headers: typical, noSubject: true},
					} {
						b.Run(tc.name, func(b *testing.B) {
							cfg, auth := identityTestConfig(), identityTestAuth()
							if tc.off {
								cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
							}
							if tc.noSubject {
								auth.ID = ""
								auth.Metadata = nil
							}
							modelName := ""
							if tc.overrides {
								auth.Attributes["header:Session-Id"] = "operator-session"
								modelName = model
							}
							raw := []byte(`{"client_metadata":{"session_id":"a","thread_id":"thread"}}`)
							base := tc.headers.Clone()
							if base == nil {
								base = make(http.Header)
							}
							base.Set("Authorization", "Bearer local-fixture")
							base.Set("Content-Type", "application/json")
							base.Set("User-Agent", "codex_exec/0.180.0")
							if tc.overrides {
								base.Set("Session-Id", "operator-session")
								base.Set("Thread-Id", "model-thread")
								base.Set("Conversation_id", "")
							}
							doc := ojson.NewDoc(raw)
							snapshot, err := PrepareCodexIdentity(context.Background(), cfg, auth, false, tc.headers, raw, doc)
							if err != nil {
								b.Fatal(err)
							}
							body := doc.Bytes()
							ctx := WithCodexIdentity(context.Background(), snapshot)
							b.ReportAllocs()
							for b.Loop() {
								attemptContext, attemptBody := ctx, body
								if prepare {
									attemptDoc := ojson.NewDoc(raw)
									attemptIdentity, errPrepare := PrepareCodexIdentity(context.Background(), cfg, auth, false, tc.headers, raw, attemptDoc)
									if errPrepare != nil {
										b.Fatal(errPrepare)
									}
									attemptContext = WithCodexIdentity(context.Background(), attemptIdentity)
									attemptBody = attemptDoc.Bytes()
								}
								request := (&http.Request{Header: base.Clone()}).WithContext(attemptContext)
								ApplyCodexIdentityHeaders(request, auth, tc.headers, modelName, attemptBody)
								if tc.retry {
									request.Header.Set("Session-Id", "late-encoding-retry")
									ApplyCodexIdentityHeaders(request, auth, tc.headers, modelName, attemptBody)
								}
								if request.Header.Get("Content-Type") != "application/json" {
									b.Fatal("identity adapter changed business headers")
								}
							}
						})
					}
				})
			}
		})
	}
}

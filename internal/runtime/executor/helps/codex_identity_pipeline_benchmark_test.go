package helps

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// This benchmark covers identity ownership, original/final validation, projection,
// header retry snapshots and product headers. It excludes translation and network
// I/O. Each iteration owns a fresh Doc, request, profile and identity snapshot.
func BenchmarkCodexIdentityPipeline(b *testing.B) {
	const metadata = `"client_metadata":{"session_id":"019b2000-1234-7abc-8def-0123456789ab","thread_id":"frame-thread","x-codex-window-id":"window:7","x-codex-turn-metadata":"{\"session_id\":\"turn-session\",\"thread_id\":\"turn-thread\",\"turn_id\":\"preserve\",\"turn_started_at_unix_ms\":1796170000000}"}`
	small := []byte(`{"model":"gpt-5.4","input":"hello",` + metadata + `}`)
	message := `{"role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("history ", 32) + `"}]}`
	history := []byte(`{"input":[` + strings.TrimSuffix(strings.Repeat(message+",", 64), ",") + `],` + metadata + `}`)
	tool := `{"type":"function","name":"read","parameters":{"type":"object","properties":{"path":{"type":"string"},"options":{"type":"object","properties":{"recursive":{"type":"boolean"}}}}}}`
	tools := []byte(`{"input":"hello","tools":[` + strings.TrimSuffix(strings.Repeat(tool+",", 32), ",") + `],` + metadata + `}`)
	headers := http.Header{"Session-Id": {"header-session"}, "Thread-Id": {"header-thread"}, "X-Codex-Installation-Id": {"original-installation"}, "X-Codex-Window-Id": {"window:7"}}
	cases := []struct {
		name, subject string
		raw           []byte
		headers       http.Header
		off, override bool
		frames        int
	}{
		{name: "Off", raw: small, headers: headers, off: true},
		{name: "Small", raw: small, headers: headers},
		{name: "History64", raw: history, headers: headers},
		{name: "Tools32", raw: tools, headers: headers},
		{name: "HeaderOnly", raw: []byte(`{"input":"hello"}`), headers: headers},
		{name: "BodyOnly", raw: small},
		{name: "FinalOverride", raw: small, headers: headers, override: true},
		{name: "MissingSubject", subject: "missing", raw: small, headers: headers},
		{name: "ConflictingSubject", subject: "conflict", raw: small, headers: headers},
		{name: "WSFirst", raw: small, headers: headers, frames: 1},
		{name: "WSFollowup", raw: small, headers: headers, frames: 2},
	}
	oldLevel, oldOut := log.GetLevel(), log.StandardLogger().Out
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetLevel(oldLevel); log.SetOutput(oldOut) })
	for _, level := range []log.Level{log.InfoLevel, log.DebugLevel} {
		b.Run(level.String(), func(b *testing.B) {
			log.SetLevel(level)
			for _, tc := range cases {
				b.Run(tc.name, func(b *testing.B) {
					cfg := identityTestConfig()
					if tc.off {
						cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
					}
					auth := identityTestAuth()
					auth.Metadata["access_token"] = identityTestJWT("account-A", "user-A")
					auth.Metadata["id_token"] = identityTestJWT("account-A", "user-A")
					if tc.subject == "conflict" {
						auth.Metadata["id_token"] = identityTestJWT("account-B", "user-B")
					}
					if tc.subject == "missing" {
						auth = &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"access_token": "opaque"}}
					}
					b.ReportAllocs()
					for b.Loop() {
						ctx := WithCodexIdentityOwner(context.Background(), cfg, auth, false)
						if !tc.off {
							var err error
							ctx, err = WithCodexClientProfile(ctx, config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{})
							if err != nil {
								b.Fatal(err)
							}
						}
						frames := max(tc.frames, 1)
						for frame := 0; frame < frames; frame++ {
							doc := ojson.NewDoc(tc.raw)
							var snapshot *CodexIdentitySnapshot
							var err error
							if tc.frames != 0 {
								snapshot, err = PrepareCodexWebsocketIdentity(ctx, cfg, auth, false, tc.headers, tc.raw, doc)
							} else {
								snapshot, err = PrepareCodexIdentity(ctx, cfg, auth, false, tc.headers, tc.raw, doc)
							}
							if err != nil {
								b.Fatal(err)
							}
							if tc.override {
								if err := doc.Set("client_metadata.session_id", "operator-final"); err != nil {
									b.Fatal(err)
								}
								if err := doc.Delete("client_metadata.thread_id"); err != nil {
									b.Fatal(err)
								}
							}
							body := doc.Bytes()
							if err := CheckCodexIdentityFinal(snapshot, body); err != nil {
								b.Fatal(err)
							}
							if frame > 0 {
								ObserveCodexIdentityFinal(ctx, snapshot, body)
								continue
							}
							req, err := http.NewRequestWithContext(WithCodexIdentity(ctx, snapshot), http.MethodPost, "https://example.invalid/responses", nil)
							if err != nil {
								b.Fatal(err)
							}
							req.Header = tc.headers.Clone()
							if req.Header == nil {
								req.Header = make(http.Header)
							}
							ApplyCodexIdentityHeaders(req, auth, tc.headers, "gpt-5.4", body)
							if err := ApplyCodexClientProfileHeaders(ctx, req.Header, "gpt-5.4", tc.frames != 0); err != nil {
								b.Fatal(err)
							}
							if tc.frames != 0 {
								_ = snapshot.ConnectionBinding(req.Header)
							}
						}
					}
				})
			}
		})
	}
}

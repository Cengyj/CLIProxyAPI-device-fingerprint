package executor

import (
	"fmt"
	"slices"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// The first five independent operations are the same decoded deployment detail.
// Only the last two change the exact integer. The middle case is not a bad rune.
func TestCodexFingerprintHandshakeReplacement(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{"off", "device", "session", "full"} {
		for _, profile := range []string{"isolated-v2", "legacy-v1"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", mode, profile, stream), func(t *testing.T) {
					server, captures := fingerprintWebsocketServer(t)
					defer server.Close()
					exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(mode))
					exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					defer exec.CloseExecutionSession(t.Name())
					auth := fingerprintExecutorAuth(server.URL)
					auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = profile
					h := betaClientHeaders(false)
					var connections []int32
					for i, note := range []string{"a�", `a\ufffd`, `a\uFFFD`, `\u0061\ufffd`, "a�", "a�", "a�"} {
						n := "9007199254740993"
						if i >= 5 {
							n = "9007199254740994"
						}
						h.Set(turnMetadataHeader, `{"extension":{"n":`+n+`,"note":"`+note+`"}}`)
						w := betaWebsocketTurn(t, exec, auth, captures, h, stream, "", false)
						connections = append(connections, w.connection)
						raw := w.headers.Get(turnMetadataHeader)
						t.Logf("step=%d connection=%d number=%s note=%q receipt=%s frame=%s", i+1, w.connection, ojson.Get(raw, "extension.n").Raw, ojson.Get(raw, "extension.note").Raw, w.responseID, ojson.GetBytes(w.body, "type").Str)
						if w.responseID != fmt.Sprintf("response_%d", i+1) || ojson.GetBytes(w.body, "type").Str != "response.create" {
							t.Fatalf("step=%d invalid receipt or frame", i+1)
						}
						if profile == "isolated-v2" && mode != "off" && (ojson.Get(raw, "extension.note").Str != "a�" || ojson.Get(raw, "extension.n").Raw != n) {
							t.Errorf("step=%d: lost extension", i+1)
						}
					}
					want := []int32{1, 1, 1, 1, 1, 2, 2}
					if mode == "off" {
						want = []int32{1, 1, 1, 1, 1, 1, 1}
					}
					t.Logf("connections=%v delivered=%d", connections, len(connections))
					if !slices.Equal(connections, want) || len(captures) != 0 {
						t.Errorf("got %v, want %v", connections, want)
					}
				})
			}
		}
	}
}

func TestCodexFingerprintHandshakeBoundExtension(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			server, ch := fingerprintWebsocketServer(t)
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig("session"))
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			auth := isolationAuth(server.URL)
			h := betaClientHeaders(false)
			h.Set(turnMetadataHeader, `{"extension":{"note":"a\ufffd","n":1}}`)
			first := betaWebsocketTurn(t, exec, auth, ch, h, stream, "", false)
			h.Set(turnMetadataHeader, `{"extension":{"note":"a\uFFFD","n":2}}`)
			bound := betaWebsocketTurn(t, exec, auth, ch, h, stream, first.responseID, false)
			next := betaWebsocketTurn(t, exec, auth, ch, h, stream, "", false)
			for i, w := range []fingerprintWebsocketCapture{first, bound, next} {
				want := []int32{1, 1, 2}[i]
				if w.connection != want || ojson.Get(w.headers.Get(turnMetadataHeader), "extension.n").Int() != int64(want) {
					t.Fatalf("step=%d connection=%d wrong extension or binding", i+1, w.connection)
				}
			}
		})
	}
}

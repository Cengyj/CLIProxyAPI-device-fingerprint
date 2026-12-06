package executor

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// These fixed vectors come from the standalone Python calculator, not the
// production identity functions. Request/conversation aliases are not projected.
func assertCodexDeviceFixtureMetadata(t *testing.T, original, actual []byte) {
	t.Helper()
	want := ojson.NewDoc(original)
	ids := map[string]string{
		codexIdentityOriginalUUID:              codexIdentityDeviceMappedUUID,
		"019b2000-1234-7abc-8def-0123456789ac": "019b2000-1234-7446-9782-26c4f8412b6e",
		codexIdentityOriginalUUID + ":0007":    codexIdentityDeviceMappedUUID + ":0007",
	}
	apply := func(doc *ojson.Doc, prefix string, fields map[string]string) {
		for key, kind := range fields {
			path := prefix + key
			value := doc.Get(path)
			if !value.Exists() {
				continue
			}
			mapped := codexIdentityDeviceInstallation
			if kind != "installation" {
				var ok bool
				mapped, ok = ids[value.String()]
				if !ok {
					t.Fatalf("fixture has no independent vector for %s=%q", path, value.String())
				}
			}
			if err := doc.Set(path, mapped); err != nil {
				t.Fatal(err)
			}
		}
	}
	apply(want, "client_metadata.", map[string]string{"x-codex-installation-id": "installation", "session_id": "id", "thread_id": "id", "x-codex-window-id": "id"})
	if raw := want.Get("client_metadata.x-codex-turn-metadata"); raw.Exists() {
		turn := ojson.NewDocString(raw.String())
		apply(turn, "", map[string]string{"installation_id": "installation", "session_id": "id", "thread_id": "id", "window_id": "id"})
		if err := want.Set("client_metadata.x-codex-turn-metadata", turn.String()); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"session_id", "thread_id", "x-codex-installation-id", "x-codex-window-id", "x-client-request-id", "conversation_id", "x-codex-turn-metadata", "untouched"} {
		path := "client_metadata." + key
		a, b := ojson.GetBytes(actual, path), want.Get(path)
		if a.Exists() != b.Exists() || !reflect.DeepEqual(a.Value(), b.Value()) {
			t.Errorf("frame %s: got=%s want=%s", path, a.Raw, b.Raw)
		}
	}
}

func TestCodexIdentityFrameOnlyAccountsAndSuccessiveTurns(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", mode, stream), func(t *testing.T) {
				receiver := newCodexIdentityInstructionReceiver(t, "account-B")
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				for client := 0; client < 3; client++ {
					session := fmt.Sprintf("%s/client-%d", t.Name(), client)
					auth := codexIdentityIntegrationAuth(receiver.server.URL)
					auth.ID = fmt.Sprintf("credential-%d", client)
					account := "account-A"
					if client == 2 {
						account = "account-B"
						auth.Metadata["account_id"] = account
					}
					opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Metadata: map[string]any{core.ExecutionSessionMetadataKey: session}}
					var firstHeaders map[string][]string
					for turn := 0; turn < 2; turn++ {
						raw := ojson.NewDoc(codexIdentityIntegrationPayload(t))
						if err := raw.Set("client_metadata.x-codex-installation-id", fmt.Sprintf("client-installation-%d", client)); err != nil {
							t.Fatal(err)
						}
						originalID := codexIdentityOriginalUUID
						if turn == 1 {
							originalID = "019b2000-1234-7abc-8def-0123456789ac"
							_ = raw.Set("client_metadata.session_id", originalID)
							_ = raw.Set("client_metadata.thread_id", originalID)
						}
						_ = raw.Set("client_metadata.x-codex-turn-metadata", fmt.Sprintf(`{"installation_id":"client-%d","session_id":%q,"turn_id":"turn-%d","turn_started_at_unix_ms":9007199254740993}`, client, originalID, turn))
						req := core.Request{Model: "gpt-5.4", Payload: raw.Bytes()}
						output := codexIdentityIntegrationRun(t, exec, core.WithDownstreamWebsocket(t.Context()), auth, req, opts, stream)
						if !bytes.Contains(output, []byte(`"status":"completed"`)) {
							t.Fatalf("frame has no completed response: %s", output)
						}
						frame := <-receiver.frames
						if turn == 0 {
							firstHeaders = frame.headers
						} else if !reflect.DeepEqual(firstHeaders, map[string][]string(frame.headers)) {
							t.Fatal("frame identity changed the connection handshake")
						}
						wantInstallation := fmt.Sprintf("client-installation-%d", client)
						wantID := originalID
						if mode == config.CodexConvergenceDevice {
							wantInstallation = codexIdentityDeviceInstallation
							wantID = []string{codexIdentityDeviceMappedUUID, "019b2000-1234-7446-9782-26c4f8412b6e"}[turn]
							if client == 2 {
								wantInstallation = "57348c0e-1b2e-4a63-9b0a-c8d7367fe80e"
								wantID = []string{"019b2000-1234-73ef-b9ae-25f25049a6c4", "019b2000-1234-771b-92b5-2b90a36d5c36"}[turn]
							}
						}
						if frame.headers.Get("Chatgpt-Account-Id") != account || ojson.GetBytes(frame.body, "client_metadata.x-codex-installation-id").String() != wantInstallation || ojson.GetBytes(frame.body, "client_metadata.session_id").String() != wantID || ojson.GetBytes(frame.body, "client_metadata.thread_id").String() != wantID {
							t.Fatalf("account/client/frame identity differs from fixed vectors: client=%d turn=%d body=%s", client, turn, frame.body)
						}
						metadata := ojson.Parse(ojson.GetBytes(frame.body, "client_metadata.x-codex-turn-metadata").String())
						if metadata.Get("session_id").String() != wantID || metadata.Get("turn_id").String() != fmt.Sprintf("turn-%d", turn) || metadata.Get("turn_started_at_unix_ms").Raw != "9007199254740993" {
							t.Fatalf("embedded turn identity, time precision or lifecycle changed: %s", metadata.Raw)
						}
					}
					exec.CloseExecutionSession(session)
				}
				if receiver.handshakes.Load() != 3 {
					t.Fatalf("two turns per client must reuse exactly one connection: handshakes=%d", receiver.handshakes.Load())
				}
			})
		}
	}
}

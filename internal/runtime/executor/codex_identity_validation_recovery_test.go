package executor

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityDeviceDuplexValidationErrorRecovery(t *testing.T) {
	testCodexIdentityDuplexValidationErrorRecovery(t, config.CodexConvergenceDevice)
}

func testCodexIdentityDuplexValidationErrorRecovery(t *testing.T, mode config.CodexConvergenceMode) {
	for _, frameType := range []string{"response.create", "response.steer"} {
		for _, stage := range []string{"input", "final"} {
			t.Run(frameType+"/"+stage, func(t *testing.T) {
				receiver := newCodexIdentityInstructionReceiver(t)
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				cfg.Codex.ResponseSteering = true
				cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
				if stage == "final" {
					cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"event_id": "rejected"}}}}, Params: map[string]any{"client_metadata": `{"turn_id":"one","turn_id":"two"}`}}}
				}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := codexIdentityIntegrationAuth(receiver.server.URL)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				input := make(chan core.WebsocketInput, 1)
				ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				beforeRules := helps.PayloadConfigEvaluationCount()
				result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[],"event_id":"initial"}`)}, opts)
				if errExecute != nil {
					t.Fatal(errExecute)
				}
				readEvent := func(kind string) ojson.Result {
					t.Helper()
					for chunk := range result.Chunks {
						if chunk.Err != nil {
							t.Fatalf("wanted %s, connection ended with %v", kind, chunk.Err)
						}
						event := ojson.ParseBytes(chunk.Payload)
						if event.Get("type").String() == kind {
							return event
						}
					}
					t.Fatalf("connection closed before %s", kind)
					return ojson.Result{}
				}
				readEvent("response.completed")
				initial := <-receiver.frames
				bad := ojson.NewDocString(`{"input":[],"event_id":"rejected"}`)
				_ = bad.Set("type", frameType)
				_ = bad.Set("previous_response_id", initial.responseID)
				if stage == "input" {
					// Native WS preserves time types. A duplicate identity member is
					// an actual local validation error before the final payload rules.
					_ = bad.SetRaw("client_metadata", `{"turn_id":"one","turn_id":"two"}`)
				}
				input <- core.WebsocketInput{Payload: bad.Bytes()}
				rejected := readEvent("error")
				if rejected.Get("status").Int() != http.StatusBadRequest || rejected.Get("error.type").String() != "invalid_request_error" || rejected.Get("error.event_id").String() != "rejected" {
					t.Fatalf("local identity rejection lost classification or event ID: %s", rejected.Raw)
				}
				if receiver.modelFrames.Load() != 1 || receiver.handshakes.Load() != 1 {
					t.Fatal("locally rejected turn was sent or reconnected")
				}
				input <- core.WebsocketInput{Payload: []byte(fmt.Sprintf(`{"type":"response.create","event_id":"recovered","previous_response_id":%q,"input":[],"client_metadata":{"turn_id":true,"turn_started_at_unix_ms":"not-an-integer"}}`, initial.responseID))}
				completed := readEvent("response.completed")
				recovered := <-receiver.frames
				if recovered.connection != initial.connection || completed.Get("response.id").String() != recovered.responseID || receiver.modelFrames.Load() != 2 || receiver.handshakes.Load() != 1 || receiver.historyRejections.Load() != 0 {
					t.Fatal("recovery lost the owned history or changed socket")
				}
				if ojson.GetBytes(recovered.body, "client_metadata.turn_id").Raw != "true" || ojson.GetBytes(recovered.body, "client_metadata.turn_started_at_unix_ms").Raw != `"not-an-integer"` {
					t.Fatal("native WS recovery changed the preserved turn field types or values")
				}
				wantRules := int64(2)
				if stage == "final" {
					wantRules++
				}
				if helps.PayloadConfigEvaluationCount()-beforeRules != wantRules || ojson.GetBytes(recovered.body, "audit").Raw != `["once"]` {
					t.Fatal("rejected or recovered request evaluated final rules at the wrong stage")
				}
				cancel()
				for range result.Chunks {
				}
			})
		}
	}
}

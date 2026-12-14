package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexFingerprintDuplexCreatesAndSteerUseCorrectTurn(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			frames := make(chan []byte, 3)
			handshake := make(chan http.Header, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handshake <- r.Header.Clone()
				conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if errUpgrade != nil {
					t.Error(errUpgrade)
					return
				}
				defer func() { _ = conn.Close() }()
				for turn := 0; turn < 3; turn++ {
					_, body, errRead := conn.ReadMessage()
					if errRead != nil {
						t.Error(errRead)
						return
					}
					frames <- bytes.Clone(body)
					if turn == 2 {
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.accepted","steer":{"id":"steer-1","previous_response_id":"r1"}}`)); errWrite != nil {
							t.Error(errWrite)
							return
						}
					}
					for _, kind := range []string{"response.created", "response.completed"} {
						event := fmt.Sprintf(`{"type":%q,"response":{"id":"r%d","status":"completed","output":[]}}`, kind, turn)
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(event)); errWrite != nil {
							t.Error(errWrite)
							return
						}
					}
				}
			}))
			defer server.Close()
			cfg := &config.Config{Codex: config.CodexConfig{ResponseSteering: true, Fingerprint: config.CodexFingerprintConfig{Mode: mode}}, SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"original-session"}, "Thread-Id": {"original-thread"}, "X-Codex-Turn-Metadata": {`{"turn_id":"header-client-turn","unknown":"keep"}`}}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
			payload := []byte(`{"input":[],"client_metadata":{"turn_id":"body-client-turn","unknown":"keep"}}`)
			result, errExecute := exec.ExecuteStream(ctx, fingerprintExecutorAuth(server.URL), core.Request{Model: "gpt-6-astra", Payload: payload}, opts)
			if errExecute != nil {
				t.Fatal(errExecute)
			}
			var captured [][]byte
			for turn := 0; turn < 3; turn++ {
				if turn == 1 {
					input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","input":[],"client_metadata":{"turn_id":"body-client-turn","unknown":"keep"}}`)}
				}
				if turn == 2 {
					input <- core.WebsocketInput{Payload: []byte(`{"type":"response.steer","previous_response_id":"r1","input":[],"client_metadata":{"turn_id":"body-client-turn","unknown":"keep"}}`)}
				}
				terminal := false
				for !terminal {
					chunk, open := <-result.Chunks
					if !open {
						t.Fatalf("stream closed before turn%d", turn)
					}
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					for _, line := range bytes.Split(chunk.Payload, []byte("\n")) {
						data := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
						switch ojson.GetBytes(data, "type").String() {
						case "response.completed":
							terminal = true
						case "error":
							t.Fatalf("turn%d: %s", turn, data)
						}
					}
				}
				captured = append(captured, <-frames)
			}
			headers := <-handshake
			first := ojson.GetBytes(captured[0], "client_metadata.turn_id").String()
			second := ojson.GetBytes(captured[1], "client_metadata.turn_id").String()
			steer := ojson.GetBytes(captured[2], "client_metadata.turn_id").String()
			if mode.Capabilities().Turn {
				if first == "" || first == second || second != steer {
					t.Fatalf("turn snapshot lifecycle first=%s second=%s steer=%s", first, second, steer)
				}
				headerTurn := ojson.Get(headers.Get("X-Codex-Turn-Metadata"), "turn_id").String()
				if headerTurn != first {
					t.Fatal("wire handshake did not use first turn snapshot")
				}
			} else if first != "body-client-turn" || second != first || steer != first {
				t.Fatal("device rewrote client turn")
			}
			for _, body := range captured {
				if ojson.GetBytes(body, "client_metadata.unknown").String() != "keep" {
					t.Fatal("unknown metadata lost")
				}
			}
			if ojson.GetBytes(captured[2], "previous_response_id").String() != "r1" {
				t.Fatal("steering response ownership rewritten")
			}
			select {
			case <-handshake:
				t.Fatal("new turn unnecessarily sent another handshake")
			default:
			}
			cancel()
			for range result.Chunks {
			}
		})
	}
}

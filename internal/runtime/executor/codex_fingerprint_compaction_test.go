package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexFingerprintDuplexRepeatedCompactionHasIndependentSummaryTurns(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			captured := make(chan fingerprintRequestCapture, 3)
			serverDone := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !websocket.IsWebSocketUpgrade(r) {
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						return
					}
					captured <- fingerprintRequestCapture{r.Header.Clone(), body}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"summary\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"COMPACT_CONTEXT\"}]}]}}\n\n")
					return
				}
				defer close(serverDone)
				conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if errUpgrade != nil {
					t.Error(errUpgrade)
					return
				}
				defer func() { _ = conn.Close() }()
				_, body, errRead := conn.ReadMessage()
				if errRead != nil {
					t.Error(errRead)
					return
				}
				captured <- fingerprintRequestCapture{r.Header.Clone(), bytes.Clone(body)}
				for _, kind := range []string{"response.created", "response.completed"} {
					if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"initial","status":"completed","output":[]}}`, kind))); errWrite != nil {
						t.Error(errWrite)
						return
					}
				}
				for {
					if _, _, errRead = conn.ReadMessage(); errRead != nil {
						return
					}
					t.Error("local compaction unexpectedly wrote a WebSocket generation")
				}
			}))
			defer server.Close()
			cfg := &config.Config{
				Codex:     config.CodexConfig{ResponseSteering: true, Fingerprint: config.CodexFingerprintConfig{Mode: mode}},
				SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll},
				Payload:   config.PayloadConfig{Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"client_metadata.operator_marker": "final"}}}},
			}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = core.WithCodexFingerprintOperation(ctx, &core.CodexFingerprintOperation{})
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			var finalized atomic.Int32
			opts := core.Options{
				SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
				Headers:  http.Header{"Session-Id": {"source-session"}, "Thread-Id": {"source-thread"}},
				Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.FinalizedResponseFormatCallbackMetadataKey: func(string) { finalized.Add(1) }},
			}
			// SDK capability metadata is authoritative independently of OAuth kind.
			req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[{"role":"user","content":"initial"}]}`), Metadata: map[string]any{
				"cliproxy.resolved_api_key_model_info": &registry.ModelInfo{ID: "gpt-6-astra", IsCompat: true},
			}}
			before := helps.PayloadConfigEvaluationCount()
			result, errExecute := exec.ExecuteStream(ctx, fingerprintExecutorAuth(server.URL), req, opts)
			if errExecute != nil {
				t.Fatal(errExecute)
			}
			seen := make(map[string]bool)
			for turn := 0; turn < 3; turn++ {
				if turn > 0 {
					input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","input":[{"role":"user","content":"history"},{"type":"compaction_trigger"}]}`)}
				}
				terminal := false
				for !terminal {
					chunk, open := <-result.Chunks
					if !open || chunk.Err != nil {
						t.Fatalf("turn %d ended before completion: %v", turn, chunk.Err)
					}
					for _, line := range bytes.Split(chunk.Payload, []byte("\n")) {
						data := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
						switch ojson.GetBytes(data, "type").String() {
						case "response.completed":
							terminal = true
						case "error":
							t.Fatalf("turn %d: %s", turn, data)
						}
					}
				}
				got := <-captured
				id := ojson.GetBytes(got.body, "client_metadata.turn_id").String()
				parsed, errTurn := uuid.Parse(id)
				if errTurn != nil || parsed.Version() != 7 || seen[id] {
					t.Fatalf("turn %d reused or omitted summary turn identity", turn)
				}
				seen[id] = true
				if got.headers.Get("X-Codex-Installation-Id") != ojson.GetBytes(got.body, "client_metadata.x-codex-installation-id").String() || got.headers.Get("Thread-Id") != ojson.GetBytes(got.body, "client_metadata.thread_id").String() {
					t.Fatalf("turn %d header/body identity diverged", turn)
				}
				if ojson.GetBytes(got.body, "client_metadata.operator_marker").String() != "final" || finalized.Load() != int32(turn+1) || helps.PayloadConfigEvaluationCount()-before != int64(turn+1) {
					t.Fatalf("turn %d did not apply payload rules exactly once as the final semantic step", turn)
				}
			}
			cancel()
			for range result.Chunks {
			}
			<-serverDone
		})
	}
}

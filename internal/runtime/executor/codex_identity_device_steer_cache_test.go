package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityDeviceSteerExplicitCache(t *testing.T) {
	// Literal vectors were independently computed from the account-A/user-A
	// subject and the original source spelling, including object whitespace.
	for _, tc := range []struct {
		name, raw, want, rule string
	}{
		{name: "opaque", raw: `"user-cache-key"`, want: `"user-cache-key-4ef1f6266d4cba1d"`},
		{name: "uuid", raw: `"019b2000-1234-7abc-8def-0123456789ab"`, want: `"019b2000-1234-71b7-9728-916009143667"`},
		{name: "integer", raw: `9007199254740993`, want: `"9007199254740993-56e7addadbf169f8"`},
		{name: "boolean", raw: `false`, want: `"false-a2a03137ba12ea71"`},
		{name: "object", raw: `{ "key" : "value" }`, want: `"{ \"key\" : \"value\" }-f7ec520b58f458ce"`},
		{name: "array", raw: `[ "seed" ]`, want: `"[ \"seed\" ]-d0a235e5287bf65b"`},
		{name: "control", raw: `"a\u001fb"`, want: `"codex-opaque-31b838fa4d28c46c663d232227f7bc1044f93d328a3b27526d36fe6f04de4690"`},
		{name: "missing"},
		{name: "null", raw: `null`, want: `null`},
		{name: "empty", raw: `""`, want: `""`},
		{name: "whitespace", raw: `" \t "`, want: `" \t "`},
		{name: "override", raw: `"user-cache-key"`, want: `"operator-cache"`, rule: "override"},
		{name: "delete", raw: `"user-cache-key"`, rule: "delete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var handshakes atomic.Int32
			captured := make(chan []byte, 3)
			headerCapture := make(chan http.Header, 1)
			serverDone := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(serverDone)
				conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if errUpgrade != nil {
					t.Error(errUpgrade)
					return
				}
				defer func() {
					if errClose := conn.Close(); errClose != nil {
						t.Logf("close steer cache fixture: %v", errClose)
					}
				}()
				handshakes.Add(1)
				headerCapture <- r.Header.Clone()
				for turn := 0; ; turn++ {
					_, body, errRead := conn.ReadMessage()
					if errRead != nil {
						return
					}
					captured <- bytes.Clone(body)
					if ojson.GetBytes(body, "type").String() == "response.steer" {
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.steer.accepted","steer":{"id":"cache-steer","previous_response_id":"r0"}}`)); errWrite != nil {
							t.Error(errWrite)
							return
						}
					}
					for _, kind := range []string{"response.created", "response.completed"} {
						response := fmt.Sprintf(`{"type":%q,"response":{"id":"r%d","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`, kind, turn)
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(response)); errWrite != nil {
							t.Error(errWrite)
							return
						}
					}
				}
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.ResponseSteering = true
			cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}
			steerModel := []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"event_id": "steer-cache"}}}}
			switch tc.rule {
			case "override":
				cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: steerModel, Params: map[string]any{"prompt_cache_key": "operator-cache"}})
			case "delete":
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: steerModel, Params: []string{"prompt_cache_key"}}}
			}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
			beforeRules := helps.PayloadConfigEvaluationCount()
			result, errExecute := exec.ExecuteStream(ctx, codexIdentityIntegrationAuth(server.URL), core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}, opts)
			if errExecute != nil {
				t.Fatal(errExecute)
			}
			readCompleted := func() {
				t.Helper()
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if bytes.Contains(chunk.Payload, []byte(`"type":"error"`)) {
						t.Fatalf("unexpected local error: %s", chunk.Payload)
					}
					if bytes.Contains(chunk.Payload, []byte(`"type":"response.completed"`)) {
						return
					}
				}
				t.Fatal("steer sequence ended without response.completed")
			}
			readCompleted()
			first := <-captured
			cacheMember := ""
			if tc.raw != "" {
				cacheMember = `,"prompt_cache_key":` + tc.raw
			}
			steer := []byte(`{"type":"response.steer","previous_response_id":"r0","event_id":"steer-cache","input":[{"role":"user","content":"steer text"}]` + cacheMember + `}`)
			input <- core.WebsocketInput{Payload: steer}
			readCompleted()
			second := <-captured
			if got := ojson.GetBytes(second, "prompt_cache_key").Raw; got != tc.want {
				t.Errorf("steer cache=%s, want %s; body=%s", got, tc.want, second)
			}
			for _, field := range []string{"model", "instructions", "stream", "store", "tools", "parallel_tool_calls", "reasoning"} {
				if ojson.GetBytes(second, field).Exists() {
					t.Errorf("steer inherited create-only %s: %s", field, second)
				}
			}
			input <- core.WebsocketInput{Payload: []byte(`{"type":"response.create","model":"gpt-5.4","input":[{"role":"user","content":"next create"}]` + cacheMember + `}`)}
			readCompleted()
			third := <-captured
			wantNext := tc.want
			if tc.rule != "" {
				wantNext = `"user-cache-key-4ef1f6266d4cba1d"`
			}
			if tc.raw == "" {
				id, errUUID := uuid.Parse(ojson.GetBytes(third, "prompt_cache_key").String())
				if errUUID != nil || id.Version() != 7 {
					t.Errorf("next create did not generate its own cache: %s", third)
				}
			} else if got := ojson.GetBytes(third, "prompt_cache_key").Raw; got != wantNext {
				t.Errorf("next create cache=%s, want %s; body=%s", got, wantNext, third)
			}
			for i, body := range [][]byte{first, second, third} {
				if ojson.GetBytes(body, "audit").Raw != `["once"]` {
					t.Errorf("frame %d repeated or lost final payload rules: %s", i, body)
				}
			}
			if got := helps.PayloadConfigEvaluationCount() - beforeRules; got != 3 {
				t.Errorf("rule evaluations=%d, want one per each of three frames", got)
			}
			headers := <-headerCapture
			if handshakes.Load() != 1 || headers.Get("Session-Id") != codexIdentityDeviceMappedUUID {
				t.Errorf("steer changed handshake identity: handshakes=%d headers=%v", handshakes.Load(), headers)
			}
			cancel()
			for range result.Chunks {
			}
			<-serverDone
		})
	}
}

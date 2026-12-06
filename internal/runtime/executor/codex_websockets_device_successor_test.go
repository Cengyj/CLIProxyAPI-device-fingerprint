package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type codexDeviceSuccessorTurn struct {
	payload          string
	wantInstructions string
	wantRejection    bool
}

// The receiver checks parent ownership independently of the executor. Expected
// instruction values are literal raw JSON, including absence and explicit null.
func runCodexDeviceSuccessorTurns(t *testing.T, scope string, rules config.PayloadConfig, turns []codexDeviceSuccessorTurn, changeSubject bool, serial ...bool) {
	t.Helper()
	isSerial := len(serial) > 0 && serial[0]
	frames := make(chan []byte, len(turns))
	serverDone := make(chan struct{})
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer close(serverDone)
		defer func() { _ = conn.Close() }()
		known := make(map[string]bool)
		for index := 0; ; index++ {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			sends.Add(1)
			frames <- bytes.Clone(body)
			parent := ojson.GetBytes(body, "previous_response_id").String()
			if parent != "" && !known[parent] {
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"receiver does not own parent"}}`)); errWrite != nil {
					t.Error(errWrite)
					return
				}
				continue
			}
			if ojson.GetBytes(body, "type").String() == "response.steer" {
				accepted := ojson.NewDocString(`{"type":"response.steer.accepted","steer":{"id":"successor-steer"}}`)
				_ = accepted.Set("steer.previous_response_id", parent)
				if errWrite := conn.WriteMessage(websocket.TextMessage, accepted.Bytes()); errWrite != nil {
					t.Error(errWrite)
					return
				}
			}
			id := fmt.Sprintf("r%d", index)
			known[id] = true
			for _, kind := range []string{"response.created", "response.completed"} {
				event := ojson.NewDocString(`{"response":{"status":"completed","output":[]}}`)
				_ = event.Set("type", kind)
				_ = event.Set("response.id", id)
				if parent != "" {
					_ = event.Set("response.previous_response_id", parent)
				}
				if errWrite := conn.WriteMessage(websocket.TextMessage, event.Bytes()); errWrite != nil {
					t.Error(errWrite)
					return
				}
			}
		}
	}))
	defer server.Close()
	cfg := codexIdentityIntegrationConfig()
	cfg.Codex.ResponseSteering = !isSerial
	cfg.Payload = rules
	cfg.Payload.Override = append(cfg.Payload.Override, config.PayloadRule{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}})
	auth := codexIdentityIntegrationAuth(server.URL)
	auth.ID = t.Name()
	auth.Attributes["websockets"] = "true"
	headers := codexIdentityIntegrationHeaders()
	switch scope {
	case "off":
		cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
	case "api_key":
		auth.Attributes["api_key"] = "successor-api-key"
	case "siwc", "siwc_credential_oauth_request":
		auth.Metadata["use_siwc"] = true
		auth.Metadata["siwc"] = map[string]any{"access_token": "successor-siwc-token"}
		if scope == "siwc_credential_oauth_request" {
			headers.Set("User-Agent", "codex_cli_rs/0.134.0")
		}
	}
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var live atomic.Pointer[cliproxyauth.Auth]
	live.Store(auth.Clone())
	ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) {
		current := live.Load()
		return current, current != nil && id == current.ID
	})
	input := make(chan core.WebsocketInput, 1)
	ctx = core.WithDownstreamWebsocket(ctx)
	if !isSerial {
		ctx = core.WithWebsocketInput(ctx, input)
	}
	var finalized atomic.Int32
	opts := core.Options{
		SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
		Headers: headers, Metadata: map[string]any{
			core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name(),
			core.FinalizedResponseFormatCallbackMetadataKey: func(string) { finalized.Add(1) },
		},
	}
	beforeRules := helps.PayloadConfigEvaluationCount()
	result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(turns[0].payload)}, opts)
	if errExecute != nil {
		t.Fatal(errExecute)
	}
	for index, turn := range turns {
		if index > 0 {
			if changeSubject {
				changed := auth.Clone()
				changed.Metadata["account_id"] = "different-account"
				live.Store(changed)
			}
			if isSerial {
				turnCtx := ctx
				if strings.TrimSpace(ojson.Get(turn.payload, "previous_response_id").String()) != "" {
					turnCtx = core.WithRequiredUpstreamWebsocket(turnCtx)
				}
				result, errExecute = exec.ExecuteStream(turnCtx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(turn.payload)}, opts)
				if errExecute != nil {
					t.Fatalf("serial turn %d: %v", index, errExecute)
				}
			} else {
				input <- core.WebsocketInput{Payload: []byte(turn.payload)}
			}
		}
		terminal := false
		for !terminal {
			chunk, ok := <-result.Chunks
			if !ok {
				t.Fatalf("stream closed before turn %d terminal", index)
			}
			if chunk.Err != nil {
				if changeSubject && index > 0 && core.IsUpstreamWebsocketReplayRequired(chunk.Err) {
					if sends.Load() != 1 || finalized.Load() != 1 || helps.PayloadConfigEvaluationCount()-beforeRules != 1 {
						t.Errorf("subject change prepared or sent a second turn: sends=%d finalized=%d", sends.Load(), finalized.Load())
					}
					cancel()
					for range result.Chunks {
					}
					<-serverDone
					return
				}
				t.Fatalf("turn %d: %v", index, chunk.Err)
			}
			for _, line := range bytes.Split(chunk.Payload, []byte("\n")) {
				payload := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
				switch ojson.GetBytes(payload, "type").String() {
				case "response.completed":
					if turn.wantRejection {
						t.Errorf("turn %d unexpectedly completed an unknown parent", index)
					}
					terminal = true
				case "error":
					if !turn.wantRejection || ojson.GetBytes(payload, "error.code").String() != "previous_response_not_found" {
						t.Fatalf("turn %d unexpected error: %s", index, payload)
					}
					terminal = true
				}
			}
		}
		body := <-frames
		if got := ojson.GetBytes(body, "instructions").Raw; got != turn.wantInstructions {
			t.Errorf("turn %d instructions=%s want=%s; received=%s", index, got, turn.wantInstructions, body)
		}
		if got := ojson.GetBytes(body, "audit").Raw; got != `["once"]` {
			t.Errorf("turn %d repeated payload rules: %s", index, body)
		}
		if finalized.Load() != int32(index+1) || helps.PayloadConfigEvaluationCount()-beforeRules != int64(index+1) {
			t.Errorf("turn %d rule count: callbacks=%d evaluations=%d", index, finalized.Load(), helps.PayloadConfigEvaluationCount()-beforeRules)
		}
		if isSerial {
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					t.Fatalf("serial turn %d after terminal: %v", index, chunk.Err)
				}
			}
		}
	}
	cancel()
	for range result.Chunks {
	}
	if isSerial {
		exec.CloseExecutionSession(t.Name())
	}
	<-serverDone
	if changeSubject {
		t.Fatal("changed subject was not rejected")
	}
}

func TestCodexDeviceSerialSuccessorInstructions(t *testing.T) {
	nonIdempotent := config.PayloadConfig{Override: []config.PayloadRule{
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"instructions": "BASE!"}}}}, Params: map[string]any{"instructions": "BASE!!"}},
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"instructions": "BASE"}}}}, Params: map[string]any{"instructions": "BASE!"}},
	}}
	t.Run("missing_correct_parent_reapplies_rules_once", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","previous_response_id":"r1","input":[]}`, `"BASE!"`, false},
		}, false, true)
	})
	for _, explicit := range []string{`null`, `""`, `false`, `7`, `{}`, `[]`, `"NEW"`} {
		t.Run("explicit_"+strings.ReplaceAll(explicit, `"`, ""), func(t *testing.T) {
			runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
				{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
				{`{"type":"response.create","previous_response_id":"r0","instructions":` + explicit + `,"input":[]}`, explicit, false},
				{`{"type":"response.create","previous_response_id":"r1","input":[]}`, explicit, false},
			}, false, true)
		})
	}
	t.Run("root_and_absent_parent_do_not_inherit", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","model":"gpt-5.4","input":[]}`, "", false},
			{`{"type":"response.create","previous_response_id":"r1","input":[]}`, "", false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, "", false},
		}, false, true)
	})
	t.Run("older_parent_uses_last_request_settings", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","model":"gpt-5.4","instructions":"OTHER","input":[]}`, `"OTHER"`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `"OTHER"`, false},
		}, false, true)
	})
	t.Run("payload_delete_stays_deleted", func(t *testing.T) {
		rules := config.PayloadConfig{Filter: []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"instructions"}}}}
		runCodexDeviceSuccessorTurns(t, "device", rules, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, "", false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, "", false},
		}, false, true)
	})
	t.Run("managed_instructions_keep_existing_connection_contract", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[],"client_metadata":{"cpa_session_instructions":"start"}}`, `""`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `""`, false},
		}, false, true)
	})
	for _, scope := range []string{"off", "api_key", "siwc", "siwc_credential_oauth_request"} {
		t.Run(scope, func(t *testing.T) {
			want := `""`
			if scope == "siwc" {
				want = ""
			} else if scope == "siwc_credential_oauth_request" {
				want = `"BASE!"`
			}
			runCodexDeviceSuccessorTurns(t, scope, nonIdempotent, []codexDeviceSuccessorTurn{
				{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
				{`{"type":"response.create","previous_response_id":"r0","input":[]}`, want, false},
			}, false, true)
		})
	}
}

func TestCodexDeviceSuccessorSnapshotPrecedesImageGuidance(t *testing.T) {
	for _, raw := range []string{"", `"BASE"`, "null"} {
		for _, rule := range []string{"normal", "override", "filter"} {
			t.Run(fmt.Sprintf("raw=%s/%s", raw, rule), func(t *testing.T) {
				cfg := codexIdentityIntegrationConfig()
				cfg.DisableImageGeneration = config.DisableImageGenerationOff
				if rule == "override" {
					cfg.Payload.Override = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"instructions": "operator"}}}
				} else if rule == "filter" {
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"instructions"}}}
				}
				doc := ojson.NewDocString(`{"model":"gpt-5.5","input":[{"role":"user","content":"$imagegen draw a cat"}]}`)
				if raw != "" {
					_ = doc.SetRaw("instructions", raw)
				}
				exec := NewCodexWebsocketsExecutor(cfg)
				prepared, errPrepare := exec.prepareCodexWebsocketStream(t.Context(), codexIdentityIntegrationAuth("https://example.invalid"), core.Request{Model: "gpt-5.5", Payload: doc.Bytes()}, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse})
				if errPrepare != nil {
					t.Fatal(errPrepare)
				}
				if prepared.unconfiguredInstructions != raw {
					t.Fatalf("snapshot contains built-in guidance or configured output: got=%s want=%s", prepared.unconfiguredInstructions, raw)
				}
				instructions := ojson.GetBytes(prepared.clientBody, "instructions")
				switch rule {
				case "normal":
					if !strings.Contains(instructions.String(), "<cliproxy-codex-image-generation>") {
						t.Fatal("sample did not exercise image guidance")
					}
				case "override":
					if instructions.String() != "operator" {
						t.Fatal("image guidance replaced the final user override")
					}
				case "filter":
					if instructions.Exists() {
						t.Fatal("image guidance restored the final user deletion")
					}
				}
			})
		}
	}
}

func TestCodexDeviceSuccessorInstructionWindow(t *testing.T) {
	for _, serial := range []bool{false, true} {
		t.Run(fmt.Sprintf("serial=%t", serial), func(t *testing.T) {
			turns := make([]codexDeviceSuccessorTurn, 0, 20)
			for index := 0; index < 19; index++ {
				turns = append(turns, codexDeviceSuccessorTurn{
					payload:          fmt.Sprintf(`{"type":"response.create","model":"gpt-5.4","instructions":"VALUE-%d","input":[]}`, index),
					wantInstructions: fmt.Sprintf(`"VALUE-%d"`, index),
				})
			}
			turns = append(turns, codexDeviceSuccessorTurn{payload: `{"type":"response.create","previous_response_id":"r0","input":[]}`, wantInstructions: `"VALUE-18"`})
			runCodexDeviceSuccessorTurns(t, "device", config.PayloadConfig{}, turns, false, serial)
		})
	}
}

func TestCodexDeviceSerialSuccessorLifecycle(t *testing.T) {
	for _, boundary := range []string{"disconnect", "changed_subject", "cancel_inflight"} {
		t.Run(boundary, func(t *testing.T) {
			var sends atomic.Int32
			frames := make(chan []byte, 3)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if errUpgrade != nil {
					t.Error(errUpgrade)
					return
				}
				defer func() { _ = conn.Close() }()
				for {
					_, body, errRead := conn.ReadMessage()
					if errRead != nil {
						return
					}
					n := sends.Add(1)
					frames <- bytes.Clone(body)
					id := "owned-parent"
					if n > 1 {
						id = fmt.Sprintf("later-%d", n)
					}
					if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"output":[]}}`, id))); errWrite != nil {
						return
					}
					if ojson.GetBytes(body, "event_id").String() != "blocked" {
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","output":[]}}`, id))); errWrite != nil {
							return
						}
					}
				}
			}))
			defer server.Close()
			cfg := codexIdentityIntegrationConfig()
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			auth := codexIdentityIntegrationAuth(server.URL)
			ctx := core.WithDownstreamWebsocket(t.Context())
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name()}}
			root := core.Request{Model: "gpt-5.4", Payload: []byte(`{"instructions":"BASE","input":[]}`)}
			first, errFirst := exec.ExecuteStream(ctx, auth, root, opts)
			if errFirst != nil {
				t.Fatal(errFirst)
			}
			for chunk := range first.Chunks {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
			}
			<-frames
			sess := exec.getOrCreateSession(t.Name())
			sess.connMu.Lock()
			oldConn, oldBinding := sess.conn, sess.identityBinding
			raw, known := sess.successorInstructions.Lookup(oldConn, helps.CodexWebsocketInstructionOwner(auth, opts), oldBinding, "owned-parent")
			sess.connMu.Unlock()
			if !known || raw != `"BASE"` {
				t.Fatal("successful terminal did not retain the unconfigured parent")
			}
			next := core.Request{Model: "gpt-5.4", Payload: []byte(`{"type":"response.create","previous_response_id":"owned-parent","input":[]}`)}
			switch boundary {
			case "disconnect":
				exec.CloseExecutionSession(t.Name())
			case "changed_subject":
				auth = auth.Clone()
				auth.Metadata["account_id"] = "other-account"
			case "cancel_inflight":
				next.Payload = []byte(`{"type":"response.create","event_id":"blocked","previous_response_id":"owned-parent","instructions":"CANCELLED","input":[]}`)
				cancelCtx, cancel := context.WithCancel(ctx)
				second, errSecond := exec.ExecuteStream(core.WithRequiredUpstreamWebsocket(cancelCtx), auth, next, opts)
				if errSecond != nil {
					cancel()
					t.Fatal(errSecond)
				}
				chunk, ok := <-second.Chunks
				if !ok || chunk.Err != nil || ojson.GetBytes(chunk.Payload, "type").String() != "response.created" {
					cancel()
					t.Fatal("sample did not reach an active upstream response")
				}
				cancel()
				for range second.Chunks {
				}
				<-frames
				third, errThird := exec.ExecuteStream(core.WithRequiredUpstreamWebsocket(ctx), auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"type":"response.create","previous_response_id":"owned-parent","input":[]}`)}, opts)
				if errThird != nil {
					t.Fatal(errThird)
				}
				for chunk := range third.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
				}
				if got := ojson.GetBytes(<-frames, "instructions").String(); got != "BASE" {
					t.Fatalf("cancelled turn replaced or cleared a confirmed parent's instructions: %q", got)
				}
			}
			if boundary != "cancel_inflight" {
				_, errSecond := exec.ExecuteStream(core.WithRequiredUpstreamWebsocket(ctx), auth, next, opts)
				if !core.IsUpstreamWebsocketReplayRequired(errSecond) || sends.Load() != 1 {
					t.Fatalf("boundary did not stop the inherited send: err=%v sends=%d", errSecond, sends.Load())
				}
			}
			sess.connMu.Lock()
			_, known = sess.successorInstructions.Lookup(oldConn, helps.CodexWebsocketInstructionOwner(codexIdentityIntegrationAuth(server.URL), opts), oldBinding, "owned-parent")
			sess.connMu.Unlock()
			if known != (boundary == "cancel_inflight") {
				t.Fatalf("confirmed parent retention after %s = %t", boundary, known)
			}
		})
	}
}

func TestCodexDeviceDuplexSuccessorInstructions(t *testing.T) {
	nonIdempotent := config.PayloadConfig{Override: []config.PayloadRule{
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"instructions": "BASE!"}}}}, Params: map[string]any{"instructions": "BASE!!"}},
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"instructions": "BASE"}}}}, Params: map[string]any{"instructions": "BASE!"}},
	}}
	t.Run("missing_correct_parent_reapplies_rules_once", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","previous_response_id":"r1","input":[]}`, `"BASE!"`, false},
		}, false)
	})
	for _, explicit := range []string{`null`, `""`, `false`, `7`, `{}`, `[]`, `"NEW"`} {
		t.Run("explicit_"+strings.ReplaceAll(explicit, `"`, ""), func(t *testing.T) {
			runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
				{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
				{`{"type":"response.create","previous_response_id":"r0","instructions":` + explicit + `,"input":[]}`, explicit, false},
				{`{"type":"response.create","previous_response_id":"r1","input":[]}`, explicit, false},
			}, false)
		})
	}
	t.Run("root_and_absent_parent_never_fall_back_to_initial", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","model":"gpt-5.4","input":[]}`, "", false},
			{`{"type":"response.create","previous_response_id":"r1","input":[]}`, "", false},
			{`{"type":"response.append","input":[]}`, "", false},
		}, false)
	})
	t.Run("older_parent_uses_last_request_settings", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","model":"gpt-5.4","instructions":"OTHER","input":[]}`, `"OTHER"`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `"OTHER"`, false},
		}, false)
	})
	t.Run("unknown_real_parent_is_validated_upstream", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","previous_response_id":"foreign-response","instructions":"REJECTED","input":[]}`, `"REJECTED"`, true},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `"BASE!"`, false},
		}, false)
	})
	t.Run("payload_delete_stays_deleted", func(t *testing.T) {
		rules := config.PayloadConfig{Filter: []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"instructions"}}}}
		runCodexDeviceSuccessorTurns(t, "device", rules, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, "", false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, "", false},
		}, false)
	})
	t.Run("automatic_successor_retains_unconfigured_parent", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.steer","previous_response_id":"r0","input":"continue"}`, "", false},
			{`{"type":"response.create","previous_response_id":"r1","input":[]}`, `"BASE!"`, false},
		}, false)
	})
	t.Run("managed_instructions_keep_existing_connection_contract", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[],"client_metadata":{"cpa_session_instructions":"start"}}`, `""`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, `""`, false},
		}, false)
	})
	t.Run("changed_subject_stops_before_preparation", func(t *testing.T) {
		runCodexDeviceSuccessorTurns(t, "device", nonIdempotent, []codexDeviceSuccessorTurn{
			{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
			{`{"type":"response.create","previous_response_id":"r0","input":[]}`, "", false},
		}, true)
	})
	for _, scope := range []string{"off", "api_key", "siwc", "siwc_credential_oauth_request"} {
		t.Run(scope, func(t *testing.T) {
			want := `""`
			if scope == "siwc" {
				want = ""
			} else if scope == "siwc_credential_oauth_request" {
				want = `"BASE!"`
			}
			runCodexDeviceSuccessorTurns(t, scope, nonIdempotent, []codexDeviceSuccessorTurn{
				{`{"instructions":"BASE","input":[]}`, `"BASE!"`, false},
				{`{"type":"response.create","previous_response_id":"r0","input":[]}`, want, false},
			}, false)
		})
	}
}

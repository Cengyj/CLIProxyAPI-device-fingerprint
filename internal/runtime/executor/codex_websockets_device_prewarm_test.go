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

type codexDevicePrewarmFixture struct {
	t          *testing.T
	input      chan core.WebsocketInput
	chunks     <-chan core.StreamChunk
	frames     chan []byte
	sends      atomic.Int32
	handshakes atomic.Int32
	finalized  atomic.Int32
	parent     string
	lastAck    []byte
	cancel     context.CancelFunc
	live       atomic.Pointer[cliproxyauth.Auth]
	holdNext   atomic.Bool
	holding    chan struct{}
	release    chan struct{}
	done       chan struct{}
	ready      chan bool
}

func newCodexDevicePrewarmFixture(t *testing.T, scope string, waitingTool bool) *codexDevicePrewarmFixture {
	t.Helper()
	f := &codexDevicePrewarmFixture{
		t: t, input: make(chan core.WebsocketInput, 1), frames: make(chan []byte, 16),
		holding: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{}), ready: make(chan bool, 16),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		f.handshakes.Add(1)
		defer func() { _ = conn.Close() }()
		write := func(raw string) bool {
			if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(raw)); errWrite != nil {
				return false
			}
			return true
		}
		known := make(map[string]bool)
		for {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			n := f.sends.Add(1)
			f.frames <- bytes.Clone(body)
			parent := ojson.GetBytes(body, "previous_response_id").String()
			if parent != "" && !known[parent] {
				if !write(`{"type":"error","status":400,"error":{"code":"previous_response_not_found","message":"unknown upstream parent"}}`) {
					return
				}
				continue
			}
			if waitingTool && ojson.GetBytes(body, "type").String() == "response.steer" {
				if !write(fmt.Sprintf(`{"type":"response.steer.accepted","steer":{"id":"s1","previous_response_id":%q}}`, parent)) ||
					!write(fmt.Sprintf(`{"type":"response.steer.pending","steer":{"id":"s1","previous_response_id":%q},"reason":"waiting_for_required_input","required_input":[{"type":"function_call_output","call_id":"c1"}]}`, parent)) {
					return
				}
				continue
			}
			if waitingTool && n > 1 && (ojson.GetBytes(body, "input.0.call_id").String() != "c1" || ojson.GetBytes(body, "input.0.output").String() != "tool-result") {
				_ = write(`{"type":"error","status":400,"error":{"code":"invalid_tool_result","message":"tool result missing"}}`)
				continue
			}
			id := fmt.Sprintf("r%d", n)
			known[id] = true
			if !write(fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"previous_response_id":%q,"output":[]}}`, id, parent)) {
				return
			}
			if f.holdNext.CompareAndSwap(true, false) {
				close(f.holding)
				select {
				case <-f.release:
				case <-f.done:
					return
				}
			}
			output := "[]"
			if waitingTool && n == 1 {
				output = `[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"}]`
			}
			if !write(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","output":%s}}`, id, output)) {
				return
			}
		}
	}))
	cfg := codexIdentityIntegrationConfig()
	cfg.Codex.ResponseSteering = true
	cfg.Payload.Override = []config.PayloadRule{
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"instructions": "WARM!"}}}}, Params: map[string]any{"instructions": "WARM!!"}},
		{Models: []config.PayloadModelRule{{Name: "*", Match: []map[string]any{{"instructions": "WARM"}}}}, Params: map[string]any{"instructions": "WARM!"}},
		{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}},
	}
	auth := codexIdentityIntegrationAuth(server.URL)
	headers := codexIdentityIntegrationHeaders()
	switch scope {
	case "delete_input":
		cfg.Payload.Filter = []config.PayloadFilterRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: []string{"input"}}}
	case "override_input":
		cfg.Payload.OverrideRaw = []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"input": `[{"role":"user","content":"payload-only"}]`}}}
	case "off":
		cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
	case "api_key":
		auth.Attributes["api_key"] = "prewarm-api-key"
	case "siwc", "siwc_credential_oauth_request":
		auth.Metadata["use_siwc"] = true
		auth.Metadata["siwc"] = map[string]any{"access_token": "prewarm-siwc-token"}
		if scope == "siwc_credential_oauth_request" {
			headers.Set("User-Agent", "codex_cli_rs/0.134.0")
		}
	}
	exec := NewCodexWebsocketsExecutor(cfg)
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	exec.duplexStateObserver = func(event string, ready bool) {
		if event == "prewarm_wait" {
			select {
			case f.ready <- ready:
			default:
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.cancel = cancel
	f.live.Store(auth.Clone())
	ctx = cliproxyauth.WithWebsocketAuthSnapshot(ctx, func(id string) (*cliproxyauth.Auth, bool) {
		current := f.live.Load()
		return current, current != nil && id == current.ID
	})
	ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), f.input)
	t.Cleanup(func() {
		cancel()
		close(f.done)
		if f.chunks != nil {
			for range f.chunks {
			}
		}
		exec.CloseExecutionSession(t.Name())
		server.Close()
	})
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: headers, Metadata: map[string]any{
		core.ExecutionSessionMetadataKey: t.Name(), core.CallerScopeMetadataKey: t.Name(),
		core.FinalizedResponseFormatCallbackMetadataKey: func(string) { f.finalized.Add(1) },
	}}
	result, errExecute := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"instructions":"BASE","input":[]}`)}, opts)
	if errExecute != nil {
		t.Fatal(errExecute)
	}
	f.chunks = result.Chunks
	f.parent = ojson.GetBytes(f.readUntil("response.completed"), "response.id").String()
	<-f.frames
	return f
}

func (f *codexDevicePrewarmFixture) submit(raw string) {
	f.t.Helper()
	f.input <- core.WebsocketInput{Payload: []byte(raw)}
}

func (f *codexDevicePrewarmFixture) readUntil(kind string) []byte {
	f.t.Helper()
	for chunk := range f.chunks {
		if chunk.Err != nil {
			f.t.Fatal(chunk.Err)
		}
		event := ojson.GetBytes(chunk.Payload, "type").String()
		if event == kind {
			return chunk.Payload
		}
		if event == "error" {
			f.t.Fatalf("unexpected error waiting for %s: %s", kind, chunk.Payload)
		}
	}
	f.t.Fatalf("stream ended before %s", kind)
	return nil
}

func (f *codexDevicePrewarmFixture) localAck(raw string) string {
	f.t.Helper()
	beforeSends, beforeRules, beforeFinalized := f.sends.Load(), helps.PayloadConfigEvaluationCount(), f.finalized.Load()
	f.submit(raw)
	return f.readLocalAck(beforeSends, beforeRules, beforeFinalized)
}

func (f *codexDevicePrewarmFixture) readLocalAck(beforeSends int32, beforeRules int64, beforeFinalized int32) string {
	f.t.Helper()
	created := f.readUntil("response.created")
	completed := f.readUntil("response.completed")
	f.lastAck = bytes.Clone(completed)
	id := ojson.GetBytes(created, "response.id").String()
	if !strings.HasPrefix(id, "resp_prewarm_") || id != ojson.GetBytes(completed, "response.id").String() ||
		ojson.GetBytes(created, "sequence_number").Int() != 0 || ojson.GetBytes(completed, "sequence_number").Int() != 1 ||
		ojson.GetBytes(completed, "response.status").String() != "completed" || ojson.GetBytes(completed, "response.output").Raw != "[]" ||
		ojson.GetBytes(completed, "response.usage.total_tokens").Int() != 0 || !ojson.GetBytes(completed, "response.usage.total_tokens").Exists() ||
		ojson.GetBytes(created, "response.created_at").Raw != ojson.GetBytes(completed, "response.created_at").Raw {
		f.t.Fatalf("invalid local prewarm lifecycle: %s / %s", created, completed)
	}
	if f.sends.Load() != beforeSends || helps.PayloadConfigEvaluationCount() != beforeRules || f.finalized.Load() != beforeFinalized {
		f.t.Fatalf("prewarm sent or prepared a model request: sends=%d/%d rules=%d/%d finalized=%d/%d", f.sends.Load(), beforeSends, helps.PayloadConfigEvaluationCount(), beforeRules, f.finalized.Load(), beforeFinalized)
	}
	return id
}

func TestCodexDeviceDuplexPrewarm(t *testing.T) {
	for _, input := range []string{"", `null`, `"warm text"`, `{}`, `[]`, `[{"role":"user","content":"warm array"}]`} {
		t.Run("input="+input, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			doc := ojson.NewDocString(`{"type":"response.create","model":"gpt-5.4","generate":false,"instructions":"WARM"}`)
			if input != "" {
				_ = doc.SetRaw("input", input)
			}
			id := f.localAck(doc.String())
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[]}`, id))
			errPayload := f.readUntil("error")
			rejected := <-f.frames
			if ojson.GetBytes(errPayload, "error.code").String() != "previous_response_not_found" || ojson.GetBytes(errPayload, "status").Int() != 400 || f.sends.Load() != 2 || f.finalized.Load() != 2 || f.handshakes.Load() != 1 ||
				ojson.GetBytes(rejected, "previous_response_id").String() != id || ojson.GetBytes(rejected, "input").Raw != `[]` || ojson.GetBytes(rejected, "audit").Raw != `["once"]` {
				t.Fatalf("synthetic parent did not reach its bound upstream unchanged: %s / %s", rejected, errPayload)
			}
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[{"role":"user","content":"actual delta"}]}`, f.parent))
			f.readUntil("response.completed")
			body := <-f.frames
			if ojson.GetBytes(body, "instructions").String() != "WARM!" || ojson.GetBytes(body, "input.#").Int() != 1 || strings.Contains(string(body), "warm array") || ojson.GetBytes(body, "audit").Raw != `["once"]` {
				t.Fatalf("real-parent continuation did not use the unsent, unconfigured last settings: %s", body)
			}
		})
	}
	t.Run("external_synthetic_is_validated_upstream", func(t *testing.T) {
		f := newCodexDevicePrewarmFixture(t, "device", false)
		id := "resp_prewarm_external"
		f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[]}`, id))
		errPayload := f.readUntil("error")
		body := <-f.frames
		if ojson.GetBytes(errPayload, "status").Int() != 400 || ojson.GetBytes(errPayload, "error.code").String() != "previous_response_not_found" ||
			ojson.GetBytes(body, "previous_response_id").String() != id || ojson.GetBytes(body, "input").Raw != `[]` ||
			f.sends.Load() != 2 || f.finalized.Load() != 2 || f.handshakes.Load() != 1 {
			t.Fatalf("unknown synthetic parent bypassed ordinary bound validation: %s / %s", body, errPayload)
		}
	})
	for _, generate := range []string{"false", "null", "0", `"false"`, `"invalid"`, "{}", "[]"} {
		t.Run("generate="+generate, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			f.localAck(`{"type":"response.create","model":"gpt-5.4","generate":` + generate + `,"input":[]}`)
		})
	}
	for _, scope := range []string{"off", "api_key", "siwc", "siwc_credential_oauth_request"} {
		t.Run(scope, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, scope, false)
			if scope == "siwc_credential_oauth_request" {
				f.localAck(`{"type":"response.create","model":"gpt-5.4","generate":false,"input":[]}`)
				return
			}
			f.submit(`{"type":"response.create","model":"gpt-5.4","generate":false,"input":[]}`)
			f.readUntil("response.completed")
			<-f.frames
			if f.sends.Load() != 2 || f.finalized.Load() != 2 {
				t.Fatal("excluded request was intercepted locally")
			}
		})
	}
	t.Run("generate_true_is_sent", func(t *testing.T) {
		f := newCodexDevicePrewarmFixture(t, "device", false)
		f.submit(`{"type":"response.create","model":"gpt-5.4","generate":true,"input":[]}`)
		f.readUntil("response.completed")
		if !ojson.GetBytes(<-f.frames, "generate").Bool() || f.sends.Load() != 2 || f.finalized.Load() != 2 {
			t.Fatal("generate true was intercepted")
		}
	})
	t.Run("unknown_real_parent_ack_then_upstream_rejection", func(t *testing.T) {
		f := newCodexDevicePrewarmFixture(t, "device", false)
		f.localAck(`{"type":"response.create","previous_response_id":"unknown","generate":false,"instructions":"WARM","input":[]}`)
		f.submit(`{"type":"response.create","previous_response_id":"unknown","input":[]}`)
		errPayload := f.readUntil("error")
		body := <-f.frames
		if ojson.GetBytes(errPayload, "error.code").String() != "previous_response_not_found" || ojson.GetBytes(body, "instructions").String() != "WARM!" || f.sends.Load() != 2 {
			t.Fatalf("real parent bypassed upstream validation: %s / %s", body, errPayload)
		}
	})
	t.Run("waiting_steer_tool_result_survives_prewarm", func(t *testing.T) {
		f := newCodexDevicePrewarmFixture(t, "device", true)
		f.submit(fmt.Sprintf(`{"type":"response.steer","previous_response_id":%q,"input":"use tool"}`, f.parent))
		f.readUntil("response.steer.pending")
		<-f.frames
		f.localAck(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"generate":false,"instructions":"WARM","input":[]}`, f.parent))
		f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[{"type":"function_call_output","call_id":"c1","output":"tool-result"}]}`, f.parent))
		f.readUntil("response.completed")
		body := <-f.frames
		if ojson.GetBytes(body, "instructions").String() != "WARM!" || f.sends.Load() != 3 || f.finalized.Load() != 3 {
			t.Fatalf("prewarm damaged the pending tool continuation: %s", body)
		}
	})
}

func TestCodexDeviceDuplexPrewarmAppend(t *testing.T) {
	const nextInput = `[{"type":"message","id":"same-item","role":"user","content":"next"}]`
	for _, tc := range []struct {
		name, warm, want string
		withParent       bool
	}{
		{"missing", "", nextInput, false},
		{"null", "null", nextInput, false},
		{"empty", `[]`, nextInput, false},
		{"duplicate_id", `[{"type":"message","id":"same-item","role":"user","content":"warm"}]`, `[{"type":"message","id":"same-item","role":"user","content":"warm"},{"type":"message","id":"same-item","role":"user","content":"next"}]`, false},
		{"warm_had_real_parent", `[{"role":"user","content":"warm delta"}]`, `[{"role":"user","content":"warm delta"},{"type":"message","id":"same-item","role":"user","content":"next"}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			warm := ojson.NewDocString(`{"type":"response.create","model":"gpt-5.4","generate":false,"instructions":"WARM"}`)
			if tc.warm != "" {
				_ = warm.SetRaw("input", tc.warm)
			}
			if tc.withParent {
				_ = warm.Set("previous_response_id", f.parent)
			}
			f.localAck(warm.String())
			f.submit(`{"type":"response.append","input":` + nextInput + `}`)
			f.readUntil("response.completed")
			body := <-f.frames
			if ojson.GetBytes(body, "previous_response_id").Exists() || ojson.GetBytes(body, "input").Raw != tc.want || ojson.GetBytes(body, "instructions").String() != "WARM!" || ojson.GetBytes(body, "audit").Raw != `["once"]` || f.sends.Load() != 2 || f.finalized.Load() != 2 || f.handshakes.Load() != 1 {
				t.Fatalf("implicit prewarm append did not materialize the source vector once: %s", body)
			}
		})
	}
	for _, warm := range []string{`"text"`, `{}`} {
		t.Run("invalid_warm="+warm, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			f.localAck(`{"type":"response.create","model":"gpt-5.4","generate":false,"instructions":"WARM","input":` + warm + `}`)
			f.submit(`{"type":"response.append","input":[]}`)
			errPayload := f.readUntil("error")
			if ojson.GetBytes(errPayload, "status").Int() != 400 || ojson.GetBytes(errPayload, "error.param").String() != "input" || f.sends.Load() != 1 || f.finalized.Load() != 1 {
				t.Fatalf("non-array prewarm materialized or sent: %s", errPayload)
			}
		})
	}
	for _, scope := range []string{"delete_input", "override_input"} {
		t.Run(scope+"_after_merge", func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, scope, false)
			f.localAck(`{"type":"response.create","model":"gpt-5.4","generate":false,"instructions":"WARM","input":[{"role":"user","content":"warm"}]}`)
			f.submit(`{"type":"response.append","input":` + nextInput + `}`)
			f.readUntil("response.completed")
			body := <-f.frames
			want := ""
			if scope == "override_input" {
				want = `[{"role":"user","content":"payload-only"}]`
			}
			if ojson.GetBytes(body, "input").Raw != want || ojson.GetBytes(body, "audit").Raw != `["once"]` || f.sends.Load() != 2 || f.finalized.Load() != 2 {
				t.Fatalf("prewarm merge ran after user payload rules: %s", body)
			}
		})
	}
	t.Run("consecutive_local_append", func(t *testing.T) {
		f := newCodexDevicePrewarmFixture(t, "device", false)
		f.localAck(`{"type":"response.create","model":"gpt-5.4","generate":false,"instructions":"WARM","input":[{"role":"user","content":"warm-1"}]}`)
		f.localAck(`{"type":"response.append","generate":false,"input":[{"role":"user","content":"warm-2"}]}`)
		f.submit(`{"type":"response.append","input":[{"role":"user","content":"next"}]}`)
		f.readUntil("response.completed")
		body := <-f.frames
		if ojson.GetBytes(body, "input").Raw != `[{"role":"user","content":"warm-1"},{"role":"user","content":"warm-2"},{"role":"user","content":"next"}]` || ojson.GetBytes(body, "previous_response_id").Exists() || f.sends.Load() != 2 || f.finalized.Load() != 2 {
			t.Fatalf("consecutive prewarms repeated or lost unsent input: %s", body)
		}
	})
	t.Run("waiting_steer_append_keeps_required_real_parent", func(t *testing.T) {
		f := newCodexDevicePrewarmFixture(t, "device", true)
		f.submit(fmt.Sprintf(`{"type":"response.steer","previous_response_id":%q,"input":"use tool"}`, f.parent))
		f.readUntil("response.steer.pending")
		<-f.frames
		f.localAck(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"generate":false,"instructions":"WARM","input":[{"role":"user","content":"unsent warm"}]}`, f.parent))
		f.submit(`{"type":"response.append","input":[{"type":"function_call_output","call_id":"c1","output":"tool-result"}]}`)
		f.readUntil("response.completed")
		body := <-f.frames
		if ojson.GetBytes(body, "previous_response_id").String() != f.parent || ojson.GetBytes(body, "input.#").Int() != 1 || ojson.GetBytes(body, "input.0.call_id").String() != "c1" || f.sends.Load() != 3 || f.finalized.Load() != 3 {
			t.Fatalf("prewarm materialization bypassed the existing steering parent constraint: %s", body)
		}
	})
}

func TestCodexDeviceDuplexPrewarmActiveLifecycle(t *testing.T) {
	for _, outcome := range []string{"complete", "cancel", "subject_change", "token_rotation"} {
		t.Run(outcome, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			f.holdNext.Store(true)
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"instructions":"ACTIVE","input":[]}`, f.parent))
			created := f.readUntil("response.created")
			actualParent := ojson.GetBytes(created, "response.id").String()
			<-f.frames
			<-f.holding
			beforeSends, beforeRules, beforeFinalized := f.sends.Load(), helps.PayloadConfigEvaluationCount(), f.finalized.Load()
			f.submit(`{"type":"response.create","model":"gpt-5.4","generate":false,"instructions":"WARM","input":[]}`)
			if ready := <-f.ready; ready {
				t.Fatal("prewarm did not wait for the active response")
			}
			select {
			case chunk := <-f.chunks:
				t.Fatalf("prewarm emitted before the active response finished: %+v", chunk)
			default:
			}
			if outcome == "subject_change" || outcome == "token_rotation" {
				changed := f.live.Load().Clone()
				if outcome == "subject_change" {
					changed.Metadata["account_id"] = "prewarm-different-account"
				} else {
					changed.Metadata["access_token"] = "prewarm-rotated-token"
				}
				f.live.Store(changed)
			}
			if outcome == "cancel" {
				f.cancel()
			}
			close(f.release)
			if outcome == "cancel" || outcome == "subject_change" {
				replayRequired := false
				for chunk := range f.chunks {
					if strings.HasPrefix(ojson.GetBytes(chunk.Payload, "response.id").String(), "resp_prewarm_") {
						t.Fatalf("prewarm was acknowledged after %s: %s", outcome, chunk.Payload)
					}
					if chunk.Err != nil && core.IsUpstreamWebsocketReplayRequired(chunk.Err) {
						replayRequired = true
					}
				}
				if outcome == "subject_change" && !replayRequired {
					t.Fatal("subject change did not require replay")
				}
				if f.sends.Load() != beforeSends || helps.PayloadConfigEvaluationCount() != beforeRules || f.finalized.Load() != beforeFinalized {
					t.Fatal("waiting prewarm generated a model attempt")
				}
				return
			}
			f.readUntil("response.completed")
			f.readLocalAck(beforeSends, beforeRules, beforeFinalized)
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[]}`, actualParent))
			f.readUntil("response.completed")
			body := <-f.frames
			if ojson.GetBytes(body, "instructions").String() != "WARM!" || f.sends.Load() != 3 || f.finalized.Load() != 3 {
				t.Fatalf("post-prewarm continuation lost raw settings: %s", body)
			}
		})
	}
}

func TestCodexDeviceDuplexRequestValidation(t *testing.T) {
	for _, generate := range []bool{false, true} {
		for _, model := range []string{"", "null", `""`, `"  "`} {
			t.Run(fmt.Sprintf("new_root_generate=%t_model=%s", generate, model), func(t *testing.T) {
				f := newCodexDevicePrewarmFixture(t, "device", false)
				doc := ojson.NewDocString(`{"type":"response.create","input":[],"instructions":"INVALID"}`)
				_ = doc.Set("generate", generate)
				if model != "" {
					_ = doc.SetRaw("model", model)
				}
				beforeRules := helps.PayloadConfigEvaluationCount()
				f.submit(doc.String())
				errPayload := f.readUntil("error")
				if ojson.GetBytes(errPayload, "status").Int() != 400 || ojson.GetBytes(errPayload, "error.param").String() != "model" || f.sends.Load() != 1 || f.finalized.Load() != 1 || helps.PayloadConfigEvaluationCount() != beforeRules {
					t.Fatalf("invalid new root prepared or sent: %s", errPayload)
				}
				f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[]}`, f.parent))
				f.readUntil("response.completed")
				if body := <-f.frames; ojson.GetBytes(body, "instructions").String() != "BASE" {
					t.Fatalf("rejected request replaced latest settings: %s", body)
				}
			})
		}
		for _, kind := range []string{"response.create", "response.append"} {
			for _, input := range []string{"", "null", `"text"`, "{}", "1", "false"} {
				t.Run(fmt.Sprintf("subsequent_generate=%t_kind=%s_input=%s", generate, kind, input), func(t *testing.T) {
					f := newCodexDevicePrewarmFixture(t, "device", false)
					doc := ojson.NewDocString(`{}`)
					_ = doc.Set("type", kind)
					_ = doc.Set("previous_response_id", f.parent)
					_ = doc.Set("generate", generate)
					if input != "" {
						_ = doc.SetRaw("input", input)
					}
					beforeRules := helps.PayloadConfigEvaluationCount()
					f.submit(doc.String())
					errPayload := f.readUntil("error")
					if ojson.GetBytes(errPayload, "status").Int() != 400 || ojson.GetBytes(errPayload, "error.param").String() != "input" || f.sends.Load() != 1 || f.finalized.Load() != 1 || helps.PayloadConfigEvaluationCount() != beforeRules {
						t.Fatalf("non-array continuation prepared or sent: %s", errPayload)
					}
				})
			}
		}
	}
	for _, model := range []string{"null", `""`, `"  "`} {
		t.Run("subsequent_explicit_empty_model="+model, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			f.localAck(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"model":%s,"generate":false,"input":[]}`, f.parent, model))
			if ojson.GetBytes(f.lastAck, "response.model").Exists() {
				t.Fatalf("prewarm restored an explicitly empty model: %s", f.lastAck)
			}
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[]}`, f.parent))
			errPayload := f.readUntil("error")
			if ojson.GetBytes(errPayload, "status").Int() != 502 || f.sends.Load() != 1 || f.finalized.Load() != 1 {
				t.Fatalf("empty last model silently inherited bound model: %s", errPayload)
			}
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"model":"gpt-5.4","input":[]}`, f.parent))
			f.readUntil("response.completed")
			<-f.frames
		})
		t.Run("generating_explicit_empty_model="+model, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, "device", false)
			f.submit(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"model":%s,"input":[]}`, f.parent, model))
			errPayload := f.readUntil("error")
			if ojson.GetBytes(errPayload, "status").Int() != 502 || f.sends.Load() != 1 || f.finalized.Load() != 1 {
				t.Fatalf("explicit empty model silently inherited bound model: %s", errPayload)
			}
		})
	}
	for _, scope := range []string{"off", "api_key", "siwc"} {
		t.Run("excluded_missing_model="+scope, func(t *testing.T) {
			f := newCodexDevicePrewarmFixture(t, scope, false)
			f.submit(`{"type":"response.create","input":[]}`)
			f.readUntil("response.completed")
			<-f.frames
			if f.sends.Load() != 2 || f.finalized.Load() != 2 {
				t.Fatal("excluded request acquired new validation")
			}
		})
	}
}

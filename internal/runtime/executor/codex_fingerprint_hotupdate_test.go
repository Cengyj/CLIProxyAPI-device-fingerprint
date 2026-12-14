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
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type fingerprintWebsocketCapture struct {
	connection int32
	headers    http.Header
	body       []byte
	responseID string
}

func fingerprintWebsocketServer(t *testing.T, holdFirst ...<-chan struct{}) (*httptest.Server, <-chan fingerprintWebsocketCapture) {
	t.Helper()
	captures := make(chan fingerprintWebsocketCapture, 32)
	var connections atomic.Int32
	var responses atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		connection := connections.Add(1)
		defer func() { _ = conn.Close() }()
		for {
			_, body, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			responseID := fmt.Sprintf("response_%d", responses.Add(1))
			captures <- fingerprintWebsocketCapture{connection, r.Header.Clone(), body, responseID}
			for _, kind := range []string{"response.created", "response.completed"} {
				if kind == "response.completed" && responseID == "response_1" && len(holdFirst) > 0 {
					<-holdFirst[0]
				}
				frame := fmt.Sprintf(`{"type":%q,"response":{"id":%q,"status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`, kind, responseID)
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(frame)); errWrite != nil {
					return
				}
			}
		}
	}))
	return server, captures
}

func fingerprintWebsocketConfig(mode config.CodexFingerprintMode) *config.Config {
	return &config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: mode}}, SDKConfig: config.SDKConfig{DisableImageGeneration: config.DisableImageGenerationAll}}
}

func runFingerprintWebsocketTurn(t *testing.T, exec *CodexWebsocketsExecutor, auth *cliproxyauth.Auth, sessionID string, previous string, required, stream bool, captures <-chan fingerprintWebsocketCapture, turnMetadata ...string) fingerprintWebsocketCapture {
	t.Helper()
	doc := ojson.NewDocString(`{"model":"gpt-6-astra","input":[],"client_metadata":{"unknown":"preserved"}}`)
	if previous != "" {
		if errSet := doc.Set("previous_response_id", previous); errSet != nil {
			t.Fatal(errSet)
		}
	}
	ctx := core.WithDownstreamWebsocket(t.Context())
	if required {
		ctx = core.WithRequiredUpstreamWebsocket(ctx)
	}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"client-session"}, "Thread-Id": {"client-thread"}}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: sessionID}}
	if len(turnMetadata) > 0 {
		opts.Headers.Set("X-Codex-Turn-Metadata", turnMetadata[0])
	}
	req := core.Request{Model: "gpt-6-astra", Payload: doc.Bytes(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: sessionID}}
	if stream {
		result, errExecute := exec.ExecuteStream(ctx, auth, req, opts)
		if errExecute != nil {
			t.Fatal(errExecute)
		}
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
		}
	} else if _, errExecute := exec.Execute(ctx, auth, req, opts); errExecute != nil {
		t.Fatal(errExecute)
	}
	return <-captures
}

func TestCodexFingerprintWebsocketBoundHotUpdateAndSafeAdoption(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name     string
			before   config.CodexFingerprintMode
			after    config.CodexFingerprintMode
			reset    bool
			override bool
		}{
			{"session_to_full", config.CodexFingerprintSession, config.CodexFingerprintFull, false, false},
			{"session_to_off", config.CodexFingerprintSession, config.CodexFingerprintOff, false, false},
			{"off_to_full", config.CodexFingerprintOff, config.CodexFingerprintFull, false, false},
			{"seed_reset", config.CodexFingerprintSession, config.CodexFingerprintSession, true, false},
			{"installation_override", config.CodexFingerprintFull, config.CodexFingerprintFull, false, true},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				server, captures := fingerprintWebsocketServer(t)
				defer server.Close()
				store := &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				before := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(tc.before))
				before.store = store
				defer before.CloseExecutionSession(t.Name())
				auth := fingerprintExecutorAuth(server.URL)
				first := runFingerprintWebsocketTurn(t, before, auth, t.Name(), "", false, stream, captures)
				after := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(tc.after))
				after.store = store
				updated := auth.Clone()
				if tc.reset {
					updated.Metadata["codex_fingerprint"] = map[string]any{"seed": "11223344-5566-7788-99aa-bbccddeeff00", "algorithm_version": 1}
				}
				if tc.override {
					updated.Metadata["codex_fingerprint"] = map[string]any{"seed": fingerprintFixtureSeed, "algorithm_version": 1, "installation_id": "operator-installation"}
				}
				bound := runFingerprintWebsocketTurn(t, after, updated, t.Name(), "response_1", true, stream, captures)
				if bound.connection != first.connection {
					t.Fatal("hot update interrupted the existing response chain")
				}
				if ojson.GetBytes(bound.body, "previous_response_id").String() != "response_1" {
					t.Fatal("fingerprint changed response ownership")
				}
				for _, field := range []string{"x-codex-installation-id", "session_id", "thread_id", "x-codex-window-id"} {
					if ojson.GetBytes(bound.body, "client_metadata."+field).Raw != ojson.GetBytes(first.body, "client_metadata."+field).Raw {
						t.Fatalf("bound chain changed stable field %s: first=%s bound=%s", field, first.body, bound.body)
					}
				}
				if tc.before.Capabilities().Turn {
					oldTurn := ojson.GetBytes(first.body, "client_metadata.turn_id").String()
					newTurn := ojson.GetBytes(bound.body, "client_metadata.turn_id").String()
					if oldTurn == "" || newTurn == "" || oldTurn == newTurn {
						t.Fatal("new create did not get a fresh turn on the preserved identity")
					}
					if ojson.GetBytes(bound.body, "prompt_cache_key").String() != ojson.GetBytes(bound.body, "client_metadata.session_id").String() {
						t.Fatal("pinned automatic cache key drifted from the preserved session")
					}
				} else if ojson.GetBytes(bound.body, "client_metadata.turn_id").Exists() {
					t.Fatal("off continuation adopted enabled turn identity before a safe boundary")
				}
				fresh := runFingerprintWebsocketTurn(t, after, updated, t.Name(), "", false, stream, captures)
				if fresh.connection == first.connection {
					t.Fatal("independent full-context turn reused stale connection identity")
				}
				if tc.after.Capabilities().Enabled {
					if fresh.headers.Get("User-Agent") != helps.CodexFingerprintUserAgent || fresh.headers.Get("X-Codex-Installation-Id") == "" {
						t.Fatal("new execution did not adopt enabled identity")
					}
					if tc.reset || tc.override {
						if fresh.headers.Get("X-Codex-Installation-Id") == first.headers.Get("X-Codex-Installation-Id") {
							t.Fatal("new execution did not adopt replacement installation")
						}
					}
				} else if fresh.headers.Get("X-Codex-Installation-Id") != "" || ojson.GetBytes(fresh.body, "client_metadata.turn_id").Exists() {
					t.Fatal("new off execution retained the old fingerprint")
				}
			})
		}
	}
}

func TestCodexFingerprintWebsocketExactMetadataReuse(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			server, captures := fingerprintWebsocketServer(t)
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(config.CodexFingerprintSession))
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			auth := fingerprintExecutorAuth(server.URL)
			const (
				firstInt  = "9007199254740992"
				secondInt = "9007199254740993"
				firstFrac = "0.123456789012345678901"
				lastFrac  = "0.123456789012345678902"
			)
			turn := func(label, number, fraction, previous string, reverse bool, wantConn int32, wantNumber, wantFraction string) fingerprintWebsocketCapture {
				t.Helper()
				metadata := fmt.Sprintf(`{"custom":{"n":%s,"f":%s},"note":"a","turn_id":%q}`, number, fraction, label)
				if reverse {
					metadata = fmt.Sprintf(`{"turn_id":%q,"note":"\u0061","custom":{"f":%s,"n":%s}}`, label, fraction, number)
				}
				got := runFingerprintWebsocketTurn(t, exec, auth, t.Name(), previous, previous != "", stream, captures, metadata)
				handshake := ojson.Parse(got.headers.Get("X-Codex-Turn-Metadata"))
				n, f := handshake.Get("custom.n").Raw, handshake.Get("custom.f").Raw
				gotPrevious := ojson.GetBytes(got.body, "previous_response_id").String()
				t.Logf("stage=%s connection=%d source_n=%s source_f=%s handshake_n=%s handshake_f=%s previous=%q response=%s", label, got.connection, number, fraction, n, f, gotPrevious, got.responseID)
				if got.connection != wantConn || n != wantNumber || f != wantFraction || gotPrevious != previous {
					t.Errorf("%s: want connection %d with n=%s f=%s previous=%q", label, wantConn, wantNumber, wantFraction, previous)
				}
				return got
			}
			first := turn("cold", firstInt, firstFrac, "", false, 1, firstInt, firstFrac)
			warm := turn("warm", firstInt, firstFrac, "", true, 1, firstInt, firstFrac)
			if firstU, warmU := ojson.GetBytes(first.body, "client_metadata.turn_id").String(), ojson.GetBytes(warm.body, "client_metadata.turn_id").String(); firstU == "" || warmU == "" || firstU == warmU {
				t.Error("reusing a handshake did not preserve distinct business turns")
			}
			turn("bound", secondInt, firstFrac, warm.responseID, false, 1, firstInt, firstFrac)
			turn("new_integer", secondInt, firstFrac, "", false, 2, secondInt, firstFrac)
			turn("same_integer", secondInt, firstFrac, "", true, 2, secondInt, firstFrac)
			turn("new_fraction", secondInt, lastFrac, "", false, 3, secondInt, lastFrac)
		})
	}
}

func TestCodexFingerprintWebsocketActiveMetadataIsolation(t *testing.T) {
	release := make(chan struct{})
	server, captures := fingerprintWebsocketServer(t, release)
	defer server.Close()
	exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(config.CodexFingerprintSession))
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	auth := fingerprintExecutorAuth(server.URL)
	firstSession, otherSession := t.Name()+"/first", t.Name()+"/other"
	defer exec.CloseExecutionSession(firstSession)
	defer exec.CloseExecutionSession(otherSession)
	// Release the held response before session teardown, even on a failed dial.
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	const firstNumber, nextNumber = "9007199254740992", "9007199254740993"
	type outcome struct {
		terminalID string
		err        error
	}
	run := func(session, number string) (<-chan struct{}, <-chan outcome) {
		started := make(chan struct{})
		done := make(chan outcome, 1)
		// The conductor supplies each attempt a separate mutable credential view.
		attemptAuth := auth.Clone()
		go func() {
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
				Headers: http.Header{"Session-Id": {"common-s"}, "Thread-Id": {"common-t"},
					"X-Codex-Turn-Metadata": {fmt.Sprintf(`{"custom":{"n":%s}}`, number)}},
				Metadata: map[string]any{core.ExecutionSessionMetadataKey: session}}
			req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[]}`), Metadata: opts.Metadata}
			close(started)
			stream, errStream := exec.ExecuteStream(core.WithDownstreamWebsocket(t.Context()), attemptAuth, req, opts)
			if errStream != nil {
				done <- outcome{err: errStream}
				return
			}
			var terminalID string
			for chunk := range stream.Chunks {
				if chunk.Err != nil {
					done <- outcome{err: chunk.Err}
					return
				}
				for _, line := range bytes.Split(chunk.Payload, []byte("\n")) {
					data := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
					if ojson.GetBytes(data, "type").String() == "response.completed" {
						terminalID = ojson.GetBytes(data, "response.id").String()
					}
				}
			}
			done <- outcome{terminalID: terminalID}
		}()
		return started, done
	}
	_, firstDone := run(firstSession, firstNumber)
	var first fingerprintWebsocketCapture
	select {
	case first = <-captures:
	case early := <-firstDone:
		t.Fatalf("first stream ended before the held frame: id=%q err=%v", early.terminalID, early.err)
	}
	sess := exec.getOrCreateSession(firstSession)
	if sess.reqMu.TryLock() {
		sess.reqMu.Unlock()
		t.Fatal("active stream released its session request lock")
	}
	waiting, nextDone := run(firstSession, nextNumber)
	<-waiting
	_, otherDone := run(otherSession, firstNumber)
	otherResult := <-otherDone
	if otherResult.err != nil {
		t.Fatalf("independent stream failed: %v", otherResult.err)
	}
	other := <-captures
	close(release)
	release = nil
	firstResult, nextResult := <-firstDone, <-nextDone
	if nextResult.err != nil {
		t.Fatalf("queued stream failed: %v", nextResult.err)
	}
	next := <-captures
	for _, pair := range []struct {
		wire   fingerprintWebsocketCapture
		result outcome
	}{{first, firstResult}, {other, otherResult}, {next, nextResult}} {
		if pair.result.err != nil || pair.result.terminalID != pair.wire.responseID {
			t.Fatalf("response on connection %d expected %s, got %+v", pair.wire.connection, pair.wire.responseID, pair.result)
		}
	}
	if other.connection == first.connection || next.connection == first.connection || next.connection == other.connection || ojson.Get(next.headers.Get("X-Codex-Turn-Metadata"), "custom.n").Raw != nextNumber {
		t.Fatal("independent create did not adopt a fresh handshake at the safe boundary")
	}
	firstThread, otherThread := ojson.GetBytes(first.body, "client_metadata.thread_id").String(), ojson.GetBytes(other.body, "client_metadata.thread_id").String()
	if firstThread == "" || firstThread != otherThread {
		t.Fatal("identical source identities did not converge across independent execution sessions")
	}
	t.Logf("held=%d/%s concurrent_other=%d/%s after_release=%d/%s", first.connection, first.responseID, other.connection, other.responseID, next.connection, next.responseID)
}

func TestCodexFingerprintPinnedTurnRetryAndOffConnection(t *testing.T) {
	auth := fingerprintExecutorAuth("https://chatgpt.com/backend-api/codex")
	settings, errSettings := cliproxyauth.ResolveCodexFingerprint(fingerprintWebsocketConfig(config.CodexFingerprintSession), auth)
	if errSettings != nil {
		t.Fatal(errSettings)
	}
	stable, errSnapshot := helps.NewCodexFingerprintSnapshot(settings, auth.ID, helps.CodexFingerprintInput{Session: "original-session", Thread: "original-thread"}, nil, nil)
	if errSnapshot != nil {
		t.Fatal(errSnapshot)
	}
	ctx := core.WithCodexFingerprintOperation(context.Background(), &core.CodexFingerprintOperation{})
	first, errPin := helps.WithPinnedCodexFingerprintTurn(ctx, stable)
	if errPin != nil {
		t.Fatal(errPin)
	}
	second, errPin := helps.WithPinnedCodexFingerprintTurn(ctx, stable)
	if errPin != nil || helps.CodexFingerprintFromContext(first).Turn != helps.CodexFingerprintFromContext(second).Turn || helps.CodexFingerprintFromContext(first).Turn == stable.Turn {
		t.Fatal("pinned create retries did not reuse one fresh turn")
	}
	off, errPin := helps.WithPinnedCodexFingerprintTurn(ctx, nil)
	if errPin != nil {
		t.Fatal(errPin)
	}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
	prepared, errPrepare := helps.PrepareCodexFingerprint(off, fingerprintWebsocketConfig(config.CodexFingerprintFull), auth, core.Request{Payload: []byte(`{"input":[]}`)}, opts)
	if errPrepare != nil || helps.CodexFingerprintFromContext(prepared) != nil {
		t.Fatal("enabled config rewrote a pinned off connection")
	}
}

package executor

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const turnMetadataHeader = "X-Codex-Turn-Metadata"

func positionHeaders(parent bool) http.Header {
	h := http.Header{"Session-Id": {"P"}, "Thread-Id": {"T"}}
	if parent {
		h.Set(turnMetadataHeader, `{"turn_id":"UP","turn_started_at_unix_ms":1700000000000}`)
	}
	return h
}

func positionBody(t *testing.T, u int, nested bool) []byte {
	t.Helper()
	doc := ojson.NewDocString(`{"model":"gpt-6-astra","input":[],"client_metadata":{"session_id":"C1","thread_id":"T1"}}`)
	if nested {
		value := fmt.Sprintf(`{"turn_id":"U%d","turn_started_at_unix_ms":%d}`, u, 1700000000000+u)
		if err := doc.Set("client_metadata.x-codex-turn-metadata", value); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := doc.Set("client_metadata.turn_id", fmt.Sprintf("U%d", u)); err != nil {
			t.Fatal(err)
		}
		if err := doc.Set("client_metadata.turn_started_at_unix_ms", 1700000000000+u); err != nil {
			t.Fatal(err)
		}
	}
	return doc.Bytes()
}

// Keep a single SDK session. The WS capture points to the original handshake,
// even when a later response.create carries a different operation's metadata.
func positionSender(t *testing.T, cfg *config.Config, ws, stream bool) func(context.Context, http.Header, []byte) fingerprintRequestCapture {
	t.Helper()
	var exec cliproxyauth.ProviderExecutor
	var auth *cliproxyauth.Auth
	var capture func() fingerprintWebsocketCapture
	if ws {
		server, ch := fingerprintWebsocketServer(t)
		t.Cleanup(server.Close)
		e := NewCodexWebsocketsExecutor(cfg)
		e.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
		t.Cleanup(func() { e.CloseExecutionSession(t.Name()) })
		exec, auth = e, fingerprintExecutorAuth(server.URL)
		capture = func() fingerprintWebsocketCapture { return <-ch }
	} else {
		ch := make(chan fingerprintRequestCapture, 1)
		server := fingerprintCaptureServer(t, ch)
		t.Cleanup(server.Close)
		exec, auth = NewCodexExecutor(cfg), fingerprintExecutorAuth(server.URL)
		capture = func() fingerprintWebsocketCapture {
			wire := <-ch
			return fingerprintWebsocketCapture{body: wire.body, headers: wire.headers, responseID: "resp_fixture"}
		}
	}
	auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = "isolated-v2"
	requests := 0
	return func(ctx context.Context, h http.Header, body []byte) fingerprintRequestCapture {
		t.Helper()
		var metadata map[string]any
		if ws {
			ctx = core.WithDownstreamWebsocket(ctx)
			metadata = map[string]any{core.ExecutionSessionMetadataKey: t.Name()}
		}
		req := core.Request{Model: "gpt-6-astra", Payload: body, Metadata: metadata}
		opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
			Headers: h.Clone(), OriginalRequest: body, Metadata: metadata}
		var terminal []string
		if stream {
			result, err := exec.ExecuteStream(ctx, auth, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
				for line := range bytes.SplitSeq(chunk.Payload, []byte("\n")) {
					event := ojson.ParseBytes(bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:"))))
					if event.Get("type").Str == "response.completed" {
						terminal = append(terminal, event.Get("response.id").Str)
					}
				}
			}
		} else {
			result, err := exec.Execute(ctx, auth, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			terminal = append(terminal, ojson.GetBytes(result.Payload, "id").Str)
		}
		w := capture()
		requests++
		if !slices.Equal(terminal, []string{w.responseID}) || ws && (w.connection != 1 || w.responseID != fmt.Sprintf("response_%d", requests)) {
			t.Fatalf("request %d connection %d issued %q delivered %v", requests, w.connection, w.responseID, terminal)
		}
		if !ws || requests == 1 {
			t.Logf("transport metadata=%s", w.headers.Get(turnMetadataHeader))
		}
		t.Logf("request=%d connection=%d delivered=%s metadata=%s", requests, w.connection, terminal[0], ojson.GetBytes(w.body, "client_metadata").Raw)
		return fingerprintRequestCapture{headers: w.headers, body: w.body}
	}
}

func TestCodexFingerprintDeviceTurnPositionHTTP(t *testing.T) { testTurnPosition(t, false, "device") }
func TestCodexFingerprintDeviceTurnPositionWebsocket(t *testing.T) {
	testTurnPosition(t, true, "device")
}

func TestCodexFingerprintGeneratedTurnPosition(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{"session", "full"} {
		for _, ws := range []bool{false, true} {
			testTurnPosition(t, ws, mode)
		}
	}
}

func testTurnPosition(t *testing.T, ws bool, mode config.CodexFingerprintMode) {
	t.Helper()
	for _, stream := range []bool{false, true} {
		for _, parent := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/ws=%t/stream=%t/parent=%t", mode, ws, stream, parent), func(t *testing.T) {
				send := positionSender(t, fingerprintWebsocketConfig(mode), ws, stream)
				var firstHeader string
				seen := map[string]bool{}
				for i := range 4 {
					u, nested := 1+i/2, i%2 == 1
					wire := send(t.Context(), positionHeaders(parent), positionBody(t, u, nested))
					header := wire.headers.Get(turnMetadataHeader)
					if (header != "") != parent {
						t.Fatal("wrong header presence")
					}
					if i == 0 {
						firstHeader = header
					}
					if (ws || mode == "device") && header != firstHeader {
						t.Fatal("parent changed")
					}
					flat := ojson.GetBytes(wire.body, "client_metadata")
					inner := ojson.Parse(flat.Get("x-codex-turn-metadata").Str)
					if inner.IsObject() != nested {
						t.Fatal("changed nested carrier presence")
					}
					if mode == "device" {
						if parent {
							checkWireTurn(t, ojson.Parse(header), "29c6ea5c-62b8-4205-bed9-23af7c0db779", 1700000000000)
						}
						obj := flat
						if nested {
							if flat.Get("turn_id").Exists() || flat.Get("turn_started_at_unix_ms").Exists() {
								t.Fatal("created a flat turn")
							}
							obj = inner
						}
						id := []string{"562e2ab4-5b8e-4189-b580-21bb5c436f2b", "861c0f39-3e62-42a9-a1a7-aaeea7ee9afb"}[u-1]
						checkWireTurn(t, obj, id, int64(1700000000000+u))
						continue
					}
					id := flat.Get("turn_id").Str
					v, err := uuid.Parse(id)
					if err != nil || v.Version() != 7 || v.Variant() != uuid.RFC4122 || seen[id] {
						t.Fatalf("invalid or reused generated turn %q", id)
					}
					seen[id] = true
					ms := int64(binary.BigEndian.Uint64(v[:8]) >> 16)
					checkWireTurn(t, flat, id, ms)
					if nested {
						checkWireTurn(t, inner, id, ms)
					}
					if parent && (!ws || i == 0) {
						checkWireTurn(t, ojson.Parse(header), id, ms)
					}
				}
			})
		}
	}
}

func checkWireTurn(t *testing.T, obj ojson.Result, id string, ms int64) {
	t.Helper()
	stamp := obj.Get("turn_started_at_unix_ms")
	if obj.Get("turn_id").Str != id || stamp.Type != ojson.Number || stamp.Raw != fmt.Sprint(ms) {
		t.Errorf("turn=%q time=%s want %q/%d", obj.Get("turn_id").Str, stamp.Raw, id, ms)
	}
}

func TestCodexFingerprintTurnRetryAndFilter(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{"device", "session", "full"} {
		for _, ws := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ws=%t", mode, ws), func(t *testing.T) {
				cfg := fingerprintWebsocketConfig(mode)
				models := []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}
				cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata.turn_id", "client_metadata.turn_started_at_unix_ms"}}}
				send := positionSender(t, cfg, ws, true)
				ctx := core.WithCodexFingerprintOperation(t.Context(), &core.CodexFingerprintOperation{})
				var first string
				for attempt := range 2 {
					n := helps.PayloadConfigEvaluationCount()
					w := send(ctx, positionHeaders(true), positionBody(t, 1, true))
					flat := ojson.GetBytes(w.body, "client_metadata")
					if helps.PayloadConfigEvaluationCount() != n+1 || flat.Get("turn_id").Exists() || flat.Get("turn_started_at_unix_ms").Exists() {
						t.Fatal("filter count or final deletion changed")
					}
					embedded := flat.Get("x-codex-turn-metadata").Str
					if attempt == 0 {
						first = embedded
					}
					if first != embedded || ojson.Get(embedded, "turn_id").Str == "" {
						t.Fatal("nested retry turn changed")
					}
				}
			})
		}
	}
}

func TestCodexFingerprintUnicodeNegotiation(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{"device", "session", "full"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", mode, stream), func(t *testing.T) {
				server, ch := fingerprintWebsocketServer(t)
				defer server.Close()
				exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(mode))
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				auth := fingerprintExecutorAuth(server.URL)
				auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = "isolated-v2"
				h := betaClientHeaders(true)
				for i, spelling := range []string{"项目🙂", `\u9879\u76ee\ud83d\ude42`, `\u9879\u76EE\uD83D\uDE42`, "项目🙂", "项目🙂"} {
					n, connection := "9007199254740993", int32(1)
					if i >= 3 {
						n, connection = "9007199254740994", 2
					}
					h.Set(turnMetadataHeader, `{"thread_id":"client-thread","extension":{"n":`+n+`,"note":"`+strings.Repeat(spelling, 96)+`"}}`)
					w := betaWebsocketTurn(t, exec, auth, ch, h, stream, "", false)
					raw := w.headers.Get(turnMetadataHeader)
					if w.connection != connection || w.responseID != fmt.Sprintf("response_%d", i+1) || ojson.Get(raw, "extension.n").Raw != n ||
						ojson.Get(raw, "extension.note").Str != strings.Repeat("项目🙂", 96) || strings.IndexFunc(raw, func(r rune) bool { return r >= 127 }) >= 0 {
						t.Fatalf("step=%d conn=%d receipt=%q: lost extension, precision or reuse", i, w.connection, w.responseID)
					}
				}
			})
		}
	}
}

// Hold the first response while another child completes. The second create on
// the first socket must use its own body turn, even with a pinned handshake.
func TestCodexFingerprintDeviceTurnInflight(t *testing.T) {
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	server, captures := fingerprintWebsocketServer(t, hold)
	defer server.Close()
	exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig("device"))
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name() + "/C1")
	defer exec.CloseExecutionSession(t.Name() + "/C2")
	defer release()
	auth := fingerprintExecutorAuth(server.URL)
	auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = "isolated-v2"
	type reply struct {
		id  string
		err error
	}
	submit := func(child string, turn int, previous string) <-chan reply {
		t.Helper()
		doc := ojson.NewDoc(positionBody(t, turn, true))
		if err := doc.Set("client_metadata.session_id", child); err != nil {
			t.Fatal(err)
		}
		if err := doc.Set("client_metadata.thread_id", "T"+child[1:]); err != nil {
			t.Fatal(err)
		}
		ctx := core.WithDownstreamWebsocket(t.Context())
		if previous != "" {
			if err := doc.Set("previous_response_id", previous); err != nil {
				t.Fatal(err)
			}
			ctx = core.WithRequiredUpstreamWebsocket(ctx)
		}
		m := map[string]any{core.ExecutionSessionMetadataKey: t.Name() + "/" + child}
		req := core.Request{Model: "gpt-6-astra", Payload: doc.Bytes(), Metadata: m}
		opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse,
			OriginalRequest: req.Payload, Headers: positionHeaders(true), Metadata: m}
		ch := make(chan reply, 1)
		a := auth.Clone()
		go func() {
			result, err := exec.Execute(ctx, a, req, opts)
			ch <- reply{ojson.GetBytes(result.Payload, "id").Str, err}
		}()
		return ch
	}
	receive := func(ch <-chan reply) fingerprintWebsocketCapture {
		t.Helper()
		select {
		case w := <-captures:
			return w
		case r := <-ch:
			if r.err != nil {
				t.Fatal(r.err)
			}
			// The first completion is gated by the test.
			t.Fatalf("unexpected early reply %s", r.id)
		}
		return fingerprintWebsocketCapture{}
	}
	check := func(r reply, w fingerprintWebsocketCapture, id string, ms int64) {
		t.Helper()
		if r.err != nil || r.id != w.responseID || r.id == "" {
			t.Fatalf("delivered %v issued %q", r, w.responseID)
		}
		checkWireTurn(t, ojson.Parse(ojson.GetBytes(w.body, "client_metadata.x-codex-turn-metadata").Str), id, ms)
		checkWireTurn(t, ojson.Parse(w.headers.Get(turnMetadataHeader)), "29c6ea5c-62b8-4205-bed9-23af7c0db779", 1700000000000)
		t.Logf("connection=%d issued=%s delivered=%s", w.connection, w.responseID, r.id)
	}
	pending := submit("C1", 1, "")
	first := receive(pending)
	secondResult := <-submit("C2", 2, "")
	if secondResult.err != nil {
		t.Fatal(secondResult.err)
	}
	second := <-captures
	check(secondResult, second, "861c0f39-3e62-42a9-a1a7-aaeea7ee9afb", 1700000000002)
	release()
	firstResult := <-pending
	check(firstResult, first, "562e2ab4-5b8e-4189-b580-21bb5c436f2b", 1700000000001)
	nextResult := <-submit("C1", 3, firstResult.id)
	if nextResult.err != nil {
		t.Fatal(nextResult.err)
	}
	next := <-captures
	check(nextResult, next, "c593da7c-e64d-407f-9c9a-0dbeac517c7d", 1700000000003)
	if first.connection == second.connection || next.connection != first.connection ||
		first.responseID == second.responseID || next.responseID == first.responseID || next.responseID == second.responseID ||
		ojson.GetBytes(next.body, "previous_response_id").Str != first.responseID || len(captures) != 0 {
		t.Fatal("sibling or bound response association changed")
	}
}

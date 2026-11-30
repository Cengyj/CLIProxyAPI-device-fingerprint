package executor

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The upstream issues its own response and tool IDs. A continuation must use
// that exact pair on the original account, connection and logical session.
type deviceConversation struct {
	account, session, call string
	conn                   int64
	consumed               bool
}

type deviceConversationPeer struct {
	mu          sync.Mutex
	history     map[string]*deviceConversation
	connections atomic.Int64
	accepted    int
	rejected    int
}

func (p *deviceConversationPeer) reply(conn int64, headers http.Header, body []byte) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	reject := func(code string) ([]byte, bool) {
		p.rejected++
		return fmt.Appendf(nil, `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":%q,"message":%q}}`, code, code), false
	}
	req := ojson.ParseBytes(body)
	account, session := headers.Get("ChatGPT-Account-ID"), req.Get("client_metadata.session_id").String()
	if req.Get("type").String() != "response.create" || account == "" || session == "" || req.Get("tools.0.name").String() != "lookup" {
		return reject("invalid_request")
	}
	parent := req.Get("previous_response_id").String()
	input := req.Get("input.0")
	id := "resp-" + uuid.NewString()
	var output string
	if parent == "" {
		if input.Get("role").String() != "user" {
			return reject("missing_parent")
		}
		call := "call-" + uuid.NewString()
		p.history[id] = &deviceConversation{account: account, session: session, conn: conn, call: call}
		output = fmt.Sprintf(`[{"type":"function_call","id":%q,"call_id":%q,"name":"lookup","arguments":"{}","status":"completed"}]`, "fc-"+id, call)
	} else {
		previous := p.history[parent]
		if previous == nil || previous.account != account || previous.session != session || previous.conn != conn {
			return reject("previous_response_not_found")
		}
		if input.Get("type").String() != "function_call_output" || input.Get("call_id").String() != previous.call || input.Get("output").String() != "sunny" {
			return reject("invalid_tool_reference")
		}
		if previous.consumed {
			return reject("duplicate_tool_result")
		}
		previous.consumed = true
		output = `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ack:sunny"}]}]`
	}
	p.accepted++
	return fmt.Appendf(nil, `{"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":"gpt-5.4","output":%s}}`, id, output), true
}

func (p *deviceConversationPeer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	id := p.connections.Add(1)
	for {
		_, req, err := conn.ReadMessage()
		if err != nil {
			return
		}
		reply, accepted := p.reply(id, r.Header, req)
		if accepted {
			created := fmt.Appendf(nil, `{"type":"response.created","response":{"id":%q,"status":"in_progress","output":[]}}`, ojson.GetBytes(reply, "response.id").String())
			if conn.WriteMessage(websocket.TextMessage, created) != nil {
				return
			}
		}
		if conn.WriteMessage(websocket.TextMessage, reply) != nil {
			return
		}
	}
}

func TestCodexDeviceFingerprintWebsocketConversation(t *testing.T) {
	for _, mode := range []string{"off", "device", "inject"} {
		t.Run(mode, func(t *testing.T) {
			peer := &deviceConversationPeer{history: make(map[string]*deviceConversation)}
			server := httptest.NewServer(peer)
			defer server.Close()
			inject := mode == "inject"
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &inject}}
			if mode == "off" {
				cfg.Codex.DeviceFingerprintMode = "off"
			}
			exec := NewCodexWebsocketsExecutor(cfg)
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			send := func(account, session, parent, call string, stream bool) (ojson.Result, error) {
				req := ojson.NewDocString(`{"input":[{"role":"user","content":"weather"}],"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}],"client_metadata":{"x-codex-installation-id":"client"}}`)
				_ = req.Set("client_metadata.session_id", session)
				if parent != "" {
					_ = req.Set("previous_response_id", parent)
					_ = req.SetRaw("input", `[{"type":"function_call_output","output":"sunny"}]`)
					_ = req.Set("input.0.call_id", call)
				}
				auth := codexOAuthTestAuth(server.URL)
				auth.ID = account
				auth.Metadata["account_id"] = account
				auth.Metadata["access_token"] = "synthetic-" + account
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {session}}, Metadata: map[string]any{core.ExecutionSessionMetadataKey: session}}
				request := core.Request{Model: "gpt-5.4", Payload: req.Bytes()}
				ctx := t.Context()
				if !stream {
					result, err := exec.Execute(ctx, auth, request, opts)
					return ojson.ParseBytes(result.Payload), err
				}
				result, err := exec.ExecuteStream(ctx, auth, request, opts)
				if err != nil {
					return ojson.Result{}, err
				}
				var response ojson.Result
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						return ojson.Result{}, chunk.Err
					}
					for _, line := range bytes.Split(chunk.Payload, []byte("\n")) {
						event := ojson.ParseBytes(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))))
						if event.Get("type").String() == "response.completed" {
							response = event.Get("response")
						}
					}
				}
				return response, nil
			}
			for _, session := range []string{"alpha", "beta", "gamma", "delta"} {
				defer exec.CloseExecutionSession(session)
			}
			root := func(account, session string) (string, string) {
				t.Helper()
				response, err := send(account, session, "", "", false)
				id, call := response.Get("id").String(), response.Get("output.0.call_id").String()
				if err != nil || id == "" || call == "" {
					t.Fatalf("root response %s/%s: id=%q call=%q err=%v", account, session, id, call, err)
				}
				return id, call
			}
			first, call := root("account-a", "alpha")
			second, err := send("account-a", "alpha", first, call, true)
			if err != nil || second.Get("id").String() == "" || second.Get("id").String() == first || second.Get("output.0.content.0.text").String() != "ack:sunny" {
				t.Fatalf("continuation returned %s, err=%v", second.Raw, err)
			}
			other, otherCall := root("account-b", "beta")
			sameAccount, sameAccountCall := root("account-a", "gamma")
			unknown, _ := root("account-a", "delta")
			for _, tc := range []struct{ account, session, parent, call, code string }{
				{"account-a", "alpha", first, call, "duplicate_tool_result"},
				{"account-b", "beta", first, call, "previous_response_not_found"},
				{"account-a", "gamma", sameAccount, otherCall, "invalid_tool_reference"},
				{"account-a", "delta", unknown + "-unknown", sameAccountCall, "previous_response_not_found"},
			} {
				_, err := send(tc.account, tc.session, tc.parent, tc.call, false)
				var status interface{ StatusCode() int }
				if !errors.As(err, &status) || status.StatusCode() != 400 || !strings.Contains(err.Error(), tc.code) {
					t.Errorf("bad reference %s/%s: %v, want upstream %s", tc.account, tc.session, err, tc.code)
				}
			}
			peer.mu.Lock()
			defer peer.mu.Unlock()
			if peer.connections.Load() != 4 || peer.accepted != 5 || peer.rejected != 4 || other == first {
				t.Fatalf("unexpected protocol trace: %d physical connections, %d accepted, %d rejected", peer.connections.Load(), peer.accepted, peer.rejected)
			}
		})
	}
}

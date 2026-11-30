package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type websocketToolScopePeer struct {
	websocketDirectCaptureExecutor
}

func (e *websocketToolScopePeer) ExecuteStream(_ context.Context, auth *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	e.mu.Lock()
	e.payloads = append(e.payloads, append([]byte(nil), req.Payload...))
	responseID := fmt.Sprintf("scope-response-%d", len(e.payloads))
	e.mu.Unlock()
	output := "[]"
	if ojson.GetBytesNoCopy(req.Payload, "issue").Bool() {
		output = `[{"type":"function_call","name":"lookup","call_id":"collision","arguments":"fixture-A"}]`
	}
	ch := make(chan coreexecutor.StreamChunk, 1)
	ch <- coreexecutor.StreamChunk{Payload: []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"output":%s}}`, responseID, output))}
	close(ch)
	return &coreexecutor.StreamResult{Chunks: ch}, nil
}

type websocketToolScopePlugin struct {
	handlers.PluginInterceptorHost
	before, after atomic.Int32
}

func (*websocketToolScopePlugin) HasRequestInterceptors() bool { return true }
func (*websocketToolScopePlugin) HasStreamInterceptors() bool  { return false }
func (h *websocketToolScopePlugin) InterceptRequestBeforeAuth(_ context.Context, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	h.before.Add(1)
	body, _ := ojson.SetBytes(req.Body, "before_plugin", true)
	return pluginapi.RequestInterceptResponse{Body: body}
}
func (h *websocketToolScopePlugin) InterceptRequestAfterAuth(_ context.Context, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	h.after.Add(1)
	body, _ := ojson.SetBytes(req.Body, "after_plugin", true)
	return pluginapi.RequestInterceptResponse{Body: body}
}
func (*websocketToolScopePlugin) InterceptResponse(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	return pluginapi.ResponseInterceptResponse{}
}

func TestResponsesWebsocketOrdinaryToolRecoveryAcrossSockets(t *testing.T) {
	for _, provider := range []string{"custom-fixture", "codex"} {
		t.Run(provider, func(t *testing.T) {
			model := "ordinary-tool-scope-" + provider
			peer := &websocketToolScopePeer{}
			peer.provider = provider
			manager := coreauth.NewManager(nil, nil, nil)
			manager.RegisterExecutor(peer)
			auth := &coreauth.Auth{ID: model, Provider: provider, Status: coreauth.StatusActive, Attributes: map[string]string{"api_key": "upstream-fixture"}}
			if _, err := manager.Register(t.Context(), auth); err != nil {
				t.Fatal(err)
			}
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(auth.ID, provider, []*registry.ModelInfo{{ID: model}})
			t.Cleanup(func() { reg.UnregisterClient(auth.ID) })
			base := handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager)
			plugin := &websocketToolScopePlugin{}
			base.SetPluginHost(plugin)
			h := NewOpenAIResponsesAPIHandler(base)
			access := &revocableWebsocketAccessProvider{}
			h.AccessManager = sdkaccess.NewManager()
			h.AccessManager.SetProviders([]sdkaccess.Provider{access})
			r := gin.New()
			r.GET("/v1/responses", h.ResponsesWebsocket)
			server := httptest.NewServer(r)
			defer server.Close()
			connect := func() *websocket.Conn {
				t.Helper()
				conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", http.Header{"Session-Id": {model}, "Authorization": {"Bearer key-1"}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				if err = conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				return conn
			}
			send := func(conn *websocket.Conn, input string, issue bool) {
				t.Helper()
				body := fmt.Sprintf(`{"type":"response.create","model":%q,"issue":%t,"original_numeric_id":9007199254740993,"input":%s}`, model, issue, input)
				if err := conn.WriteMessage(websocket.TextMessage, []byte(body)); err != nil {
					t.Fatal(err)
				}
				_, frame, err := conn.ReadMessage()
				if err != nil || ojson.GetBytesNoCopy(frame, "type").String() != "response.completed" {
					t.Fatalf("response %s %v", frame, err)
				}
			}
			a, b, c := connect(), connect(), connect()
			send(a, `[{"role":"user","content":"issue call"}]`, true)
			// A second request on the producing socket starts after the first commit.
			send(a, `[{"role":"user","content":"barrier"}]`, false)
			output := `[{"type":"function_call_output","call_id":"collision","output":"answer"}]`
			send(b, output, false)
			access.rotated.Store(true)
			send(c, output, false)
			payloads := peer.Payloads()
			if len(payloads) != 4 || plugin.before.Load() != 4 || plugin.after.Load() != 4 {
				t.Fatalf("payloads %d before/after %d/%d", len(payloads), plugin.before.Load(), plugin.after.Load())
			}
			if got := ojson.GetBytesNoCopy(payloads[2], "input.#(type==function_call).arguments").String(); got != "fixture-A" {
				t.Fatalf("confirmed caller's cache was not restored: %s", payloads[2])
			}
			if got := ojson.GetBytesNoCopy(payloads[3], "input.#").Int(); got != 0 {
				t.Fatalf("different authenticated caller received tool state: %s", payloads[3])
			}
			for _, body := range payloads {
				if !ojson.GetBytesNoCopy(body, "before_plugin").Bool() || !ojson.GetBytesNoCopy(body, "after_plugin").Bool() || ojson.GetBytesNoCopy(body, "original_numeric_id").Raw != "9007199254740993" {
					t.Fatalf("plugin output or precision lost: %s", body)
				}
			}
		})
	}
}

func TestResponsesWebsocketToolAttemptStartsFromPluginOutputEachTime(t *testing.T) {
	const shared = "retry-fixture"
	retainResponsesWebsocketToolCaches(shared)
	defer releaseResponsesWebsocketToolCaches(shared)
	call := []byte(`{"type":"function_call","name":"lookup","call_id":"same","arguments":"shared"}`)
	defaultWebsocketToolCallCache.record(shared, "same", call)
	raw := []byte(`{"model":"test","input":[{"role":"user","content":"before"},{"type":"function_call_output","call_id":"same","output":"ok"}]}`)
	plugin, _ := ojson.SetBytes(raw, "input.0.content", "after")
	p := responsesWebsocketToolPlan{input: raw, shared: shared}
	one, err := p.prepare("selected-file", plugin)
	if err != nil || ojson.GetBytesNoCopy(one, "input.#").Int() != 1 {
		t.Fatalf("private first attempt %s %v", one, err)
	}
	two, err := p.prepare("", plugin)
	if err != nil || ojson.GetBytesNoCopy(two, "input.#(type==function_call).arguments").String() != "shared" || ojson.GetBytesNoCopy(two, "input.0.content").String() != "after" {
		t.Fatalf("fallback %s %v", two, err)
	}
	changed, _ := ojson.SetBytes(plugin, "input.1.call_id", "plugin-owned")
	patched, err := p.prepare("", changed)
	if err != nil || string(changed) != string(patched) {
		t.Fatalf("explicit plugin tool rewrite lost: %s %v", patched, err)
	}
}

func (e *websocketToolScopePeer) PrepareCodexWebsocketToolOwner(ctx context.Context, auth *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) (context.Context, string) {
	return ctx, ojson.GetBytesNoCopy(req.Payload, "client_metadata.session_id").String()
}

func TestResponsesWebsocketHTTPFallbackStartsNewRootAndVerifiesParent(t *testing.T) {
	const model = "http-private-receipt-model"
	peer := &websocketToolScopePeer{}
	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(peer)
	auth := &coreauth.Auth{ID: model, Provider: "codex", Status: coreauth.StatusActive, Metadata: map[string]any{"access_token": "fixture"}}
	auth.BindCodexFileSource("/fixture/codex.json", []byte(`{"type":"codex","access_token":"fixture"}`))
	if _, err := manager.Register(t.Context(), auth); err != nil {
		t.Fatal(err)
	}
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: model}})
	t.Cleanup(func() { reg.UnregisterClient(auth.ID) })
	h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager))
	access := &revocableWebsocketAccessProvider{}
	h.AccessManager = sdkaccess.NewManager()
	h.AccessManager.SetProviders([]sdkaccess.Provider{access})
	r := gin.New()
	r.GET("/v1/responses", h.ResponsesWebsocket)
	server := httptest.NewServer(r)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", http.Header{"Session-Id": {model}, "Authorization": {"Bearer key-1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	send := func(frame string) ojson.Result {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		return ojson.ParseBytes(raw)
	}
	first := send(`{"type":"response.create","model":"http-private-receipt-model","instructions":"private-A","input":[{"role":"user","content":"A"}],"client_metadata":{"session_id":"A"}}`)
	if first.Get("type").String() != "response.completed" {
		t.Fatalf("first: %s", first.Raw)
	}
	second := send(`{"type":"response.create","model":"http-private-receipt-model","input":[{"role":"user","content":"B"}],"client_metadata":{"session_id":"B"}}`)
	if second.Get("type").String() != "response.completed" {
		t.Fatalf("second: %s", second.Raw)
	}
	payloads := peer.Payloads()
	if len(payloads) != 2 || ojson.GetBytesNoCopy(payloads[1], "input.#").Int() != 1 || ojson.GetBytesNoCopy(payloads[1], "input.0.content").String() != "B" || ojson.GetBytesNoCopy(payloads[1], "instructions").Exists() {
		t.Fatalf("new root inherited prior state: %s", payloads)
	}
	parent := second.Get("response.id").String()
	if parent == "" || parent == first.Get("response.id").String() {
		t.Fatalf("wrong parent receipt: %s", second.Raw)
	}
	good := send(fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[{"role":"user","content":"follow up"}],"client_metadata":{"session_id":"B"}}`, parent))
	if good.Get("type").String() != "response.completed" || len(peer.Payloads()) != 3 {
		t.Fatalf("verified receipt %s", good.Raw)
	}
	bad := send(`{"type":"response.create","previous_response_id":"unknown-receipt","input":[],"client_metadata":{"session_id":"B"}}`)
	if bad.Get("status").Int() != http.StatusConflict || !strings.Contains(bad.Get("error.message").String(), "previous_response_not_found") {
		t.Fatalf("unverified receipt: %s", bad.Raw)
	}
	// The selected credential rejects this parent during execution preparation.
	// The default terminal error writer sends its error frame and closes the socket.
	if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseAbnormalClosure) {
		t.Fatalf("expected socket to close after parent rejection, got %v", err)
	}
	if len(peer.Payloads()) != 3 {
		t.Fatal("unverified parent reached upstream")
	}
}

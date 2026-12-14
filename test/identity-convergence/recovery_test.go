package convergence_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executionregistry"
)

func TestCodexOAuthRecoveryChain(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, ws := range []bool{false, true} {
			for _, filtered := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/ws=%t/filtered=%t", mode, ws, filtered), func(t *testing.T) {
					recoveryCase{mode: mode, ws: ws, filtered: filtered}.run(t)
				})
			}
		}
	}
}

func TestCodexOAuthRecoveryReferences(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		for _, ws := range []bool{false, true} {
			for _, key := range []string{"PREVIOUS_RESPONSE_ID", "Previous_Response_Id", "ambiguous"} {
				t.Run(fmt.Sprintf("%s/ws=%t/%s", mode, ws, key), func(t *testing.T) {
					recoveryCase{mode: mode, ws: ws, parentKey: key}.run(t)
				})
			}
		}
	}
}

type codexRuntimeDispatcher struct {
	endpoint string
	masked   bool
	calls    atomic.Int32
}

func (d *codexRuntimeDispatcher) HeartbeatOK() bool       { return true }
func (d *codexRuntimeDispatcher) AbortAmbiguousDispatch() {}
func (d *codexRuntimeDispatcher) RPopAuth(context.Context, string, string, http.Header, int) ([]byte, error) {
	d.calls.Add(1)
	doc := ojson.NewDocString(`{"auth":{"id":"fixture-home","provider":"codex","status":"active","attributes":{"websockets":"true"},"metadata":{"type":"codex","account_id":"first","access_token":"fixture","websockets":true}}}`)
	if d.masked {
		_ = doc.Set("auth.metadata.codex_convergence_mode", "device")
	}
	_ = doc.Set("auth.attributes.base_url", d.endpoint)
	return doc.Bytes(), nil
}

func TestCodexOAuthHomeWire(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
		changes := []string{"none", "mode", "direct", "filtered", "masked", "headers", "proxy", "installation", "unknown"}
		for _, change := range changes {
			t.Run(string(mode)+"/"+change, func(t *testing.T) { recoveryCase{mode: mode, ws: true, homeChange: change}.run(t) })
		}
	}
}

type recoveryCase struct {
	mode                  config.CodexConvergenceMode
	ws, filtered          bool
	parentKey, homeChange string
}

func (tc recoveryCase) run(t *testing.T) {
	mode, ws, parentKey := tc.mode, tc.ws, tc.parentKey
	if parentKey == "" {
		parentKey = "previous_response_id"
	}
	var dials, arrivals atomic.Int32
	type receipt struct {
		id, account, parent string
		valid, stale        bool
	}
	wire := make(chan receipt, 16)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dial := dials.Add(1)
		account := r.Header.Get("ChatGPT-Account-ID")
		respond := func(b []byte) []byte {
			id := fmt.Sprintf("resp_%s_%d_%d", account, dial, arrivals.Add(1))
			root := ojson.ParseBytes(b)
			valid := root.Get("model").String() == "gpt-5.5" && root.Get("audit").Raw == `["once"]` && root.Get("client_metadata.session_id").String() == "operator" && !root.Get("client_metadata.thread_id").Exists() && root.Get("input.0").Exists()
			wire <- receipt{id, account, root.Get("previous_response_id").String(), valid, bytes.Contains(b, []byte("old-root"))}
			d := ojson.NewDocString(`{"type":"response.completed","response":{"object":"response","status":"completed","output":[{"role":"assistant","type":"message","content":[{"type":"output_text"}]}]}}`)
			_ = d.Set("response.id", id)
			_ = d.Set("response.output.0.content.0.text", "answer-"+id)
			return d.Bytes()
		}
		if websocket.IsWebSocketUpgrade(r) {
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() {
				if errClose := conn.Close(); errClose != nil {
					t.Log("socket already closed")
				}
			}()
			for {
				_, frame, errRead := conn.ReadMessage()
				if errRead != nil {
					return
				}
				if conn.WriteMessage(websocket.TextMessage, respond(frame)) != nil {
					return
				}
			}
		}
		b, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", respond(b))
	}))
	defer up.Close()
	cfg := &config.Config{}
	cfg.Home.Enabled = tc.homeChange != ""
	cfg.Codex.IdentityConvergence.Mode = mode
	cfg.Codex.IdentityConvergence.InstallationID = "fixed"
	models := []config.PayloadModelRule{{Name: "*"}}
	cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once", "client_metadata.session_id": "operator"}}}
	cfg.Payload.Filter = []config.PayloadFilterRule{
		{Models: models, Params: []string{"client_metadata.thread_id"}},
		{Models: []config.PayloadModelRule{{Name: "*", Exist: []string{"client_metadata.omit"}}}, Params: []string{"input"}},
	}
	m := auth.NewManager(nil, nil, nil)
	m.SetConfig(cfg)
	m.RegisterExecutor(executor.NewCodexAutoExecutor(cfg))
	dispatcher := &codexRuntimeDispatcher{endpoint: up.URL, masked: tc.homeChange == "masked"}
	var a *auth.Auth
	credentialID := "fixture-home"
	if cfg.Home.Enabled {
		m.PublishHomeDispatch(dispatcher, executionregistry.New(), 1)
	} else {
		var err error
		a, err = m.Register(t.Context(), &auth.Auth{ID: t.Name(), Provider: "codex", Status: auth.StatusActive,
			Attributes: map[string]string{"base_url": up.URL, "websockets": strconv.FormatBool(ws)},
			Metadata:   map[string]any{"type": "codex", "account_id": "first", "access_token": "fixture", "websockets": ws}})
		if err != nil {
			t.Fatal(err)
		}
		credentialID = a.ID
	}
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(credentialID, "codex", []*registry.ModelInfo{{ID: "gpt-5.5"}})
	defer reg.UnregisterClient(credentialID)
	h := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, m))
	router := gin.New()
	router.GET("/v1/responses", func(c *gin.Context) { c.Set("apiKey", "fixture"); h.ResponsesWebsocket(c) })
	proxy := httptest.NewServer(router)
	defer proxy.Close()
	conn, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http")+"/v1/responses", http.Header{"Session-Id": {t.Name()}})
	if errDial != nil {
		t.Fatal(errDial)
	}
	defer func() {
		if errClose := conn.Close(); errClose != nil {
			t.Log("socket already closed")
		}
	}()
	var latest string
	send := func(event, parent, want string) string {
		t.Helper()
		d := ojson.NewDocString(`{"type":"response.create","model":"gpt-5.5","input":[{"type":"message","role":"user"}],"client_metadata":{"thread_id":"source"}}`)
		_ = d.Set("event_id", event)
		_ = d.Set("input.0.content", event)
		if parent != "" {
			name := "previous_response_id"
			if event == "stale-again" {
				name = parentKey
				if name == "ambiguous" {
					_ = d.Set("previous_response_id", latest)
					name = "Previous_Response_Id"
				}
			}
			_ = d.Set(name, parent)
		}
		if event == "filtered" {
			_ = d.Set("client_metadata.omit", "true")
		}
		before := arrivals.Load()
		if errWrite := conn.WriteMessage(websocket.TextMessage, d.Bytes()); errWrite != nil {
			t.Fatal(errWrite)
		}
		for {
			_, b, errRead := conn.ReadMessage()
			if errRead != nil {
				t.Fatal(errRead)
			}
			v := ojson.ParseBytes(b)
			switch v.Get("type").String() {
			case "error", "response.failed":
				if cfg.Home.Enabled && v.Get("error.event_id").String() != event {
					t.Fatalf("%s: missing or incorrect error event ID", event)
				}
				expected := v.Get("status").Int() == 409 && v.Get("error.code").String() == "previous_response_not_found"
				if parentKey == "ambiguous" && event == "stale-again" && mode == "device" && ws {
					expected = v.Get("status").Int() == 400
				}
				if want != "" || !expected || arrivals.Load() != before {
					t.Fatalf("%s: unexpected refusal status=%d arrivals=%d", event, v.Get("status").Int(), arrivals.Load()-before)
				}
				return ""
			case "response.completed":
				if want == "" || arrivals.Load() != before+1 {
					t.Fatalf("%s: unexpected completion, arrivals=%d", event, arrivals.Load()-before)
				}
				got := <-wire
				if !got.valid || got.account != want || event != "old-root" && event != "continued" && got.stale || ws && got.parent != parent || !ws && got.parent != "" || got.id != v.Get("response.id").String() || v.Get("response.output.0.content.0.text").String() != "answer-"+got.id {
					t.Fatalf("%s: incorrect projection, history, or completion", event)
				}
				return got.id
			}
		}
	}
	old := send("old-root", "", "first")
	account := "second"
	if cfg.Home.Enabled {
		next := *cfg
		requiresRebuild := false
		switch tc.homeChange {
		case "mode", "direct", "filtered", "masked":
			requiresRebuild = tc.homeChange != "masked"
			next.Codex.IdentityConvergence.Mode = "device"
			if mode == "device" {
				next.Codex.IdentityConvergence.Mode = "off"
			}
		case "headers":
			requiresRebuild = true
			next.Codex.DisableCodexCloaking = true
		case "installation":
			requiresRebuild = mode == "device"
			next.Codex.IdentityConvergence.InstallationID = "changed"
		case "proxy":
			next.ProxyURL = "http://127.0.0.1:1"
		}
		m.SetConfig(&next)
		m.SetConfig(cfg)
		if !requiresRebuild {
			if tc.homeChange == "unknown" {
				if mode == "off" {
					send("unknown", "resp_unknown", "first")
				} else {
					send("unknown", "resp_unknown", "")
				}
			}
			send("continued", old, "first")
			wantArrivals := int32(2)
			if tc.homeChange == "unknown" && mode == "off" {
				wantArrivals++
			}
			if dials.Load() != 1 || arrivals.Load() != wantArrivals || dispatcher.calls.Load() != 1 {
				t.Fatal("unrelated update changed the retained Home selection")
			}
			return
		}
		account = "first"
	} else {
		next := a.Clone()
		next.Metadata["account_id"] = "second"
		if _, errUpdate := m.Update(t.Context(), next); errUpdate != nil {
			t.Fatal(errUpdate)
		}
	}
	if tc.homeChange != "direct" && tc.homeChange != "filtered" {
		send("stale", old, "")
	}
	if cfg.Home.Enabled && dispatcher.calls.Load() != 1 {
		t.Fatalf("unsent continuation triggered %d extra Home dispatches", dispatcher.calls.Load()-1)
	}
	if tc.filtered || tc.homeChange == "filtered" {
		send("filtered", "", "")
	}
	fresh := send("fresh", "", account)
	second := send("next", fresh, account)
	third := send("third", second, account)
	if fresh == second || third == second {
		t.Fatal("duplicate reply IDs")
	}
	latest = third
	if parentKey == "ambiguous" && ws && mode == "device" {
		// A duplicate key is a terminal 400 for projecting native sockets.
		// Confirm the last legal successor before the malformed frame.
		latest = send("still-current", third, account)
		send("stale-again", old, "")
		return
	}
	send("stale-again", old, "")
	send("still-current", third, account)
	if cfg.Home.Enabled && (dials.Load() != 2 || arrivals.Load() != 5) {
		t.Fatal("unexpected redial or replay while rebuilding the Home session")
	}
}

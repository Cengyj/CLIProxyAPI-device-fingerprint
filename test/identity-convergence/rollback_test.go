package convergence_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexOAuthModeRollback(t *testing.T) {
	type arrival struct {
		dial                               string
		installation, bodyID, parent, text string
	}
	wire := make(chan arrival, 16)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if errClose := conn.Close(); errClose != nil {
				t.Log(errClose)
			}
		}()
		for n := 1; ; n++ {
			_, raw, errRead := conn.ReadMessage()
			if errRead != nil {
				return
			}
			v := ojson.ParseBytes(raw)
			text := v.Get("input.0.content.0.text").String()
			wire <- arrival{r.RemoteAddr, r.Header.Get("X-Codex-Installation-Id"), v.Get("client_metadata.x-codex-installation-id").String(), v.Get("previous_response_id").String(), text}
			d := ojson.NewDocString(`{"type":"response.completed","response":{"object":"response","status":"completed","output":[]}}`)
			_ = d.Set("response.id", fmt.Sprintf("resp_%s_%d", text, n))
			if errWrite := conn.WriteMessage(websocket.TextMessage, d.Bytes()); errWrite != nil {
				t.Error(errWrite)
				return
			}
		}
	}))
	defer up.Close()
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: "device", InstallationID: "pin"}
	m := auth.NewManager(nil, nil, nil)
	m.SetConfig(cfg)
	m.RegisterExecutor(executor.NewCodexAutoExecutor(cfg))
	ctx := auth.WithSkipPersist(t.Context())
	a, err := m.Register(ctx, &auth.Auth{ID: t.Name(), Provider: "codex", Status: auth.StatusActive,
		Attributes: map[string]string{"base_url": up.URL, "websockets": "true"},
		Metadata:   map[string]any{"type": "codex", "access_token": "local", "websockets": true, "account_id": "a", "codex_convergence_mode": "device"}})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(a.ID, "codex", []*registry.ModelInfo{{ID: "gpt-5.5"}})
	defer reg.UnregisterClient(a.ID)
	h := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, m))
	router := gin.New()
	router.GET("/v1/responses", func(c *gin.Context) { c.Set("apiKey", "client"); h.ResponsesWebsocket(c) })
	srv := httptest.NewServer(router)
	defer srv.Close()
	client, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/responses", http.Header{
		"Session-Id": {t.Name()}, "X-Codex-Installation-Id": {"client-install"},
	})
	if errDial != nil {
		t.Fatal(errDial)
	}
	defer func() {
		if errClose := client.Close(); errClose != nil {
			t.Log(errClose)
		}
	}()
	send := func(text, parent, mode string) (arrival, string) {
		t.Helper()
		d := ojson.NewDocString(`{"type":"response.create","model":"gpt-5.5","input":[{"type":"message","role":"user","content":[{"type":"input_text"}]}],"client_metadata":{"x-codex-installation-id":"client-install"}}`)
		_ = d.Set("input.0.content.0.text", text)
		_ = d.Set("event_id", "event_"+text)
		if parent != "" {
			_ = d.Set("previous_response_id", parent)
		}
		if errWrite := client.WriteMessage(websocket.TextMessage, d.Bytes()); errWrite != nil {
			t.Fatal(errWrite)
		}
		for {
			_, raw, errRead := client.ReadMessage()
			if errRead != nil {
				t.Fatal(errRead)
			}
			v := ojson.ParseBytes(raw)
			if v.Get("type").String() == "error" {
				if mode != "reject" || v.Get("status").Int() != 409 || v.Get("error.code").String() != "previous_response_not_found" || len(wire) != 0 {
					t.Fatalf("%s unexpected error %s, receipts=%d", text, v.Get("error.code"), len(wire))
				}
				return arrival{}, ""
			}
			if v.Get("type").String() != "response.completed" {
				continue
			}
			if mode == "reject" || len(wire) != 1 {
				t.Fatalf("%s received unexpected completion, receipts=%d", text, len(wire))
			}
			got := <-wire
			want, body := "", "client-install"
			if mode == "device" {
				want, body = "pin", "pin"
			}
			id := v.Get("response.id").String()
			if got.text != text || got.installation != want || got.bodyID != body || got.parent != parent || !strings.HasPrefix(id, "resp_"+text+"_") {
				t.Fatalf("incorrect mode, content or parent for %s: %+v", text, got)
			}
			t.Logf("%s mode=%s parent=%t delivered", text, mode, parent != "")
			return got, id
		}
	}
	publish := func(mode config.CodexConvergenceMode) {
		next := *cfg
		next.Codex.IdentityConvergence.Mode = mode
		m.SetConfig(&next)
		m.RegisterExecutor(executor.NewCodexAutoExecutor(&next))
		cfg = &next
	}
	first, id := send("initial", "", "device")
	publish("off")
	second, id := send("override", id, "device")
	if first.dial != second.dial {
		t.Fatal("masked global change broke the connection")
	}
	live, _ := m.GetByID(a.ID)
	delete(live.Metadata, config.CodexConvergenceMetadataKey)
	if _, errUpdate := m.Update(ctx, live); errUpdate != nil {
		t.Fatal(errUpdate)
	}
	if now, ok := m.GetByID(a.ID); !ok || now.Metadata[config.CodexConvergenceMetadataKey] != nil {
		t.Fatal("override still active")
	}
	send("old", id, "reject")
	third, id := send("reset", "", "off")
	fourth, id := send("continue", id, "off")
	if third.dial == first.dial || fourth.dial != third.dial {
		t.Fatal("incorrect off connection lifecycle")
	}
	publish("device")
	send("old-off", id, "reject")
	fifth, id := send("resume", "", "device")
	last, _ := send("final", id, "device")
	if fifth.dial == third.dial || last.dial != fifth.dial || len(wire) != 0 {
		t.Fatal("incorrect re-enable lifecycle")
	}
}

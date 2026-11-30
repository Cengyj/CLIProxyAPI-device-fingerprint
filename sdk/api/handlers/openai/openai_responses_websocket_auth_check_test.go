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
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Capture the callback installed by the public handler for a Codex interrupt.
// The executor calls this same check while holding the socket writer lock.
type captureAuthCheckExecutor struct {
	homeInterruptExecutor
	ctx context.Context
}

func (e *captureAuthCheckExecutor) InterruptExecutionSession(ctx context.Context, _ string, _ []byte) error {
	e.ctx = ctx
	return nil
}

func captureCodexAuthCheck(tb testing.TB, records int) (*coreauth.Manager, context.Context) {
	tb.Helper()
	manager := coreauth.NewManager(nil, nil, nil)
	executor := &captureAuthCheckExecutor{}
	manager.RegisterExecutor(executor)
	auth := &coreauth.Auth{
		ID: "device-record", Provider: "codex", Status: coreauth.StatusActive,
		Attributes:  map[string]string{"codex_device_fingerprint": "device"},
		Metadata:    map[string]any{"account_id": "workspace", "access_token": "synthetic"},
		ModelStates: make(map[string]*coreauth.ModelState),
	}
	for i := 0; i < records; i++ {
		key := fmt.Sprintf("field-%02d", i)
		auth.Attributes[key] = "attribute"
		auth.Metadata[key] = map[string]any{"items": []any{"one", "two"}}
		auth.ModelStates[key] = &coreauth.ModelState{Status: coreauth.StatusActive}
	}
	if _, err := manager.Register(context.Background(), auth); err != nil {
		tb.Fatal(err)
	}
	cfg := &config.Config{}
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
	if err := handler.forwardResponsesWebsocketInterrupt(context.Background(), "session-one", []byte(`{"type":"response.interrupt","response_id":"r1"}`)); err != nil {
		tb.Fatal(err)
	}
	return manager, executor.ctx
}

func TestCodexDeviceFingerprintWebsocketLiveAuthCheck(t *testing.T) {
	m, ctx := captureCodexAuthCheck(t, 1)
	const id = "device-record"
	if !coreexecutor.WebsocketAuthEnabled(ctx, id) || coreexecutor.WebsocketAuthEnabled(ctx, id+" ") {
		t.Fatal("expected the exact registered record")
	}
	record, _ := m.GetByID(id)
	for _, step := range []struct {
		disabled bool
		status   coreauth.Status
		want     bool
	}{{true, coreauth.StatusActive, false}, {false, coreauth.StatusDisabled, false}, {false, coreauth.StatusActive, true}} {
		record.Disabled, record.Status = step.disabled, step.status
		if _, err := m.Update(context.Background(), record); err != nil {
			t.Fatal(err)
		}
		if got := coreexecutor.WebsocketAuthEnabled(ctx, id); got != step.want {
			t.Fatalf("disabled=%v status=%s got %v", step.disabled, step.status, got)
		}
	}
}

func BenchmarkCodexDeviceFingerprintWebsocketLiveAuthCheck(b *testing.B) {
	for _, records := range []int{0, 8, 64} {
		b.Run(fmt.Sprintf("fields-%d", records), func(b *testing.B) {
			_, ctx := captureCodexAuthCheck(b, records)
			b.ReportAllocs()
			for b.Loop() {
				if !coreexecutor.WebsocketAuthEnabled(ctx, "device-record") {
					b.Fatal("registered record unavailable")
				}
			}
		})
	}
}

func TestCodexDeviceFingerprintWebsocketContinuationKeepsRegisteredMember(t *testing.T) {
	const model = "codex-ws-device-member"
	const neighbor = "ws-device-member.json"
	const owner = " " + neighbor
	const installation = "fd5de10e-f853-4dd0-92f4-ece041b115a9" // acc-team-1 / user-bbb
	var handshakes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handshakes.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer token-user-bbb" {
			t.Errorf("handshake bearer = %q", got)
		}
		if got := r.Header.Get("X-Codex-Installation-Id"); got != installation {
			t.Errorf("handshake installation = %q", got)
		}
		peer, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = peer.Close() }()
		previous := ""
		for turn := 1; ; turn++ {
			_, frame, err := peer.ReadMessage()
			if err != nil {
				return
			}
			if got := ojson.GetBytesNoCopy(frame, "client_metadata.x-codex-installation-id").String(); got != installation {
				t.Errorf("turn %d installation = %q", turn, got)
			}
			if got := ojson.GetBytesNoCopy(frame, "previous_response_id").String(); got != previous {
				t.Errorf("turn %d parent = %q, want %q", turn, got, previous)
			}
			previous = fmt.Sprintf("registered-member-turn-%d", turn)
			if err := peer.WriteJSON(map[string]any{"type": "response.completed", "response": map[string]any{"id": previous, "status": "completed", "output": []any{}}}); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}}
	manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(runtimeexecutor.NewCodexAutoExecutor(cfg))
	models := registry.GetGlobalRegistry()
	for i, record := range []struct{ id, member string }{{owner, "user-bbb"}, {neighbor, "user-aaa"}} {
		auth := &coreauth.Auth{
			ID: record.id, Provider: "codex", Status: coreauth.StatusActive,
			Attributes: map[string]string{"websockets": "true", "priority": fmt.Sprint(2 - i), "base_url": upstream.URL},
			Metadata:   map[string]any{"account_id": "acc-team-1", "plan_type": "team", "chatgpt_user_id": record.member, "access_token": "token-" + record.member},
		}
		auth.BindCodexFileSource(record.id, []byte(fmt.Sprintf(`{"type":"codex","access_token":%q}`, auth.Metadata["access_token"])))
		models.RegisterClient(record.id, auth.Provider, []*registry.ModelInfo{{ID: model}})
		t.Cleanup(func() { models.UnregisterClient(record.id) })
		if _, err := manager.Register(context.Background(), auth); err != nil {
			t.Fatal(err)
		}
	}
	h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&config.SDKConfig{}, manager))
	router := gin.New()
	router.GET("/v1/responses", h.ResponsesWebsocket)
	server := httptest.NewServer(router)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"type":"response.create","model":%q,"input":[]}`, model)
	for turn := 1; turn <= 2; turn++ {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
			t.Fatal(err)
		}
		_, frame, err := conn.ReadMessage()
		if err != nil || ojson.GetBytesNoCopy(frame, "type").String() != wsEventTypeCompleted {
			t.Fatalf("turn %d completion = %s, err = %v", turn, frame, err)
		}
		parent := ojson.GetBytesNoCopy(frame, "response.id").String()
		if parent == "" {
			t.Fatal("completion lacks response ID")
		}
		payload = fmt.Sprintf(`{"type":"response.create","previous_response_id":%q,"input":[{"type":"message","id":"msg-2"}]}`, parent)
	}
	if got := handshakes.Load(); got != 1 {
		t.Fatalf("handshakes = %d, want 1", got)
	}
}

package openai

import (
	"context"
	"fmt"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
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

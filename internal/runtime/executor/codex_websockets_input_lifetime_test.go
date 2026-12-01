package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// Returning from a separate allocation frame prevents the test itself retaining
// the request. The weak pointer observes the actual source backing allocation.
//
//go:noinline
func startCodexLargeDuplex(t *testing.T, exec *CodexWebsocketsExecutor, ctx context.Context, url string) (*core.StreamResult, weak.Pointer[byte]) {
	t.Helper()
	body := []byte(`{"input":"` + strings.Repeat("a", 8<<20) + `","instructions":"keep these instructions","client_metadata":{"session_id":"root"}}`)
	pointer := weak.Make(&body[0])
	opts := managedInstructionsOptions(t)
	opts.OriginalRequest = body
	opts.Metadata[core.CallerScopeMetadataKey] = session.CallerScope("input-lifetime-caller")
	auth := codexDeviceWSAuth(url)
	auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
	result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: body}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return result, pointer
}

func TestCodexDuplexReleasesCompletedInitialInput(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				for n := 1; ; n++ {
					_, body, err := conn.ReadMessage()
					if err != nil {
						return
					}
					if n == 2 && ojson.GetBytes(body, "instructions").Str != "keep these instructions" {
						t.Errorf("append lost inherited instruction: %s", body)
					}
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":"r%d"}}`, n)))
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"r%d","output":[]}}`, n)))
				}
			}))
			defer peer.Close()
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode, ResponseSteering: true}})
			exec.store = &codexWebsocketSessionStore{}
			defer exec.CloseExecutionSession(t.Name())
			ctx, cancel := context.WithTimeout(usage.WithAPIKey(t.Context(), "input-lifetime-caller"), 10*time.Second)
			defer cancel()
			input := make(chan core.WebsocketInput, 1)
			ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
			result, pointer := startCodexLargeDuplex(t, exec, ctx, peer.URL)
			defer func() {
				cancel()
				for range result.Chunks {
				}
			}()
			wait := func() {
				t.Helper()
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
					if ojson.GetBytes(chunk.Payload, "type").Str == "response.completed" {
						return
					}
				}
				t.Fatal("missing terminal")
			}
			wait()
			// A following append proves the reader processed the previous completion and
			// inherited only the compact instruction snapshot before GC is observed.
			input <- core.WebsocketInput{Payload: []byte(`{"type":"response.append","input":"next"}`)}
			wait()
			for n := 0; n < 10; n++ {
				runtime.GC()
				if pointer.Value() == nil {
					return
				}
				runtime.Gosched()
			}
			t.Fatal("completed initial input still retained by live duplex connection")
		})
	}
}

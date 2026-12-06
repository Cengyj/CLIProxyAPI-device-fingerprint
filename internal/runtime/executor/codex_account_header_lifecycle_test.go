package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexDeviceAccountAliasHandshakeLifecycle(t *testing.T) {
	for _, startAlias := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("start_alias=%t/stream=%t", startAlias, stream), func(t *testing.T) {
				var handshakes, sends atomic.Int32
				captures := make(chan codexIdentityIntegrationCapture, 3)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if errUpgrade != nil {
						t.Error(errUpgrade)
						return
					}
					defer func() {
						if errClose := conn.Close(); errClose != nil {
							t.Logf("close alias fixture connection: %v", errClose)
						}
					}()
					handshakes.Add(1)
					for {
						_, body, errRead := conn.ReadMessage()
						if errRead != nil {
							return
						}
						turn := sends.Add(1)
						captures <- codexIdentityIntegrationCapture{body: bytes.Clone(body), headers: r.Header.Clone()}
						if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"alias-header-%d","status":"completed","output":[]}}`, turn))); errWrite != nil {
							return
						}
					}
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Payload = config.PayloadConfig{Override: []config.PayloadRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Params: map[string]any{"audit.-1": "once"}}}}
				exec := NewCodexWebsocketsExecutor(cfg)
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				canonical := codexIdentityIntegrationAuth(server.URL)
				aliases := canonical.Clone()
				aliases.Metadata["accountId"], aliases.Metadata["chatgptUserId"] = " account-A ", " user-A "
				delete(aliases.Metadata, "account_id")
				delete(aliases.Metadata, "chatgpt_user_id")
				firstAuth, sameAuth := canonical, aliases
				if startAlias {
					firstAuth, sameAuth = aliases, canonical
				}
				req := core.Request{Model: "gpt-5.4", Payload: codexIdentityIntegrationPayload(t)}
				original := bytes.Clone(req.Payload)
				opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
				for _, auth := range []*cliproxyauth.Auth{firstAuth, sameAuth} {
					output := codexIdentityIntegrationRun(t, exec, t.Context(), auth, req, opts, stream)
					if !bytes.Contains(output, []byte("alias-header-")) {
						t.Fatalf("missing actual completed response: %s", output)
					}
					wire := <-captures
					if got := wire.headers.Get("Chatgpt-Account-Id"); got != "account-A" {
						t.Errorf("actual handshake account = %q, want account-A", got)
					}
					if got := ojson.GetBytes(wire.body, "client_metadata.x-codex-installation-id").String(); got != codexIdentityDeviceInstallation {
						t.Errorf("same subject changed installation: %q", got)
					}
					if got := ojson.GetBytes(wire.body, "audit").Raw; got != `["once"]` {
						t.Errorf("final rules applied incorrectly: %s", got)
					}
				}
				if handshakes.Load() != 1 || sends.Load() != 2 {
					t.Fatalf("equivalent alias rebuilt connection: handshakes=%d sends=%d", handshakes.Load(), sends.Load())
				}
				changed := aliases.Clone()
				changed.Metadata["accountId"] = "account-B"
				var errChanged error
				if stream {
					var result *core.StreamResult
					result, errChanged = exec.ExecuteStream(t.Context(), changed, req, opts)
					if result != nil {
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								errChanged = chunk.Err
							}
						}
					}
				} else {
					_, errChanged = exec.Execute(t.Context(), changed, req, opts)
				}
				if !core.IsUpstreamWebsocketReplayRequired(errChanged) || handshakes.Load() != 1 || sends.Load() != 2 {
					t.Fatalf("changed alias crossed old connection: err=%v handshakes=%d sends=%d", errChanged, handshakes.Load(), sends.Load())
				}
				codexIdentityIntegrationRun(t, exec, context.Background(), changed, req, opts, stream)
				wire := <-captures
				if wire.headers.Get("Chatgpt-Account-Id") != "account-B" || handshakes.Load() != 2 || sends.Load() != 3 {
					t.Errorf("new independent request account=%q handshakes=%d sends=%d", wire.headers.Get("Chatgpt-Account-Id"), handshakes.Load(), sends.Load())
				}
				// Independently derived from the documented account-B/user-A seed.
				if got := ojson.GetBytes(wire.body, "client_metadata.x-codex-installation-id").String(); got != "57348c0e-1b2e-4a63-9b0a-c8d7367fe80e" {
					t.Errorf("new subject did not use its own installation: %q", got)
				}
				if !bytes.Equal(req.Payload, original) {
					t.Error("execution mutated shared original input")
				}
			})
		}
	}
}

func TestCodexDeviceAccountAliasModelHeaderOverride(t *testing.T) {
	const model = "codex-account-alias-override"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Chatgpt-Account-Id": "model-account"}}}})
	defer reg.UnregisterClient(t.Name())
	captured := make(chan codexIdentityIntegrationCapture, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Error(errRead)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		captured <- codexIdentityIntegrationCapture{body: body, headers: r.Header.Clone()}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"header-override\",\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	defer server.Close()
	auth := codexIdentityIntegrationAuth(server.URL)
	auth.Metadata["accountId"] = "account-A"
	delete(auth.Metadata, "account_id")
	auth.Attributes["header:Chatgpt-Account-Id"] = "operator-account"
	exec := NewCodexExecutor(codexIdentityIntegrationConfig())
	doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
	if errSet := doc.Set("model", model); errSet != nil {
		t.Fatal(errSet)
	}
	req := core.Request{Model: model, Payload: doc.Bytes()}
	codexIdentityIntegrationRun(t, exec, t.Context(), auth, req, core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}, false)
	wire := <-captured
	if got := wire.headers.Get("Chatgpt-Account-Id"); got != "model-account" {
		t.Errorf("final model account override was restored to a built-in value: %q", got)
	}
	if got := ojson.GetBytes(wire.body, "client_metadata.x-codex-installation-id").String(); got != codexIdentityDeviceInstallation {
		t.Errorf("operator account header replaced the trusted fingerprint seed: %q", got)
	}
}

func TestCodexDeviceAccountAliasWebsocketHeaderOverride(t *testing.T) {
	for _, modelOverride := range []bool{false, true} {
		t.Run(fmt.Sprintf("model_override=%t", modelOverride), func(t *testing.T) {
			model := "codex-account-alias-ws-override"
			want := "operator-account"
			if modelOverride {
				want = "model-account"
				reg := registry.GetGlobalRegistry()
				reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Chatgpt-Account-Id": want}}}})
				defer reg.UnregisterClient(t.Name())
			}
			captured := make(chan http.Header, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured <- r.Header.Clone()
				conn, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if errUpgrade != nil {
					t.Error(errUpgrade)
					return
				}
				defer func() {
					if errClose := conn.Close(); errClose != nil {
						t.Logf("close override fixture connection: %v", errClose)
					}
				}()
				if _, _, errRead := conn.ReadMessage(); errRead != nil {
					return
				}
				if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"ws-account-override","status":"completed","output":[]}}`)); errWrite != nil {
					t.Error(errWrite)
				}
			}))
			defer server.Close()
			auth := codexIdentityIntegrationAuth(server.URL)
			auth.Metadata["accountId"] = "account-A"
			delete(auth.Metadata, "account_id")
			auth.Attributes["header:Chatgpt-Account-Id"] = "operator-account"
			exec := NewCodexWebsocketsExecutor(codexIdentityIntegrationConfig())
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			doc := ojson.NewDoc(codexIdentityIntegrationPayload(t))
			if errSet := doc.Set("model", model); errSet != nil {
				t.Fatal(errSet)
			}
			req := core.Request{Model: model, Payload: doc.Bytes()}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: codexIdentityIntegrationHeaders(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
			codexIdentityIntegrationRun(t, exec, t.Context(), auth, req, opts, false)
			actual := (<-captured).Values("Chatgpt-Account-Id")
			if !reflect.DeepEqual(actual, []string{want}) {
				t.Errorf("actual websocket account headers = %q, want one final override %q", actual, want)
			}
		})
	}
}

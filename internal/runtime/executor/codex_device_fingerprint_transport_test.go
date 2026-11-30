package executor

import (
	"context"
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexDeviceFingerprintWebsocketRecordOwnsHandshake(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, change := range []string{"distinct-record", "new-registration", "initially-unversioned"} {
			t.Run(fmt.Sprintf("%s/stream=%t", change, stream), func(t *testing.T) {
				server, frames, connections := newCodexDeviceWSServer(t)
				exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
				exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
				defer exec.CloseExecutionSession(t.Name())
				manager := cliproxyauth.NewManager(nil, nil, nil)
				manager.RegisterExecutor(exec)
				record := codexDeviceWSAuth(server.URL)
				record.ID = "record.json"
				first, err := manager.Register(t.Context(), record)
				if err != nil {
					t.Fatal(err)
				}
				opts := managedInstructionsOptions(t)
				body := `{"input":[],"client_metadata":{"x-codex-installation-id":"client"}}`
				if change == "initially-unversioned" {
					initial := first.Clone()
					initial.RegistrationEpoch = 0
					if err = runCodexDeviceWSTurn(t, exec, t.Context(), initial, opts, body, stream); err != nil {
						t.Fatal(err)
					}
					<-frames
				}
				if err = runCodexDeviceWSTurn(t, exec, t.Context(), first, opts, body, stream); err != nil {
					t.Fatal(err)
				}
				<-frames

				next := first.Clone()
				if change == "distinct-record" {
					next.ID = "record.json "
					next.RegistrationEpoch = 0
				}
				next.Metadata["access_token"] = "synthetic-replacement"
				current, err := manager.Register(t.Context(), next)
				if err != nil {
					t.Fatal(err)
				}
				if first.ID == current.ID && first.RegistrationEpoch == current.RegistrationEpoch {
					t.Fatal("expected a separate registration")
				}
				const delta = `{"input":[],"previous_response_id":"r0"}`
				if err = runCodexDeviceWSTurn(t, exec, t.Context(), current, opts, delta, stream); !core.IsUpstreamWebsocketReplayRequired(err) {
					t.Fatalf("incremental request on another registration returned %v, want replay", err)
				}
				if len(frames) != 0 || connections.Load() != 1 {
					t.Fatal("registration change sent the incremental request or opened another socket")
				}
				if err = runCodexDeviceWSTurn(t, exec, t.Context(), current, opts, body, stream); err != nil {
					t.Fatal(err)
				}
				fresh := <-frames
				if fresh.connection != 2 || fresh.headers.Get("Authorization") != "Bearer synthetic-replacement" {
					t.Fatal("full request did not use the replacement credential's own handshake")
				}
			})
		}
	}
}

func TestCodexDeviceFingerprintDuplexRegistrationChange(t *testing.T) {
	server, frames, connections := newCodexDeviceWSServer(t)
	exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", ResponseSteering: true}})
	exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexDeviceWSAuth(server.URL)
	auth.RegistrationEpoch = 1
	opts := managedInstructionsOptions(t)
	// Fault injection in the writer, between the initial authenticated create
	// and preparation of the append. The bearer, public ID and subject match.
	opts.RequestAfterAuthInterceptor = func(context.Context, core.RequestAfterAuthInterceptRequest) core.RequestAfterAuthInterceptResponse {
		auth.RegistrationEpoch = 2
		return core.RequestAfterAuthInterceptResponse{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	input := make(chan core.WebsocketInput, 1)
	ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), input)
	result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":[]}`)}, opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range result.Chunks {
		}
	}()
	var parent string
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
			parent = ojson.GetBytes(chunk.Payload, "response.id").String()
			break
		}
	}
	if parent == "" {
		t.Fatal("missing upstream parent")
	}
	<-frames
	input <- core.WebsocketInput{Payload: fmt.Appendf(nil, `{"type":"response.append","previous_response_id":%q,"input":[]}`, parent)}
	var rejected bool
	for chunk := range result.Chunks {
		if core.IsUpstreamWebsocketReplayRequired(chunk.Err) {
			rejected = true
		}
		if ojson.GetBytes(chunk.Payload, "type").String() == "response.completed" {
			t.Fatal("append from a different registration reached the authenticated socket")
		}
	}
	if !rejected || len(frames) != 0 || connections.Load() != 1 {
		t.Fatal("duplex did not reject the registration change before sending")
	}
}

func TestCodexDeviceFingerprintWebsocketPreviousAfterLossAndReload(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			server, frames, connections := newCodexDeviceWSServer(t)
			enabled := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device"}})
			enabled.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer enabled.CloseExecutionSession(t.Name())
			opts := managedInstructionsOptions(t)
			auth := codexDeviceWSAuth(server.URL)
			const body = `{"input":[],"client_metadata":{"x-codex-installation-id":"client"}}`
			if err := runCodexDeviceWSTurn(t, enabled, t.Context(), auth, opts, body, stream); err != nil {
				t.Fatal(err)
			}
			<-frames
			sess := enabled.getOrCreateSession(t.Name())
			sess.connMu.Lock()
			old := sess.conn
			sess.connMu.Unlock()
			enabled.invalidateUpstreamConnWithoutDisconnectNotify(sess, old, "test_disconnect", nil)

			reloaded := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "off"}})
			reloaded.store = enabled.store
			const delta = `{"input":[],"previous_response_id":"r0"}`
			if err := runCodexDeviceWSTurn(t, reloaded, t.Context(), auth, opts, delta, stream); !core.IsUpstreamWebsocketReplayRequired(err) {
				t.Fatalf("continuation on lost device socket returned %v, want replay", err)
			}
			if len(frames) != 0 || connections.Load() != 1 {
				t.Fatal("continuation redialed after disabling device")
			}
			if err := runCodexDeviceWSTurn(t, reloaded, t.Context(), auth, opts, body, stream); err != nil {
				t.Fatal(err)
			}
			fresh := <-frames
			if fresh.connection != 2 {
				t.Fatalf("full request used connection %d, want a fresh handshake", fresh.connection)
			}
		})
	}
}

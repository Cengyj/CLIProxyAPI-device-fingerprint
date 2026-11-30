package executor

import (
	"fmt"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// The local peer receives the actual managed instruction prefix restored by
// CPA. All branches intentionally use the same downstream session header.
func TestCodexConvergedInstructionOwnersOnWire(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		t.Run(mode, func(t *testing.T) {
			peer, captured, _ := newCodexHostedImageTestServer(t, "http")
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}}
			exec := NewCodexExecutor(cfg)
			a := fingerprintHTTPAuth(peer.URL)
			a.Metadata["plan_type"] = "team"
			a.Metadata["chatgpt_user_id"] = "member"
			a.RegistrationEpoch = 3
			b := a.Clone()
			b.ID += ".second"
			newer := a.Clone()
			newer.RegistrationEpoch++
			cases := []struct {
				caller, execution, root, baseline string
				auth                              *coreauth.Auth
			}{
				{"caller-a", "exec-a", "a", "first", a}, {"caller-a", "exec-b", "a", "second", a},
				{"caller-b", "exec-a", "a", "third", a}, {"caller-a", "exec-a", "a", "other file", b},
				{"caller-a", "exec-a", "a", "rebuilt", newer}, {"caller-a", "", "a", "plain HTTP", a},
				{"caller-a", "", "b", "another flat root", a},
			}
			for _, marker := range []string{"start", "reuse"} {
				for _, tc := range cases {
					opts := managedInstructionsOptions(t)
					opts.Metadata[core.CanonicalSessionIDMetadataKey] = "same-header-session"
					opts.Metadata[core.CallerScopeMetadataKey] = tc.caller
					opts.Metadata[core.ExecutionSessionMetadataKey] = tc.execution
					doc := ojson.NewDocString(`{"input":"hello","client_metadata":{}}`)
					_ = doc.Set("client_metadata.cpa_session_instructions", marker)
					_ = doc.Set("client_metadata.session_id", tc.root)
					if marker == "start" {
						_ = doc.Set("instructions", tc.baseline)
					}
					_, err := exec.Execute(t.Context(), tc.auth, core.Request{Model: "gpt-5.4", Payload: doc.Bytes()}, opts)
					if err != nil {
						t.Fatal(err)
					}
					sent := <-captured
					prefix := ojson.GetBytes(sent.body, "input.0.content.0.text").Str
					t.Logf("marker=%s caller=%s execution=%s flat_root=%s file=%s epoch=%d prefix=%q", marker, tc.caller, tc.execution, tc.root, tc.auth.ID, tc.auth.RegistrationEpoch, prefix)
					if prefix != tc.baseline {
						t.Errorf("%s source=%q expected prefix=%q, received=%q", marker, fmt.Sprint(tc.caller, "/", tc.execution), tc.baseline, prefix)
					}
				}
			}
		})
	}
}

func TestCodexInstructionContinuationInheritsVerifiedRoot(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint("stream=", stream), func(t *testing.T) {
			peer, frames, connections := newCodexDeviceWSServer(t)
			exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}})
			exec.store = &codexWebsocketSessionStore{}
			opts := managedInstructionsOptions(t)
			auth := fingerprintHTTPAuth(peer.URL)
			auth.Metadata["chatgpt_user_id"] = "member"
			auth.Metadata["plan_type"] = "team"
			t.Cleanup(func() { exec.CloseExecutionSession(t.Name()) })
			const start = `{"input":"first","instructions":"scoped","client_metadata":{"session_id":"real root","cpa_session_instructions":"start"}}`
			req := core.Request{Model: "gpt-5.4", Payload: []byte(start)}
			response, err := exec.Execute(t.Context(), auth, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			parent := ojson.GetBytes(response.Payload, "id").Str
			if parent == "" {
				t.Fatal("missing first response")
			}
			first := <-frames
			delta := ojson.NewDocString(`{"input":"second","client_metadata":{"session_id":"conflicting frame root","cpa_session_instructions":"reuse"}}`)
			_ = delta.Set("previous_response_id", parent)
			if err := runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, delta.String(), stream); err != nil {
				t.Fatal(err)
			}
			second := <-frames
			if first.connection != second.connection || connections.Load() != 1 || ojson.GetBytes(second.body, "previous_response_id").Str != parent || ojson.GetBytes(first.body, "client_metadata.thread_id").Str != ojson.GetBytes(second.body, "client_metadata.thread_id").Str {
				t.Fatal("instruction delta changed the parent binding")
			}
		})
	}
}

// A configured session/full mode without a reliable member operates at device
// scope. Changing that setting must preserve an existing device-mode baseline.
func TestCodexDowngradedInstructionsRetainDeviceBaseline(t *testing.T) {
	peer, frames, _ := newCodexHostedImageTestServer(t, "http")
	auth := fingerprintHTTPAuth(peer.URL)
	auth.Metadata["plan_type"] = "team"
	opts := managedInstructionsOptions(t)
	for _, mode := range []string{"device", "session", "full"} {
		exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
		payload := `{"input":"replay","client_metadata":{"cpa_session_instructions":"reuse"}}`
		if mode == "device" {
			payload = `{"instructions":"device baseline","input":"initial","client_metadata":{"cpa_session_instructions":"start"}}`
		}
		_, err := exec.Execute(t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: []byte(payload)}, opts)
		if err != nil {
			t.Errorf("%s full input: %v", mode, err)
			continue
		}
		if got := ojson.GetBytes((<-frames).body, "input.0.content.0.text").Str; got != "device baseline" {
			t.Errorf("%s got prefix %q", mode, got)
		}
	}
}

// The managed-instructions protocol accepts X-Session-Id as an explicit
// logical session. Standalone HTTP calls have no execution-session fallback.
func TestCodexInstructionFullReplayXSessionHeader(t *testing.T) {
	peer, frames, _ := newCodexHostedImageTestServer(t, "http")
	exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}})
	auth := fingerprintHTTPAuth(peer.URL)
	auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
	opts := managedInstructionsOptions(t)
	delete(opts.Metadata, core.ExecutionSessionMetadataKey)
	opts.Headers.Del("Session-Id")
	opts.Headers.Set("X-Session-Id", t.Name())
	var firstThread string
	for _, payload := range []string{
		`{"input":"start","instructions":"logical baseline","client_metadata":{"cpa_session_instructions":"start"}}`,
		`{"input":"complete replay","client_metadata":{"cpa_session_instructions":"reuse"}}`,
	} {
		_, err := exec.Execute(t.Context(), auth, core.Request{Model: "gpt-5.4", Payload: []byte(payload)}, opts)
		if err != nil {
			t.Fatal(err)
		}
		got := <-frames
		if prefix := ojson.GetBytes(got.body, "input.0.content.0.text").Str; prefix != "logical baseline" {
			t.Fatalf("wrong prefix %q", prefix)
		}
		thread := ojson.GetBytes(got.body, "client_metadata.thread_id").Str
		if thread == "" || firstThread != "" && thread == firstThread {
			t.Fatalf("X-Session-Id incorrectly established a public fingerprint root: thread=%q original=%q", thread, firstThread)
		}
		firstThread = thread
	}
}

func TestCodexConvergedInstructionsReconnect(t *testing.T) {
	peer, frames, count := newCodexDeviceWSServer(t)
	exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}})
	exec.store = &codexWebsocketSessionStore{}
	auth := codexDeviceWSAuth(peer.URL)
	auth.Metadata["plan_type"], auth.Metadata["chatgpt_user_id"] = "team", "member"
	opts := managedInstructionsOptions(t)
	opts.Headers.Set("Session-Id", uuid.NewString())
	run := func(body string) error { return runCodexDeviceWSTurn(t, exec, t.Context(), auth, opts, body, true) }
	const start = `{"input":"first","instructions":"original","client_metadata":{"cpa_session_instructions":"start"}}`
	const replay = `{"input":"complete replay","client_metadata":{"cpa_session_instructions":"reuse"}}`
	if err := run(start); err != nil {
		t.Fatal(err)
	}
	first := <-frames
	defer exec.CloseExecutionSession(t.Name())
	// Retiring just the physical upstream socket removes response proof.
	exec.CloseExecutionSession(t.Name())
	if err := run(`{"previous_response_id":"r0","input":"delta","client_metadata":{"cpa_session_instructions":"reuse"}}`); !core.IsUpstreamWebsocketReplayRequired(err) {
		t.Fatalf("lost socket accepted delta: %v", err)
	}
	if err := run(replay); err != nil {
		t.Fatal(err)
	}
	second := <-frames
	if first.connection == second.connection || count.Load() != 2 || ojson.GetBytes(second.body, "input.0.content.0.text").Str != "original" {
		t.Fatalf("wrong reconnect restoration: %s", second.body)
	}
	// A second downstream execution supplies independent full instructions.
	other := t.Name() + "/other"
	opts.Metadata[core.ExecutionSessionMetadataKey] = other
	defer exec.CloseExecutionSession(other)
	if err := run(replay); helps.CodexSessionInstructionErrorStatus(err) != 409 {
		t.Fatalf("independent execution reuse: %v", err)
	}
	if err := run(`{"input":"new execution","instructions":"independent","client_metadata":{"cpa_session_instructions":"start"}}`); err != nil {
		t.Fatal(err)
	}
	if got := ojson.GetBytes((<-frames).body, "input.0.content.0.text").Str; got != "independent" {
		t.Fatalf("independent start got %q", got)
	}
}

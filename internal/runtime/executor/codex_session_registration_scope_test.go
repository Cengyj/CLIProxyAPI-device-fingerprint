package executor

import (
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Managers issue their epochs independently. Their identical public subjects,
// local IDs and epochs must not grant access to each other's private state.
func TestCodexSessionInstructionsSeparateManagerRegistrations(t *testing.T) {
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			peer, frames, sends := newCodexHostedImageTestServer(t, "http")
			exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
			source := fingerprintHTTPAuth(peer.URL)
			source.ID = t.Name()
			source.Metadata["plan_type"], source.Metadata["chatgpt_user_id"] = "team", "member"
			var records []*coreauth.Auth
			for range 2 {
				manager := coreauth.NewManager(nil, nil, nil)
				record, err := manager.Register(t.Context(), source.Clone())
				if err != nil {
					t.Fatal(err)
				}
				records = append(records, record)
			}
			if records[0].RegistrationEpoch != records[1].RegistrationEpoch || records[0].CodexFileCredentialDone() == records[1].CodexFileCredentialDone() {
				t.Fatal("fixture needs colliding epochs and separate live registrations")
			}
			opts := managedInstructionsOptions(t)
			run := func(record *coreauth.Auth, body string) error {
				_, err := exec.Execute(t.Context(), record, core.Request{Model: "gpt-5.4", Payload: []byte(body)}, opts)
				return err
			}
			const startA = `{"instructions":"manager-A-private","input":"first","client_metadata":{"session_id":"same-root","cpa_session_instructions":"start"}}`
			const startB = `{"instructions":"manager-B-private","input":"first","client_metadata":{"session_id":"same-root","cpa_session_instructions":"start"}}`
			const reuse = `{"input":"complete replay","client_metadata":{"session_id":"same-root","cpa_session_instructions":"reuse"}}`
			if err := run(records[0], startA); err != nil {
				t.Fatal(err)
			}
			first := <-frames
			if got := ojson.GetBytes(first.body, "input.0.content.0.text").Str; got != "manager-A-private" {
				t.Fatalf("positive baseline prefix = %q", got)
			}
			if mode == "off" || mode == "device" {
				// The pre-existing instruction protocol keeps its legacy key in
				// these modes; this change must not widen convergence's scope.
				if err := run(records[1], reuse); err != nil {
					t.Fatal(err)
				}
				if got := ojson.GetBytes((<-frames).body, "input.0.content.0.text").Str; got != "manager-A-private" {
					t.Fatalf("legacy instruction behavior changed: %q", got)
				}
				return
			}
			if err := run(records[1], reuse); helps.CodexSessionInstructionErrorStatus(err) != 409 {
				t.Fatalf("foreign manager restored private instructions: error=%v sends=%d", err, sends.Load())
			}
			if sends.Load() != 1 {
				t.Fatal("foreign reuse reached upstream")
			}
			if err := run(records[1], startB); err != nil {
				t.Fatal(err)
			}
			second := <-frames
			if got := ojson.GetBytes(second.body, "input.0.content.0.text").Str; got != "manager-B-private" {
				t.Fatalf("new manager baseline = %q", got)
			}
			if ojson.GetBytes(first.body, "client_metadata.session_id").Str != ojson.GetBytes(second.body, "client_metadata.session_id").Str {
				t.Fatal("private registration isolation changed public subject identity")
			}
			if err := run(records[0].Clone(), reuse); err != nil {
				t.Fatal(err)
			}
			if got := ojson.GetBytes((<-frames).body, "input.0.content.0.text").Str; got != "manager-A-private" {
				t.Fatalf("original manager lost baseline: %q", got)
			}
		})
	}
}

func TestCodexPrivateCacheOwnersSeparateManagerRegistrations(t *testing.T) {
	source := fingerprintHTTPAuth("http://localhost")
	source.Metadata["plan_type"], source.Metadata["chatgpt_user_id"] = "team", "member"
	var records []*coreauth.Auth
	for range 2 {
		manager := coreauth.NewManager(nil, nil, nil)
		record, err := manager.Register(t.Context(), source.Clone())
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}})
	const route = "http://localhost/responses"
	policy, _ := exec.resolveDeviceAttempt(records[0], false, route)
	if !policy.SessionMode() {
		t.Fatal("fixture did not activate session convergence")
	}
	opts := managedInstructionsOptions(t)
	req := core.Request{Payload: []byte(`{"model":"gpt-5.4","messages":[],"metadata":{"user_id":"{\"session_id\":\"same-session\"}"}}`)}
	doc := ojson.NewDoc(req.Payload)
	var root helps.CodexSessionRoot
	root[0] = 1
	toolKey := func(a *coreauth.Auth) string { return policy.WebsocketToolOwner(a, root, "same-execution", route) }
	replayKey := func(a *coreauth.Auth) string {
		return (codexReplayOwner{policy: policy, auth: a, route: route}).sessionKey(t.Context(), sdktranslator.FormatClaude, req, opts, doc)
	}
	for name, key := range map[string]func(*coreauth.Auth) string{"tools": toolKey, "reasoning": replayKey} {
		t.Run(name, func(t *testing.T) {
			first := key(records[0])
			if first == "" || first != key(records[0].Clone()) {
				t.Fatal("the same registration must retain its cache owner")
			}
			if first == key(records[1]) {
				t.Fatal("separate managers share a private cache owner")
			}
		})
	}
}

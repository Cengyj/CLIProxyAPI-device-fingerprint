package helps

import (
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// A parent's thread is a fallback for a new input, not proof that it may
// override an explicit root session. Verified continuation roots are supplied
// by the execution/connection owner before the policy prepares the attempt.
func TestCodexSessionOriginalParentFallback(t *testing.T) {
	parent := NewCodexLogicalTurn(nil, http.Header{"Thread-Id": {"root-thread"}}, "caller", "").Root
	for _, test := range []struct {
		name, body string
		headers    http.Header
		want       CodexSessionRoot
	}{
		{
			name: "body parent beats child thread",
			body: `{"client_metadata":{"thread_id":"child-thread","x-codex-turn-metadata":"{\"parent_thread_id\":\"root-thread\",\"thread_id\":\"other-child\"}"}}`,
			want: parent,
		},
		{
			name:    "header turn parent beats child thread",
			body:    `{"client_metadata":{"thread_id":"child-thread"}}`,
			headers: http.Header{"X-Codex-Turn-Metadata": {`{"parent_thread_id":"root-thread"}`}},
			want:    parent,
		},
		{
			name:    "explicit body root beats parent hint",
			body:    `{"client_metadata":{"session_id":"original-session","x-codex-turn-metadata":"{\"parent_thread_id\":\"root-thread\"}"}}`,
			headers: http.Header{"X-Codex-Parent-Thread-Id": {"other-root"}},
			want:    CodexSourceSessionRoot("caller", "original-session"),
		},
		{
			name:    "body turn root beats independent header",
			body:    `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"original-session\",\"parent_thread_id\":\"root-thread\"}"}}`,
			headers: http.Header{"Session-Id": {"header-session"}},
			want:    CodexSourceSessionRoot("caller", "original-session"),
		},
		{
			name: "independent underscore alias beats header turn",
			headers: http.Header{
				"Session_id":            {"original-session"},
				"X-Codex-Turn-Metadata": {`{"session_id":"header-turn-session","parent_thread_id":"root-thread"}`},
			},
			want: CodexSourceSessionRoot("caller", "original-session"),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			for range 32 {
				if got := NewCodexLogicalTurn([]byte(test.body), test.headers, "caller", "owned-execution").Root; got != test.want {
					t.Fatalf("original root = %x, want %x", got, test.want)
				}
			}
		})
	}
}

// Public convergence is deliberately coarser than execution ownership. These
// checks exercise the instruction store's actual key boundary, not the wire ID
// as an approximation of that boundary.
func TestCodexSessionPublicIdentityDoesNotOwnInstructions(t *testing.T) {
	auth := codexDeviceTestAuth("file", "workspace")
	auth.Metadata["plan_type"] = "team"
	auth.Metadata["chatgpt_user_id"] = "member"
	auth.Metadata["codex_installation_id"] = codexDeviceTestID
	auth.RegistrationEpoch = 1
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
	policy := new(CodexDeviceResolver).Resolve(cfg, auth, false, codexDeviceTestURL)
	req := core.Request{Payload: []byte(`{"client_metadata":{"session_id":"root"}}`)}
	opts := core.Options{Headers: http.Header{"Session-Id": {"root"}}, Metadata: map[string]any{
		core.CallerScopeMetadataKey: "caller", core.ExecutionSessionMetadataKey: "execution",
	}}
	root := NewCodexLogicalTurn(req.Payload, opts.Headers, "caller", "execution").Root
	ids := policy.SessionIDs(CodexLogicalTurn{Root: root})
	owner := policy.InstructionOwner(auth, root)
	key := codexInstructionKey(req, opts, owner)
	if key == "" || ids.IsZero() || ids.ThreadID != ids.SessionID {
		t.Fatal("fixture did not enter full mode with an owned instruction key")
	}
	for _, field := range []string{core.CallerScopeMetadataKey, core.ExecutionSessionMetadataKey} {
		original := opts.Metadata[field]
		opts.Metadata[field] = "independent"
		if other := codexInstructionKey(req, opts, owner); other == "" || other == key {
			t.Fatalf("different %s retained the instruction key", field)
		}
		opts.Metadata[field] = original
	}
	otherRoot := NewCodexLogicalTurn(req.Payload, opts.Headers, "other-caller", "other-execution").Root
	if other := policy.SessionIDs(CodexLogicalTurn{Root: otherRoot}); other.SessionID != ids.SessionID || other.ThreadID != ids.ThreadID {
		t.Fatal("full wire identity unexpectedly depends on the caller")
	}
	auth.RegistrationEpoch++
	if other := codexInstructionKey(req, opts, policy.InstructionOwner(auth, root)); other == key {
		t.Fatal("recreated registration retained the instruction key")
	}
	auth.Metadata["chatgpt_user_id"] = "other-member"
	otherPolicy := new(CodexDeviceResolver).Resolve(cfg, auth, false, codexDeviceTestURL)
	if otherPolicy.ID != policy.ID || otherPolicy.CredentialSubject() == policy.CredentialSubject() || otherPolicy.SessionIDs(CodexLogicalTurn{Root: root}).SessionID == ids.SessionID {
		t.Fatal("shared explicit installation merged two members")
	}
}

func TestCodexSessionLeavesSimilarAndProtocolFieldsUntouched(t *testing.T) {
	policy := CodexDevicePolicy{Enabled: true, Mode: CodexDeviceModeFull, ID: codexDeviceTestID, sessionID: codexDeviceOtherID}
	raw := []byte(`{"prompt_cache_key":"original","conversation_id":"original","previous_response_id":"response","response_id":"response","call_id":"call","item_id":"item","client_metadata":{"session_id":"original","session-id":"near-session","thread-id":"near-thread","window_id":"near-window","x-codex-turn-metadata":"{\"session-id\":\"near-session\",\"thread-id\":\"near-thread\",\"window-id\":\"near-window\",\"precision\":900719925474099399999,\"turn_id\":\"turn\",\"turn_started_at_unix_ms\":9007199254740993}"}}`)
	headers := http.Header{"Session-Id": {"original"}, "X-Session-Id": {"near-session"}, "Thread_id": {"near-thread"}, "Conversation_id": {"original"}, "X-Client-Request-Id": {"request"}}
	ids := policy.SessionIDs(NewCodexLogicalTurn(raw, headers, "caller", ""))
	doc := ojson.NewDoc(raw)
	if err := policy.ApplyDoc(doc, false, raw); err != nil {
		t.Fatal(err)
	}
	if err := policy.ApplySessionDoc(doc, ids, raw); err != nil {
		t.Fatal(err)
	}
	policy.ApplyHeaders(headers)
	policy.ApplySessionHeaders(headers, ids)
	for _, path := range []string{"prompt_cache_key", "conversation_id", "previous_response_id", "response_id", "call_id", "item_id", "client_metadata.session-id", "client_metadata.thread-id", "client_metadata.window_id"} {
		if got, want := doc.Get(path).Raw, ojson.GetBytes(raw, path).Raw; got != want {
			t.Errorf("%s changed: %s -> %s", path, want, got)
		}
	}
	turn := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").Str)
	for _, path := range []string{"session-id", "thread-id", "window-id", "precision"} {
		if got, want := turn.Get(path).Raw, ojson.Parse(ojson.GetBytes(raw, "client_metadata.x-codex-turn-metadata").Str).Get(path).Raw; got != want {
			t.Errorf("turn.%s changed: %s -> %s", path, want, got)
		}
	}
	for name, want := range map[string]string{"X-Session-Id": "near-session", "Thread_id": "near-thread", "Conversation_id": "original", "X-Client-Request-Id": "request"} {
		if got := headers[name][0]; got != want {
			t.Errorf("%s changed: %q -> %q", name, want, got)
		}
	}
	if got := turn.Get("turn_started_at_unix_ms").Raw; got != "9007199254740993" {
		t.Fatalf("supported integer timestamp rounded to %s", got)
	}
}

func TestCodexSessionClearedEvidenceDisownsPlanAttribute(t *testing.T) {
	for _, cleared := range []string{"id_token", "plan_type"} {
		t.Run(cleared, func(t *testing.T) {
			auth := codexDeviceTestAuth("file", "account")
			auth.Attributes["plan_type"] = "plus"
			auth.Metadata["chatgpt_user_id"] = ""
			cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
			before := new(CodexDeviceResolver).Resolve(cfg, auth, false, codexDeviceTestURL)
			if !before.SessionMode() {
				t.Fatal("explicit attribute without a clearing marker was rejected")
			}
			// A file snapshot can be updated before its auxiliary attributes are
			// synchronized. An explicit empty canonical value owns that boundary.
			auth.Metadata[cleared] = ""
			after := new(CodexDeviceResolver).Resolve(cfg, auth, false, codexDeviceTestURL)
			if after.ID != before.ID || after.SessionMode() {
				t.Fatalf("cleared %s retained public identity or changed installation", cleared)
			}
		})
	}
}

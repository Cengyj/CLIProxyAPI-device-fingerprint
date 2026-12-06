package helps

import (
	"fmt"
	"testing"

	"github.com/gorilla/websocket"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexWebsocketInstructionStateBoundaries(t *testing.T) {
	var state CodexWebsocketInstructionState
	first, other := &websocket.Conn{}, &websocket.Conn{}
	state.Remember(first, "owner", "binding", "absent", "")
	if raw, known := state.Lookup(first, "owner", "binding", "absent"); raw != "" || !known {
		t.Fatal("a confirmed parent with absent instructions must remain distinguishable")
	}
	state.Remember(first, "owner", "binding", "null", "null")
	for _, boundary := range []struct {
		conn    *websocket.Conn
		owner   string
		binding string
		parent  string
	}{
		{other, "owner", "binding", "null"},
		{first, "other-owner", "binding", "null"},
		{first, "owner", "other-binding", "null"},
		{first, "owner", "binding", "unknown"},
		{nil, "owner", "binding", "null"},
	} {
		if _, known := state.Lookup(boundary.conn, boundary.owner, boundary.binding, boundary.parent); known {
			t.Errorf("crossed a connection, owner, binding or parent boundary: %+v", boundary)
		}
	}
	for i := 0; i < 17; i++ {
		state.Remember(first, "owner", "binding", fmt.Sprintf("response-%d", i), `"BASE"`)
	}
	if len(state.parents) != 16 || len(state.order) != 16 {
		t.Fatalf("parent proofs exceeded their window: parents=%d order=%d", len(state.parents), len(state.order))
	}
	if _, known := state.Lookup(first, "owner", "binding", "response-0"); known {
		t.Fatal("oldest parent was not evicted")
	}
	if raw, ready := state.Latest(first, "owner", "binding"); !ready || raw != `"BASE"` {
		t.Fatal("evicting old parent proofs removed the last instruction setting")
	}
	state.Remember(other, "owner", "binding", "new-connection", `"NEW"`)
	state.Reset(first)
	if raw, known := state.Lookup(other, "owner", "binding", "new-connection"); !known || raw != `"NEW"` {
		t.Fatal("a late old-connection reset removed new connection settings")
	}
	state.Reset(other)
	if state.conn != nil || len(state.parents) != 0 || len(state.order) != 0 || state.raw != "" {
		t.Fatal("disconnect retained settings or connection")
	}
}

func TestCodexWebsocketInstructionOwnerScope(t *testing.T) {
	auth := &coreauth.Auth{ID: "credential.json", Provider: "codex", Metadata: map[string]any{
		"account_id": "account", "chatgpt_user_id": "user", "access_token": "test-token",
	}}
	opts := core.Options{Metadata: map[string]any{core.CallerScopeMetadataKey: "caller"}}
	owner := CodexWebsocketInstructionOwner(auth, opts)
	if owner == "" {
		t.Fatal("missing trusted owner")
	}
	rotated := auth.Clone()
	rotated.Metadata["access_token"] = "rotated-test-token"
	if CodexWebsocketInstructionOwner(rotated, opts) != owner {
		t.Fatal("token rotation changed a stable trusted owner")
	}
	for _, key := range []string{"account_id", "chatgpt_user_id"} {
		changed := auth.Clone()
		changed.Metadata[key] = "other"
		if CodexWebsocketInstructionOwner(changed, opts) == owner {
			t.Errorf("owner ignored changed %s", key)
		}
	}
	otherCaller := "other-caller"
	opts.WebsocketCallerScope = &otherCaller
	if CodexWebsocketInstructionOwner(auth, opts) == owner {
		t.Fatal("authenticated callers shared instructions")
	}
	if CodexWebsocketInstructionOwner(nil, opts) != "" || CodexWebsocketInstructionOwner(&coreauth.Auth{}, opts) != "" {
		t.Fatal("missing credentials received a global owner")
	}
}

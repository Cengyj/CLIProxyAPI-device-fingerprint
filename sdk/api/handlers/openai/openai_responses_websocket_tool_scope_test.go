package openai

import (
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

func TestResponsesWebsocketToolCacheOwnerNamespaces(t *testing.T) {
	key := func(caller, socket, logical string) string {
		req := httptest.NewRequest("GET", "/v1/responses", nil)
		req.Header.Set("Session-Id", logical)
		return websocketToolCacheOwnerKey(websocketDownstreamSessionKey(req), session.CallerScope(caller), socket)
	}
	if key("alice", "socket-a", "logical") == key("bob", "socket-b", "logical") {
		t.Error("different authenticated principals need independent tool-cache namespaces")
	}
	if key("alice", "socket-a", "logical") != key("alice", "socket-b", "logical") {
		t.Error("overlapping sockets of the same caller and logical session lost continuity")
	}
	if key("", "socket-a", "logical") == key("", "socket-b", "logical") {
		t.Error("unidentified connections need independent tool-cache namespaces")
	}
	if key("alice", "socket-a", "logical") == key("alice", "socket-a", "other") || key("alice", "socket-a", "") != "" {
		t.Error("session boundary changed")
	}
}

package helps

import (
	"encoding/hex"
	"strings"

	"github.com/gorilla/websocket"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// CodexWebsocketInstructionState retains only caller settings for confirmed
// responses. The owning session serializes every method with its connection lock.
// Connection, trusted owner, and binding must all match before a parent is read.
type CodexWebsocketInstructionState struct {
	conn    *websocket.Conn
	owner   string
	binding string
	parents map[string]struct{}
	order   []string
	raw     string
}

// CodexWebsocketInstructionOwner keeps settings under the selected credential
// and authenticated caller. It never uses an outbound converged session ID.
func CodexWebsocketInstructionOwner(auth *coreauth.Auth, opts core.Options) string {
	if auth == nil || strings.TrimSpace(auth.ID) == "" {
		return ""
	}
	caller, _ := opts.Metadata[core.CallerScopeMetadataKey].(string)
	if opts.WebsocketCallerScope != nil {
		caller = *opts.WebsocketCallerScope
	}
	sum := codexIdentityDigest([]string{auth.ID, codexReferenceOwnerBinding(nil, auth)}, "websocket-instruction-owner", caller)
	return hex.EncodeToString(sum[:])
}

// Lookup proves a recently confirmed parent without deriving settings from it.
// The reference's instruction inheritance always uses the last accepted turn.
func (s *CodexWebsocketInstructionState) Lookup(conn *websocket.Conn, owner, binding, parent string) (string, bool) {
	if parent == "" {
		return "", false
	}
	raw, ready := s.Latest(conn, owner, binding)
	if !ready {
		return "", false
	}
	_, ok := s.parents[parent]
	return raw, ok
}

// Latest does not replace the upstream's parent authorization. Keeping only one
// settings value prevents evicted or older parents from selecting stale text.
func (s *CodexWebsocketInstructionState) Latest(conn *websocket.Conn, owner, binding string) (string, bool) {
	if s == nil || conn == nil || owner == "" || binding == "" || s.conn != conn ||
		s.owner != owner || s.binding != binding || len(s.order) == 0 {
		return "", false
	}
	return s.raw, true
}

// Remember is called only after a successful or useful incomplete terminal.
// Raw is the pre-payload JSON value; an empty Go string represents absence.
func (s *CodexWebsocketInstructionState) Remember(conn *websocket.Conn, owner, binding, parent, raw string) {
	if s == nil || conn == nil || owner == "" || binding == "" || parent == "" {
		return
	}
	if s.conn != conn || s.owner != owner || s.binding != binding {
		*s = CodexWebsocketInstructionState{conn: conn, owner: owner, binding: binding, parents: make(map[string]struct{})}
	}
	if _, exists := s.parents[parent]; !exists {
		s.order = append(s.order, strings.Clone(parent))
	}
	s.parents[strings.Clone(parent)] = struct{}{}
	s.raw = strings.Clone(raw)
	if len(s.order) > 16 {
		delete(s.parents, s.order[0])
		s.order = s.order[1:]
	}
}

// Reset releases retained settings when their socket is detached. A cancelled
// attempt never commits settings; earlier confirmed parents remain valid.
func (s *CodexWebsocketInstructionState) Reset(conn *websocket.Conn) {
	if s != nil && (conn == nil || s.conn == conn) {
		*s = CodexWebsocketInstructionState{}
	}
}

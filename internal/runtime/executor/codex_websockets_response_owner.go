package executor

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type codexResponseDisposition uint8

const (
	codexCurrentResponse codexResponseDisposition = iota
	codexPriorResponse
	codexUnknownResponse
)

// One business invocation owns at most one response. This contains no request
// body and is shared across bootstrap buffering and the ordinary stream reader.
// History observations belong to the read instant, before that event was added.
type codexWebsocketResponseOwner struct {
	enabled bool
	id      string
}

func (o *codexWebsocketResponseOwner) observe(event codexWebsocketRead) codexResponseDisposition {
	if !o.enabled {
		return codexCurrentResponse
	}
	payload := event.payload
	kind := helps.CodexResponseEventType(payload)
	id := ojson.GetBytesNoCopy(payload, "response.id").String()
	if id == "" {
		id = ojson.GetBytesNoCopy(payload, "response_id").String()
	}
	if id != "" && (event.previouslyTerminal() || o.id != "" && id != o.id) {
		return codexPriorResponse
	}
	failure := kind == "error" || kind == "response.failed"
	terminal := isCodexTerminalEventType(kind)
	if event.historyIncomplete() {
		if id == "" && failure || o.id == "" && kind != "response.created" && (failure || terminal) {
			return codexUnknownResponse
		}
		if o.id == "" && kind != "response.created" && id != "" {
			return codexPriorResponse
		}
	}
	if o.id == "" && id != "" {
		o.id = strings.Clone(id)
	}
	return codexCurrentResponse
}

// Credential health is independent of response ownership. Other failures must
// not clear the current response's replay cache or terminate its business turn.
func codexWebsocketCredentialFailure(payload []byte, cooling bool) bool {
	var err error
	if parsed, ok := parseCodexWebsocketErrorWithCooling(payload, cooling); ok {
		err = parsed
	} else if parsed, _, ok := codexTerminalFailureErrWithCooling(payload, cooling); ok {
		err = parsed
	}
	var status interface{ StatusCode() int }
	return errors.As(err, &status) && (status.StatusCode() == http.StatusUnauthorized || status.StatusCode() == http.StatusForbidden || status.StatusCode() == http.StatusTooManyRequests)
}

func codexUnattributedWebsocketResponse() error {
	return &codexDuplexConnectionError{cause: errors.New("cannot associate websocket event after response history expired")}
}

// A downstream WebSocket carries events from multiple exchanges. HTTP streams
// carry only their own exchange, even if the upstream socket was reused.
func codexPriorResponseChunks(ctx context.Context, payload []byte) []core.StreamChunk {
	if core.DownstreamWebsocket(ctx) {
		return []core.StreamChunk{{Payload: payload, PriorResponse: true}}
	}
	return nil
}

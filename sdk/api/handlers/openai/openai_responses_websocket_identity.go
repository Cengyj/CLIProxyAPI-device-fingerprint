package openai

import (
	"bytes"
	"context"
	"strings"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The HTTP fallback reconstructs conversation input before auth selection.
// Recheck that input against the actual owner before any attempt can send it.
type codexFallbackHistory struct {
	owner   string
	session string
}

func (h *codexFallbackHistory) close() {
	if h.session != "" {
		releaseResponsesWebsocketToolCaches(h.session)
	}
}

type codexFallbackAttempt struct {
	owner   string
	request []byte
	turn    *responsesWebsocketToolCacheTurn
}

// Even without a client session header, the socket can retain an HTTP
// transcript. Keep its owner local without creating a shared cache key.
func (h *codexFallbackHistory) prepare(session string, payload []byte) ([]byte, *responsesWebsocketToolCacheTurn) {
	repaired, turn := prepareResponsesWebsocketFallbackTurn(session, payload)
	if turn == nil {
		turn = &responsesWebsocketToolCacheTurn{}
	}
	return repaired, turn
}

// Match the repair parser's decoded, case-insensitive spelling. The executor
// has already rejected ambiguous history keys on the selected device attempt.
func codexFallbackInput(payload []byte) (name, raw string) {
	ojson.GetBytesNoCopy(payload, "@this").ForEach(func(key, value ojson.Result) bool {
		if strings.EqualFold(key.String(), "input") {
			name, raw = key.String(), value.Raw
			return false
		}
		return true
	})
	return name, raw
}

func (h *codexFallbackHistory) context(ctx context.Context, raw, original, legacy []byte, turn *responsesWebsocketToolCacheTurn, extends bool) context.Context {
	previous := h.owner
	return coreauth.WithCodexWebsocketHistory(ctx, coreauth.CodexWebsocketHistory{Original: raw, Prepare: func(owner string, enabled bool, current []byte) ([]byte, bool) {
		if extends && (previous != owner || enabled && owner == "") {
			return nil, false
		}
		if turn == nil {
			return current, true
		}
		if !enabled {
			turn.selected.Store(nil)
			return current, true
		}
		key := ""
		if owner != "" && turn.sessionKey != "" {
			key = "codex-owner:" + owner + ":" + turn.sessionKey
		}
		scoped, cache := prepareResponsesWebsocketFallbackTurn(key, original)
		if !bytes.Equal(scoped, legacy) {
			// Interceptors may update other fields. A concurrent edit of the repaired
			// input cannot safely be reconciled with the selected credential's history.
			key, currentInput := codexFallbackInput(current)
			_, legacyInput := codexFallbackInput(legacy)
			_, scopedInput := codexFallbackInput(scoped)
			if key == "" || currentInput != legacyInput || scopedInput == "" {
				return nil, false
			}
			doc := ojson.NewDoc(current)
			if err := doc.SetRaw(key, scopedInput); err != nil {
				return nil, false
			}
			current = doc.Bytes()
		}
		turn.selected.Store(&codexFallbackAttempt{owner, scoped, cache})
		return current, true
	}})
}

func (h *codexFallbackHistory) commit(turn *responsesWebsocketToolCacheTurn, request []byte) []byte {
	var selected *codexFallbackAttempt
	if turn != nil {
		selected = turn.selected.Load()
	}
	next := codexFallbackHistory{}
	if selected != nil {
		next.owner, turn, request = selected.owner, selected.turn, selected.request
		if turn != nil {
			next.session = turn.sessionKey
		}
	}
	if next.session != h.session {
		h.close()
		if next.session != "" {
			retainResponsesWebsocketToolCaches(next.session)
		}
	}
	*h = next
	turn.commit()
	return request
}

package openai

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type websocketHistoryConflictError struct{}

func (*websocketHistoryConflictError) Error() string {
	return "websocket history repair conflicts with modified input; resend full tool history"
}
func (*websocketHistoryConflictError) StatusCode() int       { return http.StatusBadRequest }
func (*websocketHistoryConflictError) IsRequestScoped() bool { return true }

func websocketHistoryInput(payload []byte) (string, ojson.Result, error) {
	var key string
	var input ojson.Result
	count := 0
	ojson.ParseBytes(payload).ForEach(func(name, value ojson.Result) bool {
		if strings.EqualFold(name.String(), "input") {
			count++
			key, input = name.String(), value
		}
		return true
	})
	if count > 1 {
		return "", ojson.Result{}, &websocketHistoryConflictError{}
	}
	return key, input, nil
}

// websocketIdentityHistory retains only the scoped keys used by this connection.
// Its keys include the original client session, never the outbound projection.
type websocketIdentityHistory struct {
	mu     sync.Mutex
	keys   map[string]bool
	closed bool
}

func (h *websocketIdentityHistory) retain(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.retainLocked(key)
}

func (h *websocketIdentityHistory) retainLocked(key string) bool {
	if h.closed {
		return false
	}
	if key == "" {
		return true
	}
	if h.keys == nil {
		h.keys = make(map[string]bool)
	}
	if !h.keys[key] {
		retainResponsesWebsocketToolCaches(key)
		h.keys[key] = true
	}
	return true
}

func (h *websocketIdentityHistory) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for key := range h.keys {
		releaseResponsesWebsocketToolCaches(key)
	}
	h.keys = nil
}

// websocketIdentityHistorySlot stays empty until an enabled executor prepares
// owner-scoped history. Closing the slot also fences a first late activation.
type websocketIdentityHistorySlot struct {
	once    sync.Once
	history *websocketIdentityHistory
}

func (s *websocketIdentityHistorySlot) activate() *websocketIdentityHistory {
	s.once.Do(func() { s.history = &websocketIdentityHistory{} })
	return s.history
}

func (s *websocketIdentityHistorySlot) close() {
	s.once.Do(func() {})
	if s.history != nil {
		s.history.close()
	}
}

// preparation only registers the immutable input provenance. The original turn
// is the stable response handle; off requests never allocate an identity holder.
func (s *websocketIdentityHistorySlot) preparation(session string, original, legacy []byte, legacyTurn *responsesWebsocketToolCacheTurn) (core.WebsocketHistoryPreparation, *responsesWebsocketToolCacheTurn) {
	if strings.TrimSpace(session) == "" || legacyTurn == nil {
		return nil, legacyTurn
	}
	prepare := func(owner string, current []byte, native bool) ([]byte, error) {
		h := s.activate()
		if h == nil {
			return nil, context.Canceled
		}
		// Preparation publishes its turn before close can release the owner's keys.
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.closed {
			return nil, context.Canceled
		}
		_, originalInput, errOriginal := websocketHistoryInput(original)
		_, legacyInput, errLegacy := websocketHistoryInput(legacy)
		currentKey, currentInput, errCurrent := websocketHistoryInput(current)
		if errOriginal != nil || errLegacy != nil || errCurrent != nil {
			return nil, &websocketHistoryConflictError{}
		}
		if originalInput.Raw != legacyInput.Raw && currentInput.Raw != legacyInput.Raw {
			return nil, &websocketHistoryConflictError{}
		}
		base := current
		if originalInput.Raw != legacyInput.Raw {
			doc := ojson.NewDoc(current)
			var errInput error
			if !originalInput.Exists() {
				errInput = doc.Delete(currentKey)
			} else {
				errInput = doc.SetRaw(currentKey, originalInput.Raw)
			}
			if errInput != nil {
				return nil, errInput
			}
			base = doc.Bytes()
		}
		if native {
			// The first selected native turn has no upstream binding yet, but
			// it must not inherit the HTTP fallback's orphan cleanup or cache.
			_, input, errInput := websocketHistoryInput(base)
			if errInput != nil {
				return nil, errInput
			}
			inputRaw := input.Raw
			legacyTurn.redirect.Store(&responsesWebsocketToolCacheTurn{identityInput: &inputRaw, identityHistory: h})
			return base, nil
		}
		key := ""
		if owner != "" {
			key = "codex-owner:" + owner + ":" + session
			h.retainLocked(key)
		}
		payload, turn := prepareResponsesWebsocketFallbackTurn(key, base)
		if turn == nil {
			// A nil owner disables lookup and commit without exposing shared history.
			turn = &responsesWebsocketToolCacheTurn{}
		}
		_, preparedInput, errInput := websocketHistoryInput(payload)
		if errInput != nil {
			return nil, errInput
		}
		input := preparedInput.Raw
		turn.identityInput = &input
		turn.identityHistory = h
		legacyTurn.redirect.Store(turn)
		return payload, nil
	}
	return prepare, legacyTurn
}

// resetIdentityHistory only clears an already activated per-attempt redirect.
func (t *responsesWebsocketToolCacheTurn) resetIdentityHistory() {
	if t != nil && t.redirect.Load() != nil {
		t.redirect.Store(nil)
	}
}

// identityPreparedRequest keeps fallback continuation history aligned with the
// scoped repair, without copying projected outbound fields into internal state.
func (t *responsesWebsocketToolCacheTurn) identityPreparedRequest(payload []byte) ([]byte, error) {
	if t == nil {
		return payload, nil
	}
	if current := t.redirect.Load(); current != nil {
		return current.identityPreparedRequest(payload)
	}
	if t.identityInput == nil {
		return payload, nil
	}
	doc := ojson.NewDoc(payload)
	key, _, errKey := websocketHistoryInput(payload)
	if errKey != nil {
		return nil, errKey
	}
	if key == "" {
		key = "input"
	}
	var errInput error
	if *t.identityInput == "" {
		errInput = doc.Delete(key)
	} else {
		errInput = doc.SetRaw(key, *t.identityInput)
	}
	if errInput != nil {
		return nil, errInput
	}
	return doc.Bytes(), nil
}

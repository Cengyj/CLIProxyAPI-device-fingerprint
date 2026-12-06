package helps

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
)

// projectClientMetadata rewrites existing identity carriers before payload rules.
// A WS frame owns its per-message identifiers: connection headers cannot replace
// them, and frame values never become handshake, cache, or internal history keys.
func (s *CodexIdentitySnapshot) projectClientMetadata(doc *ojson.Doc) error {
	if !doc.Get("client_metadata").IsObject() {
		return nil
	}
	projection := s
	if s.websocket {
		frame := *s
		frame.values = map[string]string{"installation": s.values["installation"]}
		projection = &frame
	}
	s.projectedBody = make(map[string]string)
	for _, field := range []struct{ key, kind string }{
		{"x-codex-installation-id", "installation"}, {"session_id", "session"},
		{"thread_id", "thread"}, {"x-codex-window-id", "window"},
	} {
		path := "client_metadata." + field.key
		original := doc.Get(path)
		if !original.Exists() {
			continue
		}
		value := projection.clientValue(field.kind, original)
		if value == "" {
			continue
		}
		if err := doc.Set(path, value); err != nil {
			return err
		}
		s.projectedBody[field.key] = value
	}
	carrier := doc.Get("client_metadata.x-codex-turn-metadata")
	// Native frames carry turn metadata as a JSON string. Do not introduce a
	// new coercion for malformed/non-string carriers on this existing path.
	if s.websocket && carrier.Type != ojson.String {
		return nil
	}
	raw := carrier.String()
	if strings.TrimSpace(raw) == "" || !ojson.Valid(raw) {
		return nil
	}
	rewritten, projected, err := projection.projectTurn(raw)
	if err != nil {
		return err
	}
	if err = doc.Set("client_metadata.x-codex-turn-metadata", rewritten); err != nil {
		return err
	}
	if projected {
		s.projectedBody["x-codex-turn-metadata"] = rewritten
	}
	return nil
}

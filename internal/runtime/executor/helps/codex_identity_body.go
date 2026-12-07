package helps

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
)

var codexIdentityClientMetadataFields = [...]struct{ key, kind, path string }{
	{"x-codex-installation-id", "installation", "client_metadata.x-codex-installation-id"},
	{"session_id", "session", "client_metadata.session_id"},
	{"thread_id", "thread", "client_metadata.thread_id"},
	{"x-codex-window-id", "window", "client_metadata.x-codex-window-id"},
}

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
	for _, field := range codexIdentityClientMetadataFields {
		original := doc.Get(field.path)
		if !original.Exists() {
			continue
		}
		value := projection.clientValue(field.kind, original)
		if value == "" {
			continue
		}
		if err := doc.Set(field.path, value); err != nil {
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
	rewritten, projected, err := projection.projectTurnValue(raw, ojson.Parse(raw))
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

// projectTurnValue consumes a valid turn from the current preparation stage.
// Normalization returns the first semantic members it made unique, so projection
// does not need to query the Doc again between its ordered writes.
func (s *CodexIdentitySnapshot) projectTurnValue(raw string, root ojson.Result) (string, bool, error) {
	doc := ojson.NewDocString(strings.TrimSpace(raw))
	originals, err := codexIdentityNormalizeTurnDoc(doc, root)
	if err != nil {
		return "", false, err
	}
	projected := false
	for i, field := range codexIdentityTurnFields {
		original := originals[i]
		if !original.Exists() {
			continue
		}
		value := s.clientValue(field.kind, original)
		if value == "" {
			continue
		}
		if errSet := doc.Set(field.key, value); errSet != nil {
			return "", false, errSet
		}
		projected = true
	}
	return doc.String(), projected, nil
}

package helps

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
)

type CodexEndpoint uint8

// CodexChatToolInput adapts legacy Chat declarations for the existing Chat
// translator, including its name shortening and strictness rules. Modern
// fields take precedence and the request used by retries stays untouched.
func CodexChatToolInput(ctx context.Context, original []byte) ([]byte, error) {
	if !fingerprintView(ctx).isolated() {
		return original, nil
	}
	root := util.ParseGJSONBytesNoCopy(original)
	functions, choice := root.Get("functions"), root.Get("function_call")
	mapTools := functions.IsArray() && !root.Get("tools").Exists()
	mapChoice := !root.Get("tool_choice").Exists() && !root.Get("tools").Exists() &&
		(choice.Str == "auto" || choice.Str == "none" || choice.Get("name").Str != "")
	if !mapTools && !mapChoice {
		return original, nil
	}
	doc := ojson.NewDoc(original)
	if mapTools {
		for i, fn := range functions.Array() {
			if err := doc.SetRaw(fmt.Sprintf("tools.%d", i), `{"type":"function"}`); err != nil {
				return nil, err
			}
			if err := doc.SetRaw(fmt.Sprintf("tools.%d.function", i), fn.Raw); err != nil {
				return nil, err
			}
		}
	}
	if mapChoice {
		if choice.IsObject() {
			if err := doc.Set("tool_choice.type", "function"); err != nil {
				return nil, err
			}
			if err := doc.SetRaw("tool_choice.function", choice.Raw); err != nil {
				return nil, err
			}
		} else if err := doc.SetRaw("tool_choice", choice.Raw); err != nil {
			return nil, err
		}
	}
	return doc.Bytes(), nil
}

// CodexAllowsHostedImageDefault preserves the configured default for clients
// without a tool list. An explicit list is a capability boundary, even if empty.
func CodexAllowsHostedImageDefault(ctx context.Context, original []byte) bool {
	if !fingerprintView(ctx).isolated() {
		return true
	}
	root := util.ParseGJSONBytesNoCopy(original)
	// A choice can select a capability but must never widen a declared list.
	if root.Get("tools").Exists() || root.Get("functions").Exists() || root.Get("function_call").Exists() {
		return false
	}
	choice := root.Get("tool_choice")
	if choice.Type != ojson.Null && choice.Str != "auto" && choice.Get("type").Str != "image_generation" {
		return false
	}
	input := root.Get("input")
	if !mayContainCodexInputItem(input, "additional_tools") {
		return true
	}
	declared := false
	input.ForEach(func(_, item ojson.Result) bool {
		declared = item.Get("type").Str == "additional_tools" && item.Get("tools").Exists()
		return !declared
	})
	return !declared
}

// A literal tag or an escaped spelling is only a candidate. Only the type
// of a top-level array item can select an endpoint behavior.
func mayContainCodexInputItem(input ojson.Result, tag string) bool {
	return input.IsArray() && (strings.Contains(input.Raw, tag) || strings.Contains(input.Raw, `\u`))
}

func isCodexTriggerItem(item ojson.Result) bool {
	return item.IsObject() && item.Get("type").Str == "compaction_trigger"
}

// Stop as soon as any item follows a trigger. The same scan distinguishes
// a well-placed trigger from its absence for final beta negotiation.
func codexTriggerState(input ojson.Result) (present, misplaced bool) {
	if !mayContainCodexInputItem(input, "compaction_trigger") {
		return false, false
	}
	input.ForEach(func(_, item ojson.Result) bool {
		if present {
			misplaced = true
			return false
		}
		present = isCodexTriggerItem(item)
		return true
	})
	return present, misplaced
}

const (
	CodexRestricted CodexEndpoint = iota
	CodexResponses
	CodexCompact
	CodexWebsocket
)

func CodexHTTPDestination(path string, siwc bool) CodexEndpoint {
	switch {
	case siwc:
		return CodexRestricted
	case strings.HasSuffix(path, "/responses/compact"):
		return CodexCompact
	case strings.HasSuffix(path, "/responses"):
		return CodexResponses
	default:
		return CodexRestricted
	}
}

func CodexWebsocketDestination(siwc bool) CodexEndpoint {
	if siwc {
		return CodexRestricted
	}
	return CodexWebsocket
}

// PrepareCodexEndpointBody runs on the translated document before payload rules.
// A compact request carries conversation history, but has no generation cache.
func PrepareCodexEndpointBody(ctx context.Context, doc *ojson.Doc, endpoint CodexEndpoint) error {
	if doc == nil || !fingerprintView(ctx).isolated() {
		return nil
	}
	switch endpoint {
	case CodexCompact:
		for _, key := range []string{"conversation_id", "conversation-id", "prompt_cache_key", "prompt_cache_options", "prompt_cache_retention", "store", "stream", "client_metadata", "session_id", "session-id", "thread_id", "thread-id"} {
			if doc.Get(key).Exists() {
				if err := doc.Delete(key); err != nil {
					return fmt.Errorf("codex compact: remove %s: %w", key, err)
				}
			}
		}
	case CodexResponses, CodexWebsocket:
		input := doc.Get("input")
		if _, misplaced := codexTriggerState(input); !misplaced {
			return nil
		}
		// Only rewrite malformed histories. Retain item JSON verbatim,
		// including precise numbers and the final trigger's extensions.
		var history strings.Builder
		history.Grow(len(input.Raw))
		history.WriteByte('[')
		var last string
		input.ForEach(func(_, item ojson.Result) bool {
			if isCodexTriggerItem(item) {
				last = item.Raw
			} else {
				history.WriteString(item.Raw)
				history.WriteByte(',')
			}
			return true
		})
		history.WriteString(last)
		history.WriteByte(']')
		return doc.SetRaw("input", history.String())
	}
	return nil
}

func applyCodexBetaFeatures(headers, source http.Header, endpoint CodexEndpoint, doc *ojson.Doc) {
	const name = "X-Codex-Beta-Features"
	const v2 = "remote_compaction_v2"
	var tokens []string
	collect := func(h http.Header) {
		for values := range fingerprintHeaderValues(h, name) {
			for _, value := range values {
				for part := range strings.SplitSeq(value, ",") {
					token := strings.TrimSpace(part)
					if token != "" && !slices.Contains(tokens, token) {
						tokens = append(tokens, token)
					}
				}
			}
		}
	}
	collect(source)
	if len(tokens) == 0 {
		collect(headers)
	}
	if len(tokens) == 0 {
		tokens = append(tokens, v2)
	} else if endpoint != CodexCompact && doc != nil && !slices.Contains(tokens, v2) {
		if present, _ := codexTriggerState(doc.Get("input")); present {
			tokens = append(tokens, v2)
		}
	}
	setFingerprintHeader(headers, name, strings.Join(tokens, ","))
}

func projectCompactHeaders(ctx context.Context, s *CodexFingerprintSnapshot, headers, client http.Header) {
	// Read only pre-projection sources. The compact association can be shared
	// with the parent cache without exporting a second thread identity.
	raw := s.Source.Session
	if raw == "" {
		raw = firstFingerprintHeader(client, "conversation_id")
	}
	if raw == "" {
		raw, _ = ctx.Value(codexFingerprintCorrelationKey{}).(string)
	}
	for key := range headers {
		switch strings.ToLower(key) {
		case "conversation_id", "conversation-id", "session-id", "session_id", "thread-id", "thread_id", "x-codex-window-id", "x-codex-installation-id", "x-client-request-id", "x-codex-turn-metadata":
			delete(headers, key)
		}
	}
	if raw != "" {
		setFingerprintHeader(headers, "session_id", s.association(raw))
	} else if s.Session != "" {
		setFingerprintHeader(headers, "session_id", s.Session)
	}
}

package openai

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// A selected prewarm owns only unsent caller data. It neither commits tool
// caches nor claims that a new upstream websocket was established.
type responsesWebsocketSelectedPrewarm struct {
	mu      sync.Mutex
	request []byte
	id      string
	binding string
}

func normalizeResponsesWebsocketSelectedPrewarmIncremental(raw, warmup []byte) ([]byte, []byte, *interfaces.ErrorMessage) {
	doc := ojson.NewDoc(raw)
	if !doc.Get("input").IsArray() {
		return nil, warmup, &interfaces.ErrorMessage{StatusCode: http.StatusBadRequest, Error: fmt.Errorf("websocket request requires array field: input")}
	}
	inheritSelectedPrewarmSettings(doc, warmup)
	_ = doc.Set("stream", true)
	prepared := doc.Bytes()
	return prepared, prepared, nil
}

type selectedPrewarmValidationError struct {
	message *interfaces.ErrorMessage
}

func (e *selectedPrewarmValidationError) Error() string       { return e.message.Error.Error() }
func (e *selectedPrewarmValidationError) StatusCode() int     { return e.message.StatusCode }
func (*selectedPrewarmValidationError) IsRequestScoped() bool { return true }

func (p *responsesWebsocketSelectedPrewarm) prepare(raw []byte, binding string) (*core.StreamResult, error) {
	doc := ojson.NewDoc(raw)
	_ = doc.Delete("generate")
	request := doc.Bytes()
	events, err := syntheticResponsesWebsocketPrewarmPayloads(request)
	if err != nil {
		return nil, err
	}
	out := make(chan core.StreamChunk, len(events))
	for _, event := range events {
		out <- core.StreamChunk{Payload: append(append([]byte("data: "), event...), '\n', '\n')}
	}
	close(out)
	p.mu.Lock()
	p.request = bytes.Clone(request)
	p.id = strings.Clone(ojson.GetBytesNoCopy(events[0], "response.id").String())
	p.binding = binding
	p.mu.Unlock()
	return &core.StreamResult{Chunks: out}, nil
}

func (p *responsesWebsocketSelectedPrewarm) reset() {
	p.mu.Lock()
	p.request, p.id, p.binding = nil, "", ""
	p.mu.Unlock()
}

func (p *responsesWebsocketSelectedPrewarm) snapshot() ([]byte, string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.request, p.id, p.binding
}

// Without an incremental parent, the reference materializes only the retained
// prewarm input and the current input. It does not deduplicate caller items.
func normalizeResponsesWebsocketSelectedPrewarmFollowup(raw, warmup []byte) ([]byte, []byte, *interfaces.ErrorMessage) {
	doc := ojson.NewDoc(raw)
	if kind := strings.TrimSpace(doc.Get("type").String()); kind != wsRequestTypeCreate && kind != wsRequestTypeAppend {
		return nil, warmup, &interfaces.ErrorMessage{StatusCode: http.StatusBadRequest, Error: fmt.Errorf("unsupported websocket request type: %s", kind)}
	}
	if err := codexrequest.MergePrewarmInputDoc(doc, ojson.GetBytesNoCopy(warmup, "input").Raw); err != nil {
		return nil, warmup, &interfaces.ErrorMessage{StatusCode: http.StatusBadRequest, Error: err}
	}
	inheritSelectedPrewarmSettings(doc, warmup)
	_ = doc.Delete("type")
	_ = doc.Delete("previous_response_id")
	_ = doc.Set("stream", true)
	prepared := doc.Bytes()
	return prepared, prepared, nil
}

func inheritSelectedPrewarmSettings(doc *ojson.Doc, warmup []byte) {
	if !doc.Get("model").Exists() {
		if name := strings.TrimSpace(ojson.GetBytesNoCopy(warmup, "model").String()); name != "" {
			_ = doc.Set("model", name)
		}
	}
	if !doc.Get("instructions").Exists() {
		if inherited := ojson.GetBytesNoCopy(warmup, "instructions"); inherited.Exists() {
			_ = doc.SetRaw("instructions", inherited.Raw)
		}
	}
}

package codexrequest

import (
	"fmt"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
)

// MergePrewarmInputDoc appends an unsent warm-up and the current input without
// deduplicating item IDs or claiming ownership of any upstream response.
func MergePrewarmInputDoc(doc *ojson.Doc, previousInput string) error {
	if doc == nil || !doc.Get("input").IsArray() {
		return fmt.Errorf("websocket request requires array field: input")
	}
	previousInput = strings.TrimSpace(previousInput)
	previous := ojson.Parse(previousInput)
	if previousInput != "" && previousInput != "null" && !previous.IsArray() {
		return fmt.Errorf("invalid previous response output: input must be an array or null")
	}
	previousItems, nextItems := previous.Array(), doc.Get("input").Array()
	items := make([]string, 0, len(previousItems)+len(nextItems))
	for _, item := range previousItems {
		items = append(items, item.Raw)
	}
	for _, item := range nextItems {
		items = append(items, item.Raw)
	}
	return doc.SetRaw("input", "["+strings.Join(items, ",")+"]")
}

// BuildResponsesPrewarmEvents acknowledges unsent input without an upstream response.
func BuildResponsesPrewarmEvents(requestJSON []byte) ([][]byte, error) {
	responseID := "resp_prewarm_" + uuid.NewString()
	createdAt := time.Now().Unix()
	modelName := strings.TrimSpace(ojson.GetBytesNoCopy(requestJSON, "model").String())

	createdDoc := ojson.NewDoc([]byte(`{"type":"response.created","sequence_number":0,"response":{"id":"","object":"response","created_at":0,"status":"in_progress","background":false,"error":null,"output":[]}}`))
	if errSet := createdDoc.Set("response.id", responseID); errSet != nil {
		return nil, errSet
	}
	if errSet := createdDoc.Set("response.created_at", createdAt); errSet != nil {
		return nil, errSet
	}
	if modelName != "" {
		if errSet := createdDoc.Set("response.model", modelName); errSet != nil {
			return nil, errSet
		}
	}

	completedDoc := ojson.NewDoc([]byte(`{"type":"response.completed","sequence_number":1,"response":{"id":"","object":"response","created_at":0,"status":"completed","background":false,"error":null,"output":[],"usage":{"input_tokens":0,"input_tokens_details":{"cached_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":0}}}`))
	if errSet := completedDoc.Set("response.id", responseID); errSet != nil {
		return nil, errSet
	}
	if errSet := completedDoc.Set("response.created_at", createdAt); errSet != nil {
		return nil, errSet
	}
	if modelName != "" {
		if errSet := completedDoc.Set("response.model", modelName); errSet != nil {
			return nil, errSet
		}
	}

	return [][]byte{createdDoc.Bytes(), completedDoc.Bytes()}, nil
}

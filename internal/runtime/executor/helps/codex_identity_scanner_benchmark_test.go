package helps

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

// BenchmarkCodexIdentityJSONScan measures the read-only duplicate-key guard.
// Fixtures stay immutable, so every iteration scans the same complete document.
// Identity derivation, projection, payload rules, and logging are not included.
func BenchmarkCodexIdentityJSONScan(b *testing.B) {
	for _, tc := range codexIdentityScannerFixtures(b) {
		b.Run(tc.name, func(b *testing.B) {
			if !ojson.ValidBytes(tc.raw) {
				b.Fatal("invalid benchmark JSON fixture")
			}
			if err := codexIdentityCheckJSONKeys(tc.raw); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.raw)))
			b.ResetTimer()
			for b.Loop() {
				if err := codexIdentityCheckJSONKeys(tc.raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func codexIdentityScannerFixtures(b *testing.B) []struct {
	name string
	raw  []byte
} {
	b.Helper()
	small := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":[{"type":"input_text","text":"Explain a mutex."}]}],"client_metadata":{"session_id":"client-session"}}`)
	text := strings.Repeat("A representative message containing ordinary user text. ", 8)
	history := make([]any, 0, 64)
	for i := 0; i < 64; i++ {
		role := "user"
		if i%2 != 0 {
			role = "assistant"
		}
		history = append(history, map[string]any{
			"role":    role,
			"content": []any{map[string]any{"type": "input_text", "text": text}},
		})
	}
	historyDoc := ojson.NewDoc(small)
	if err := historyDoc.Set("input", history); err != nil {
		b.Fatal(err)
	}
	tools := make([]any, 0, 32)
	for i := 0; i < 32; i++ {
		tools = append(tools, map[string]any{
			"type": "function", "name": fmt.Sprintf("tool_%02d", i), "description": text,
			"parameters": map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Source path"},
					"options": map[string]any{
						"type": "object", "properties": map[string]any{
							"recursive": map[string]any{"type": "boolean"},
						},
					},
				},
				"required": []string{"path"},
			},
		})
	}
	toolsDoc := ojson.NewDoc(small)
	if err := toolsDoc.Set("tools", tools); err != nil {
		b.Fatal(err)
	}
	var nested any = map[string]any{"leaf": text}
	for i := 0; i < 32; i++ {
		nested = map[string]any{"nested": nested}
	}
	nestedDoc := ojson.NewDoc(small)
	if err := nestedDoc.Set("extension", nested); err != nil {
		b.Fatal(err)
	}
	return []struct {
		name string
		raw  []byte
	}{
		{"Small", small},
		{"History64", historyDoc.Bytes()},
		{"Tools32", toolsDoc.Bytes()},
		{"Nested32", nestedDoc.Bytes()},
	}
}

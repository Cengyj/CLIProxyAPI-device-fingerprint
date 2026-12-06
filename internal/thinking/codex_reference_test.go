package thinking_test

import (
	_ "embed"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/codex"
)

//go:embed testdata/codex_reference_vectors.json
var codexReferenceThinkingVectors []byte

func TestCodexReferenceThinkingIndependentVectors(t *testing.T) {
	// Captured from the separately compiled reference project, not generated
	// with the production implementation under test. The evidence binding is
	// documented in thinking-reference-recheck/reference-vector-binding.json.
	var vectors []struct{ ID, Model, From, Input, Output, Error string }
	if err := json.Unmarshal(codexReferenceThinkingVectors, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 3726 {
		t.Fatalf("incomplete independent vectors: %d", len(vectors))
	}
	models := map[string]*registry.ModelInfo{
		"reference-levels":       {ID: "reference-levels", Type: "codex", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "max"}}},
		"reference-zero":         {ID: "reference-zero", Type: "codex", Thinking: &registry.ThinkingSupport{Levels: []string{"high", "low"}, ZeroAllowed: true}},
		"reference-none":         {ID: "reference-none", Type: "codex", Thinking: &registry.ThinkingSupport{Levels: []string{"none", "low", "high"}, ZeroAllowed: true}},
		"reference-dynamic":      {ID: "reference-dynamic", Type: "codex", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "high"}, DynamicAllowed: true}},
		"reference-none-support": {ID: "reference-none-support", Type: "codex"},
		"reference-user":         {ID: "reference-user", Type: "codex", UserDefined: true},
		"reference-budget":       {ID: "reference-budget", Type: "codex", Thinking: &registry.ThinkingSupport{Min: 512, Max: 32768}},
		"reference-hybrid":       {ID: "reference-hybrid", Type: "codex", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "high"}, Min: 512, Max: 32768}},
	}
	for _, vector := range vectors {
		t.Run(vector.ID, func(t *testing.T) {
			info, resolved := models[thinking.ParseSuffix(vector.Model).ModelName]
			before, errMarshal := json.Marshal(info)
			if errMarshal != nil {
				t.Fatal(errMarshal)
			}
			doc := ojson.NewDocString(vector.Input)
			err := thinking.ApplyCodexReferenceThinkingDoc(doc, vector.Model, vector.From, info, resolved)
			message := ""
			if err != nil {
				message = err.Error()
			}
			if message != vector.Error {
				t.Fatalf("error = %q, reference = %q; body=%s", message, vector.Error, doc.String())
			}
			var got, want any
			if err := json.Unmarshal(doc.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(vector.Output), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("body = %s, reference = %s", doc.String(), vector.Output)
			}
			// The unchanged nested payload also retains its original raw bytes.
			for _, path := range []string{"input", "custom"} {
				if doc.Get(path).Raw != ojson.Get(vector.Input, path).Raw {
					t.Fatalf("non-target payload changed: %s", path)
				}
			}
			after, errMarshal := json.Marshal(info)
			if errMarshal != nil || string(before) != string(after) {
				t.Fatal("shared model capabilities changed")
			}
		})
	}
}

package helps

import (
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

var bodyStageBytesSink []byte
var bodyStageModelSink string

// This microbenchmark isolates the production body projector. It does not
// replace the real executor preparation benchmark or measure end-to-end work.
func BenchmarkCodexBodyProjectionStage(b *testing.B) {
	cases := []struct {
		name, metadata string
	}{
		{"Empty", `{}`},
		{"One", `{"session_id":"current-body"}`},
		{"Four", `{"x-codex-installation-id":"client","session_id":"current-body","thread_id":"a","x-codex-window-id":"a:7"}`},
		{"Turn", `{"session_id":"current-body","x-codex-turn-metadata":"{\"installation_id\":null,\"session_id\":\"current-turn\",\"thread_id\":\"a\",\"turn_id\":\"keep\",\"turn_started_at_unix_ms\":9007199254740993}"}`},
		{"DuplicateTurn", `{"x-codex-turn-metadata":"{\"session_id\":\"a\",\"session_id\":\"later\",\"turn_id\":\"first\",\"turn_id\":\"later\"}"}`},
		{"LargeOpaque", `{"opaque":"` + strings.Repeat("extension ", 2048) + `","session_id":"current-body","x-codex-turn-metadata":"{\"session_id\":\"current-turn\",\"extension\":{\"x\":1e1000,\"x\":9007199254740993}}"}`},
	}
	for _, test := range cases {
		for _, state := range []string{"fresh", "pending", "tree"} {
			for _, websocket := range []bool{false, true} {
				for _, finalRead := range []bool{false, true} {
					name := test.name + "/" + state + "/HTTP/serialize"
					if websocket {
						name = test.name + "/" + state + "/WS/serialize"
					}
					if finalRead {
						name += "_then_model_read"
					}
					b.Run(name, func(b *testing.B) {
						raw := []byte(`{"model":"gpt-5.6-sol","input":"hello","client_metadata":` + test.metadata + `}`)
						b.ReportAllocs()
						for b.Loop() {
							doc := ojson.NewDoc(raw)
							if state != "fresh" {
								if err := doc.Set("built_in_preparation", "current-stage"); err != nil {
									b.Fatal(err)
								}
							}
							if state == "tree" {
								if err := doc.Set("client_metadata.stage", "already-edited"); err != nil {
									b.Fatal(err)
								}
							}
							snapshot := &CodexIdentitySnapshot{
								values:         map[string]string{"installation": "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
								referenceScope: "account:authsub_2e559ab984021015:authsub_2e559ab984021015",
								websocket:      websocket,
							}
							if err := snapshot.projectClientMetadata(doc); err != nil {
								b.Fatal(err)
							}
							bodyStageBytesSink = doc.Bytes()
							if finalRead {
								bodyStageModelSink = doc.Get("model").String()
							}
						}
					})
				}
			}
		}
	}
}

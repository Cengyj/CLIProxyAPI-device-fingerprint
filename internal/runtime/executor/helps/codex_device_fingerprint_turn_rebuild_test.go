package helps

import (
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexDeviceFingerprintTurnMetadataRebuild(t *testing.T) {
	for _, route := range []string{"oauth", "siwc", "control"} {
		for _, tc := range []struct{ name, turn string }{
			{"empty", `""`},
			{"invalid", `"not-json"`},
			{"encoded-null", `"null"`},
			{"encoded-array", `"[1]"`},
			{"encoded-string", `"\"plain\""`},
			{"encoded-number", `"42"`},
			{"direct-null", `null`},
			{"direct-array", `[1]`},
			{"direct-object", `{"unrelated":true}`},
			{"direct-number", `3`},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				p := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID, SIWC: route == "siwc"}
				doc := ojson.NewDocString(`{"client_metadata":{"x-codex-turn-metadata":` + tc.turn + `,"keep":900719925474099312345}}`)
				if err := p.ApplyDoc(doc, route == "control"); err != nil {
					t.Fatal(err)
				}
				meta := doc.Get("client_metadata")
				turn := meta.Get(codexDeviceTurnMetadata)
				if route == "oauth" && ojson.Parse(tc.turn).Type == ojson.String {
					if turn.Type != ojson.String || turn.Str != `{"installation_id":"`+p.ID+`"}` {
						t.Fatalf("malformed string was not rebuilt as minimal turn metadata: %s", turn.Raw)
					}
				} else if turn.Exists() {
					t.Fatalf("malformed turn was retained: %s", turn.Raw)
				}
				if meta.Get("keep").Raw != "900719925474099312345" {
					t.Fatal("unrelated field changed")
				}
			})
		}
	}
}

package executor

import (
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func codexIdentityAssertClientTurn(t *testing.T, body []byte) string {
	t.Helper()
	turn := ojson.Parse(ojson.GetBytes(body, "client_metadata.x-codex-turn-metadata").String())
	if turn.Get("turn_id").String() != "client-turn" || turn.Get("turn_started_at_unix_ms").Raw != "1796160000123" {
		t.Fatalf("client turn/time changed by legacy strong-mode behavior: %s", turn.Raw)
	}
	return turn.Get("turn_id").String()
}

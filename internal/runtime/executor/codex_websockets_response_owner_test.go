package executor

import "testing"

func TestCodexSequentialResponseOwnership(t *testing.T) {
	tests := []struct {
		name, id, payload string
		prior, incomplete bool
		want              codexResponseDisposition
	}{
		{"known-old-before-created", "", `{"type":"response.completed","response":{"id":"A"}}`, true, false, codexPriorResponse},
		{"current-created", "", `{"type":"response.created","response":{"id":"B"}}`, false, false, codexCurrentResponse},
		{"no-created-current-terminal", "", `{"type":"response.completed","response":{"id":"B"}}`, false, false, codexCurrentResponse},
		{"known-current-item", "B", `{"type":"response.output_item.done","response_id":"B"}`, false, true, codexCurrentResponse},
		{"old-item-after-created", "B", `{"type":"response.output_item.done","response_id":"A"}`, false, true, codexPriorResponse},
		{"expired-failure-before-created", "", `{"type":"error","response_id":"A"}`, false, true, codexUnknownResponse},
		{"expired-terminal-before-created", "", `{"type":"response.completed","response":{"id":"A"}}`, false, true, codexUnknownResponse},
		{"idless-failure-incomplete-history", "B", `{"type":"response.failed","response":{}}`, false, true, codexUnknownResponse},
		{"idless-failure-complete-history", "B", `{"type":"response.failed","response":{}}`, false, false, codexCurrentResponse},
		{"idless-delta", "B", `{"type":"response.output_text.delta","delta":"ok"}`, false, true, codexCurrentResponse},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := newCodexWebsocketReadBudget()
			ev := codexWebsocketRead{payload: []byte(tc.payload), outcome: b.observation(tc.prior, tc.incomplete)}
			owner := codexWebsocketResponseOwner{enabled: true, id: tc.id}
			if got := owner.observe(ev); got != tc.want {
				t.Fatalf("disposition=%d want=%d", got, tc.want)
			}
			off := codexWebsocketResponseOwner{}
			if off.observe(ev) != codexCurrentResponse {
				t.Fatal("off contract changed")
			}
		})
	}
}

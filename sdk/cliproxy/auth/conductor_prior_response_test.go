package auth

import (
	"context"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"strings"
	"testing"
)

func TestPriorResponseStreamPreservesCurrentAccounting(t *testing.T) {
	oldCompleted := []byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"A\",\"model\":\"upstream\",\"status\":\"completed\"}}\n\n")
	oldIncomplete := []byte("data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"A\",\"status\":\"incomplete\"}}\n\n")
	currentCompleted := []byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"B\",\"model\":\"upstream\",\"status\":\"completed\"}}\n\n")
	currentDelta := []byte("data: {\"type\":\"response.output_text.delta\",\"response_id\":\"B\",\"delta\":\"hi\"}\n\n")
	for _, tc := range []struct {
		name           string
		prior, current []byte
		wantCompleted  bool
	}{{"old_completion_not_current", oldCompleted, currentDelta, false}, {"old_incomplete_not_current", oldIncomplete, currentCompleted, true}} {
		t.Run(tc.name, func(t *testing.T) {
			hook := &resultCaptureHook{}
			m := NewManager(nil, nil, hook)
			a, err := m.Register(context.Background(), &Auth{ID: tc.name, Provider: "audit", Status: StatusActive})
			if err != nil {
				t.Fatal(err)
			}
			source := make(chan cliproxyexecutor.StreamChunk, 3)
			source <- cliproxyexecutor.StreamChunk{PriorResponse: true, Incomplete: true}
			source <- cliproxyexecutor.StreamChunk{PriorResponse: true, Incomplete: true, Payload: tc.prior}
			source <- cliproxyexecutor.StreamChunk{Payload: tc.current}
			close(source)
			stream := m.wrapStreamResult(context.Background(), a, "audit", "model", "model", nil, nil, source, OAuthModelAliasResult{ForceMapping: true, OriginalAlias: "public-alias"}, false, cliproxyexecutor.Options{}, 0)
			var out []cliproxyexecutor.StreamChunk
			for chunk := range stream.Chunks {
				out = append(out, chunk)
			}
			if len(out) != 2 || !out[0].PriorResponse || string(out[0].Payload) != string(tc.prior) {
				t.Fatalf("prior was changed or nil emitted: %+v", out)
			}
			if out[1].PriorResponse {
				t.Fatal("current marked prior")
			}
			if tc.wantCompleted && !strings.Contains(string(out[1].Payload), "public-alias") {
				t.Fatalf("current rewriter bypassed: %s", out[1].Payload)
			}
			results := hook.Results()
			if len(results) != 1 || !results[0].Success || results[0].CompletedResponse != tc.wantCompleted {
				t.Fatalf("prior changed current accounting: %+v", results)
			}
		})
	}
}

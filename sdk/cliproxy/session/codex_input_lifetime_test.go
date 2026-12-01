package session

import (
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexTurnReleaseInputPreservesFrozenEvidence(t *testing.T) {
	body := []byte(`{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}}`)
	source := NewCodexTurnSource(executor.Request{Payload: body}, executor.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"root"}}})
	frozen := source.Resolve(func(got []byte, _ http.Header, _ translator.Format, _, _ string) CodexLogicalTurn {
		if string(got) != string(body) {
			t.Fatal("input disappeared before acceptance")
		}
		return CodexLogicalTurn{CallScoped: true}
	})
	turn := source.ResponsesTurn()
	source.ReleaseInput()
	source.ReleaseInput()
	if source.body != nil || source.headers != nil {
		t.Fatal("raw evidence retained")
	}
	if got := source.Resolve(func([]byte, http.Header, translator.Format, string, string) CodexLogicalTurn {
		t.Fatal("resolved turn recomputed after acceptance")
		return CodexLogicalTurn{}
	}); got != frozen {
		t.Fatal("frozen turn changed")
	}
	if got := source.ResponsesTurn(); got != turn || got.SessionCacheKey != "root" {
		t.Fatal("frozen cache/turn changed")
	}
}

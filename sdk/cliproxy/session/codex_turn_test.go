package session

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func FuzzCodexResponsesOriginalCacheEvidence(f *testing.F) {
	for _, seed := range []string{
		`{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}}`,
		`{"prompt_cache_key":"root","prompt\u005fcache_key":"root","client_metadata":{"session_id":"root"}}`,
		`{"prompt_cache_key":" root ","client_metadata":{"session_id":"root","n":9007199254740993}}`,
		`{"prompt_cache_key":null,"client_metadata":[]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 1<<20 {
			t.Skip()
		}
		// Independent token decoding preserves duplicate and escaped keys. Raw
		// carriers must be valid UTF-8 before decoding: encoding/json otherwise
		// silently replaces invalid bytes, which cannot prove original identity.
		members := func(raw []byte) map[string][]json.RawMessage {
			if !json.Valid(raw) {
				return nil
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			first, err := decoder.Token()
			if err != nil || first != json.Delim('{') {
				return nil
			}
			out := make(map[string][]json.RawMessage)
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					t.Fatal(err)
				}
				var value json.RawMessage
				if err := decoder.Decode(&value); err != nil {
					t.Fatal(err)
				}
				out[key.(string)] = append(out[key.(string)], value)
			}
			return out
		}
		var want codexResponsesCacheEvidence
		root := members(body)
		if values := root["prompt_cache_key"]; len(values) == 1 {
			var key string
			if utf8.Valid(values[0]) && json.Unmarshal(values[0], &key) == nil && strings.TrimSpace(key) != "" {
				want.normalizedKey = strings.TrimSpace(key)
				if metadata := root["client_metadata"]; len(metadata) == 1 {
					if sessions := members(metadata[0])["session_id"]; len(sessions) == 1 {
						var session string
						if utf8.Valid(sessions[0]) && json.Unmarshal(sessions[0], &session) == nil && key == session {
							want.sessionCacheKey = key
						}
					}
				}
			}
		}
		if got := originalCodexCacheEvidence(body); got != want {
			t.Fatalf("evidence = %q/%q, want %q/%q", got.normalizedKey, got.sessionCacheKey, want.normalizedKey, want.sessionCacheKey)
		}
	})
}

func TestCodexResponsesOriginalCacheEvidence(t *testing.T) {
	for _, tc := range []struct{ name, body, headerKey, sessionKey string }{
		{"exact", `{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}}`, "root", "root"},
		{"non UTF8 cache", "{\"prompt_cache_key\":\"\xff\"}", "", ""},
		{"non UTF8 session is not replacement rune", "{\"prompt_cache_key\":\"�\",\"client_metadata\":{\"session_id\":\"\xff\"}}", "�", ""},
		{"unicode escaped values", `{"prompt_cache_key":"\ud83d\ude00","client_metadata":{"session_id":"😀"}}`, "😀", "😀"},
		{"surrogate recovery preserves next escape", `{"prompt_cache_key":"\ud800\u0041","client_metadata":{"session_id":"�A"}}`, "�A", "�A"},
		{"escaped names", `{"prompt\u005fcache_key":"root","client\u005fmetadata":{"session\u005fid":"root"}}`, "root", "root"},
		{"same whitespace", `{"prompt_cache_key":" root ","client_metadata":{"session_id":" root "}}`, "root", " root "},
		{"different whitespace", `{"prompt_cache_key":" root ","client_metadata":{"session_id":"root"}}`, "root", ""},
		{"custom", `{"prompt_cache_key":"custom","client_metadata":{"session_id":"root"}}`, "custom", ""},
		{"duplicate cache", `{"prompt_cache_key":"root","prompt\u005fcache_key":"root","client_metadata":{"session_id":"root"}}`, "", ""},
		{"duplicate metadata", `{"prompt_cache_key":"root","client_metadata":{"session_id":"root"},"client\u005fmetadata":{"session_id":"root"}}`, "root", ""},
		{"duplicate session", `{"prompt_cache_key":"root","client_metadata":{"session_id":"root","session\u005fid":"root"}}`, "root", ""},
		{"array", `[{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}}]`, "", ""},
		{"numeric cache", `{"prompt_cache_key":9007199254740993,"client_metadata":{"session_id":"9007199254740993"}}`, "", ""},
		{"numeric session", `{"prompt_cache_key":"9007199254740993","client_metadata":{"session_id":9007199254740993}}`, "9007199254740993", ""},
		{"blank", `{"prompt_cache_key":"  ","client_metadata":{"session_id":"  "}}`, "", ""},
		{"trailing garbage", `{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}} false`, "", ""},
		{"nested lookalike", `{"input":{"prompt_cache_key":"root"},"client_metadata":{"session_id":"root"}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A plugin's replacement payload cannot become original evidence.
			source := NewCodexTurnSource(executor.Request{Payload: []byte(`{"prompt_cache_key":"plugin","client_metadata":{"session_id":"plugin"}}`)}, executor.Options{SourceFormat: translator.FormatOpenAIResponse, OriginalRequest: []byte(tc.body)})
			key, _, native := source.ResponsesCacheSource()
			if !native || key != tc.headerKey || source.ResponsesTurn().SessionCacheKey != tc.sessionKey {
				t.Fatalf("cache evidence = %q/%q, native=%t; want %q/%q", key, source.ResponsesTurn().SessionCacheKey, native, tc.headerKey, tc.sessionKey)
			}
		})
	}
}

func TestCodexLogicalCallSnapshotConcurrent(t *testing.T) {
	source := NewCodexTurnSource(executor.Request{Payload: []byte(`{"prompt_cache_key":"root","client_metadata":{"session_id":"root"}}`)}, executor.Options{SourceFormat: translator.FormatOpenAIResponse})
	var preparations atomic.Int32
	var wg sync.WaitGroup
	turns := make(chan CodexResponsesTurn, 16)
	for range 16 {
		wg.Go(func() {
			got := source.Resolve(func([]byte, http.Header, translator.Format, string, string) CodexLogicalTurn {
				preparations.Add(1)
				return CodexLogicalTurn{Root: CodexSessionRoot{1}, TurnID: "original"}
			})
			if got.TurnID != "original" || got.Root != (CodexSessionRoot{1}) {
				t.Error("logical source changed between attempts")
			}
			turns <- source.ResponsesTurn()
		})
	}
	wg.Wait()
	close(turns)
	first := <-turns
	for turn := range turns {
		if turn != first {
			t.Fatal("attempts did not share one outbound turn/time/cache snapshot")
		}
	}
	if preparations.Load() != 1 || first.ID == "" || first.StartedMS == 0 || first.SessionCacheKey != "root" {
		t.Fatalf("invalid snapshot: preparations=%d, turn=%+v", preparations.Load(), first)
	}
}

func BenchmarkCodexResponsesOriginalCacheEvidence(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"small", 64}, {"large", 128 << 10}} {
		for _, position := range []string{"first", "last", "absent"} {
			b.Run(size.name+"/"+position, func(b *testing.B) {
				input := `"input":"` + strings.Repeat("a", size.bytes) + `"`
				fields := `"prompt_cache_key":"root","client_metadata":{"session_id":"root"}`
				body := []byte("{" + fields + "," + input + "}")
				if position == "last" {
					body = []byte("{" + input + "," + fields + "}")
				}
				if position == "absent" {
					body = []byte("{" + input + "}")
				}
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				b.ResetTimer()
				for b.Loop() {
					originalCodexCacheEvidence(body)
				}
			})
		}
	}
}

func BenchmarkCodexResponsesEscapedCacheEvidence(b *testing.B) {
	for _, escaped := range []bool{false, true} {
		name, key := "plain", `root`
		if escaped {
			name, key = "escaped", `r\u006fot`
		}
		b.Run(name, func(b *testing.B) {
			body := []byte(`{"prompt_cache_key":"` + key + `","client_metadata":{"session_id":"` + key + `"}}`)
			b.ReportAllocs()
			for b.Loop() {
				originalCodexCacheEvidence(body)
			}
		})
	}
}

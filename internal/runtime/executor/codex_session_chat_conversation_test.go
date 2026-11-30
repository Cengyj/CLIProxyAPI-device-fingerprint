package executor

import (
	"bytes"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexSessionChatConversationWithCache(t *testing.T) {
	opts := core.Options{SourceFormat: translator.FormatOpenAI, Metadata: map[string]any{core.CallerScopeMetadataKey: "authenticated-chat-caller"}}
	root := func(body string) helps.CodexSessionRoot {
		raw := []byte(body)
		before := bytes.Clone(raw)
		turn := codexFrameLogicalTurn(t.Context(), core.Request{Payload: raw}, opts)
		if !bytes.Equal(raw, before) {
			t.Fatal("root extraction changed original request")
		}
		return turn.Root
	}
	parent := root(`{"conversation":{"id":"root"}}`)
	for _, body := range []string{
		`{"conversation":{"id":"root"},"prompt_cache_key":"cache"}`,
		`{"conversation":"root","promptCacheKey":"other-cache"}`,
		`{"conversation":"child","parent_conversation_id":"root","prompt_cache_key":"cache"}`,
		`{"request":{"conversation":"root","prompt_cache_key":"nested-cache"}}`,
		`{"conversation":"root","prompt_cache_key":"one","prompt_cache_key":"two"}`,
		`{"conversation":"root","prompt_cache_key":"one","prompt_cache_\u006bey":"two"}`,
		`{"request":{"conversation":"root","prompt_cache_key":"one","prompt_cache_key":"two"}}`,
		`{"conversation_id":"root","metadata":{"user_id":"account"}}`,
		`{"conversation_id":"root","metadata":{"user_id":"account","user_id":"another"},"prompt_cache_key":"one"}`,
		`{"request":{"conversation_id":"root","metadata":{"user_id":"account"},"prompt_cache_key":"one"}}`,
	} {
		if got := root(body); got != parent {
			t.Errorf("cache shadowed the original conversation: %s", body)
		}
	}
	if root(`{"conversation":"other","prompt_cache_key":"cache"}`) == parent {
		t.Fatal("different conversations shared a root")
	}
	if root(`{"prompt_cache_key":"cache"}`) == root(`{"prompt_cache_key":"cache"}`) {
		t.Fatal("a cache key linked anonymous calls")
	}
	if root(`{"metadata":{"user_id":"account"}}`) == root(`{"metadata":{"user_id":"account"}}`) {
		t.Fatal("an account identifier linked anonymous calls")
	}
	opts.Metadata = nil
	if root(`{"conversation":"root","prompt_cache_key":"cache"}`) == root(`{"conversation":"root","prompt_cache_key":"cache"}`) {
		t.Fatal("unscoped SDK calls shared a logical root")
	}
}

func TestCodexSessionChatExplicitRootBeatsParentThread(t *testing.T) {
	opts := core.Options{SourceFormat: translator.FormatOpenAI, Metadata: map[string]any{core.CallerScopeMetadataKey: "chat-caller"}}
	root := func(body string) helps.CodexSessionRoot {
		return codexFrameLogicalTurn(t.Context(), core.Request{Payload: []byte(body)}, opts).Root
	}
	for _, pair := range [][2]string{
		{`{"session_id":"original"}`, `{"thread_id":"child","session_id":"original","parent_thread_id":"unrelated"}`},
		{`{"conversation":"original"}`, `{"conversation":"original","metadata":{"parentThreadId":"unrelated"}}`},
		{`{"session_id":"original"}`, `{"session_id":"child","parent_session_id":"original","parent_thread_id":"unrelated"}`},
		{`{"thread_id":"original"}`, `{"thread_id":"child","parent_thread_id":"original"}`},
		{`{"client_metadata":{"session_id":"original"}}`, `{"client_metadata":{"session_id":"original"},"conversation":"child","parent_thread_id":"unrelated"}`},
	} {
		if root(pair[0]) != root(pair[1]) {
			t.Errorf("different roots for %s and %s", pair[0], pair[1])
		}
	}
}

func BenchmarkCodexSessionChatRoot(b *testing.B) {
	for _, size := range []int{128, 128 * 1024} {
		for _, cache := range []bool{false, true} {
			b.Run(fmt.Sprintf("bytes=%d/cache=%t", size, cache), func(b *testing.B) {
				doc := ojson.NewDocString(`{"conversation":{"id":"root"},"messages":[]}`)
				_ = doc.Set("messages", []map[string]string{{"role": "user", "content": strings.Repeat("x", size)}})
				if cache {
					_ = doc.Set("prompt_cache_key", "independent-partition")
				}
				req := core.Request{Payload: doc.Bytes()}
				opts := core.Options{SourceFormat: translator.FormatOpenAI, Metadata: map[string]any{core.CallerScopeMetadataKey: "benchmark-caller"}}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					runtime.KeepAlive(codexFrameLogicalTurn(b.Context(), req, opts))
				}
			})
		}
	}
}

func FuzzCodexSessionChatRoot(f *testing.F) {
	for _, seed := range []string{
		`{"conversation":"root","prompt_cache_key":"one","prompt_cache_\u006bey":"two"}`,
		`{"conversation_id":"root","metadata":{"user_id":"account"}}`,
		`{"request":{"conversation":"root","prompt_cache_key":"nested"}}`,
		`{"prompt_cache_key":"one","prompt_cache_key":`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		before := bytes.Clone(raw)
		opts := core.Options{SourceFormat: translator.FormatOpenAI, Metadata: map[string]any{core.CallerScopeMetadataKey: "fuzz-caller"}}
		codexFrameLogicalTurn(t.Context(), core.Request{Payload: raw}, opts)
		if !bytes.Equal(raw, before) {
			t.Fatal("source extraction mutated the input")
		}
	})
}

// Verify the upstream receives a stable thread while the explicitly supplied
// cache partition remains the caller's literal value on every logical turn.
func TestCodexSessionChatConversationCacheReceiver(t *testing.T) {
	for _, shape := range []string{"conversation", "duplicate-cache", "legacy-with-user"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprint(shape, "/stream=", stream), func(t *testing.T) {
				peer, captured := fingerprintHTTPServer(t, false)
				exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}})
				auth := fingerprintHTTPAuth(peer.URL)
				auth.Metadata["plan_type"] = "plus"
				var firstThread string
				for round, cache := range []string{"conversation-root", "different-cache", "conversation-root"} {
					doc := ojson.NewDocString(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"conversation":{"id":"conversation-root"}}`)
					_ = doc.Set("prompt_cache_key", cache)
					if shape == "legacy-with-user" {
						_ = doc.Delete("conversation")
						_ = doc.Set("conversation_id", "conversation-root")
						_ = doc.Set("metadata.user_id", "same-account")
					}
					raw := doc.Bytes()
					if shape == "duplicate-cache" {
						raw = append(bytes.Clone(raw[:len(raw)-1]), []byte(`,"prompt_cache_\u006bey":"shadow"}`)...)
					}
					opts := core.Options{SourceFormat: translator.FormatOpenAI, ResponseFormat: translator.FormatOpenAIResponse, Headers: http.Header{"X-Client-Request-Id": {fmt.Sprint("request-", round)}}, Metadata: map[string]any{core.CallerScopeMetadataKey: "authenticated-chat-caller"}}
					fingerprintRunHTTP(t, t.Context(), exec, auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts, stream)
					got := <-captured
					thread := got.headers.Get("Thread-Id")
					t.Logf("round=%d request=%s session=%s thread=%s cache=%s body=%s", round, got.headers.Get("X-Client-Request-Id"), got.headers.Get("Session-Id"), thread, ojson.GetBytes(got.body, "prompt_cache_key").String(), got.body)
					if round == 0 {
						firstThread = thread
					}
					if thread == "" || thread != firstThread || ojson.GetBytes(got.body, "client_metadata.thread_id").String() != firstThread {
						t.Error("changing the cache partition changed the conversation thread")
					}
					if ojson.GetBytes(got.body, "prompt_cache_key").String() != cache || got.headers.Get("X-Client-Request-Id") != fmt.Sprint("request-", round) {
						t.Error("cache key or request id changed")
					}
				}
			})
		}
	}
}

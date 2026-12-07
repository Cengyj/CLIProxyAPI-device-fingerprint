package helps

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/MoeForge/moego/ojson"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The literal keys are independent of the production cache-key builder. A
// preloaded hit verifies source precedence and value coercion without treating
// a randomly generated UUID as evidence that the correct seed was selected.
func TestCodexReferenceCacheReadPresenceAndPriority(t *testing.T) {
	snapshot := &CodexIdentitySnapshot{referenceProjection: true, referenceScope: "scope"}
	const prefix = "identity-reference:5:scope5:model"
	for _, tc := range []struct {
		name, body, suffix string
		from               sdktranslator.Format
		headers            http.Header
		metadata           map[string]any
		websocket          bool
	}{
		{name: "header_before_execution_and_body", from: sdktranslator.FormatOpenAIResponse, body: `{"session_id":"body","input":"hello"}`, headers: http.Header{"Session-Id": {" header "}}, metadata: map[string]any{coreexecutor.ExecutionSessionMetadataKey: "execution"}, suffix: "24:header:session-id:header"},
		{name: "execution_before_body", from: sdktranslator.FormatOpenAIResponse, body: `{"session_id":"body","input":"hello"}`, metadata: map[string]any{coreexecutor.ExecutionSessionMetadataKey: " execution "}, suffix: "19:execution:execution"},
		{name: "body_before_text", from: sdktranslator.FormatOpenAIResponse, body: `{"session_id":"body","input":"hello"}`, suffix: "15:session_id:body"},
		{name: "first_text", from: sdktranslator.FormatOpenAIResponse, body: `{"input":"hello"}`, suffix: "43:first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{name: "explicit_null_blocks_header", from: sdktranslator.FormatOpenAIResponse, body: `{"prompt_cache_key":null,"input":"hello"}`, headers: http.Header{"Session-Id": {"header"}}},
		{name: "explicit_empty_blocks_header", from: sdktranslator.FormatOpenAIResponse, body: `{"prompt_cache_key":"","input":"hello"}`, headers: http.Header{"Session-Id": {"header"}}},
		{name: "explicit_blank_blocks_header", from: sdktranslator.FormatOpenAIResponse, body: `{"prompt_cache_key":" \t ","input":"hello"}`, headers: http.Header{"Session-Id": {"header"}}},
		{name: "claude_absent_ignores_header", from: sdktranslator.FormatClaude, body: `{"input":"hello"}`, headers: http.Header{"Session-Id": {"header"}}},
		{name: "claude_null_exists", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":null}}`, suffix: "0:"},
		{name: "claude_empty_exists", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":""}}`, suffix: "0:"},
		{name: "claude_whitespace_exists", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":" \t "}}`, suffix: "0:"},
		{name: "claude_number_precision", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":9007199254740993}}`, suffix: "16:9007199254740993"},
		{name: "claude_object_bytes", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":{"session_id":"x", "extension":9007199254740993}}}`, suffix: "48:{\"session_id\":\"x\", \"extension\":9007199254740993}"},
		{name: "claude_escaped_string", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":"\u4f60\u597d"}}`, suffix: "6:你好"},
		{name: "claude_user_before_header", from: sdktranslator.FormatClaude, body: `{"metadata":{"user_id":" user "}}`, headers: http.Header{"Session-Id": {"header"}}, suffix: "4:user"},
		{name: "chat_native_ws_has_no_cache_branch", from: sdktranslator.FormatOpenAI, body: `{"prompt_cache_key":"cache","messages":[{"role":"user","content":"hello"}]}`, websocket: true},
		{name: "gemini_has_no_cache_branch", from: sdktranslator.FormatGemini, body: `{"prompt_cache_key":"cache","contents":[{"role":"user","parts":[{"text":"hello"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := prefix + tc.suffix
			const fixed = "019b2000-1234-7abc-8def-0123456789ab"
			if tc.suffix != "" {
				codexCacheMu.Lock()
				codexCacheMap[key] = CodexCache{ID: fixed, Expire: time.Now().Add(time.Hour)}
				codexCacheMu.Unlock()
				t.Cleanup(func() {
					codexCacheMu.Lock()
					delete(codexCacheMap, key)
					codexCacheMu.Unlock()
				})
			}
			got, err := snapshot.ReferenceCacheID(context.Background(), tc.from, coreexecutor.Request{Model: "model", Payload: []byte(tc.body)}, tc.headers, tc.metadata, tc.websocket)
			want := ""
			if tc.suffix != "" {
				want = fixed
			}
			if err != nil || got != want {
				t.Fatalf("cache=%q, want %q, error=%v; independent key=%q", got, want, err, key)
			}
		})
	}
}

func TestCodexReferenceCacheReadExplicitTypeVectors(t *testing.T) {
	snapshot := &CodexIdentitySnapshot{referenceProjection: true, referenceScope: "scope"}
	// Independently calculated with Python hashlib.sha256(("scope\0" +
	// converted_value).encode()).hexdigest()[:16], retaining the opaque value.
	for _, tc := range []struct{ value, want string }{
		{`null`, ""},
		{`""`, ""},
		{`" \t "`, ""},
		{`" cache "`, "cache-a7fd0c941194cf38"},
		{`"\u4f60\u597d"`, "你好-1bdcf332ebe8e18f"},
		{`true`, "true-c28200c4eb8c0e40"},
		{`false`, "false-9b9c0b08e0e63bdd"},
		{`9007199254740993`, "9007199254740993-16aa2eaa0539b3ae"},
		{`1e3`, "1000-ff2d8e38ede30de0"},
		{`{"x":9007199254740993}`, `{"x":9007199254740993}-c17e2be15e6884dd`},
		{`[1, null]`, "[1, null]-24ba424ad1ab1221"},
	} {
		for _, key := range []string{`prompt_cache_key`, `prompt_cache_k\u0065y`} {
			body := `{"` + key + `":` + tc.value + `,"input":"must-not-win"}`
			got, err := snapshot.ReferenceCacheID(context.Background(), sdktranslator.FormatOpenAIResponse, coreexecutor.Request{Model: "model", Payload: []byte(body)}, http.Header{"Session-Id": {"must-not-win"}}, nil, false)
			if err != nil || got != tc.want {
				t.Fatalf("explicit %s: cache=%q, want %q, error=%v", body, got, tc.want, err)
			}
		}
	}
}

func TestCodexReferenceCacheReadOwnsRetainedValues(t *testing.T) {
	snapshot, _ := identityTestPrepare(t, `{}`, nil)
	t.Cleanup(func() { codexCacheCostDeleteScope(snapshot.referenceScope) })
	for _, tc := range []struct {
		name, fragment string
		from           sdktranslator.Format
	}{
		{name: "explicit_opaque", from: sdktranslator.FormatOpenAIResponse, fragment: `"prompt_cache_key":"cache-owner"`},
		{name: "explicit_uuid", from: sdktranslator.FormatOpenAIResponse, fragment: `"prompt_cache_key":"019b2000-1234-7abc-8def-0123456789ab"`},
		{name: "explicit_empty", from: sdktranslator.FormatOpenAIResponse, fragment: `"prompt_cache_key":""`},
		{name: "implicit_body", from: sdktranslator.FormatOpenAIResponse, fragment: `"session_id":"cache-owner"`},
		{name: "claude_string", from: sdktranslator.FormatClaude, fragment: `"metadata":{"user_id":"cache-owner"}`},
		{name: "claude_object", from: sdktranslator.FormatClaude, fragment: `"metadata":{"user_id":{"session_id":"cache-owner"}}`},
		{name: "chat", from: sdktranslator.FormatOpenAI, fragment: `"session_id":"cache-owner"`},
		{name: "implicit_camel", from: sdktranslator.FormatOpenAIResponse, fragment: `"sessionId":"cache-owner"`},
		{name: "implicit_metadata", from: sdktranslator.FormatOpenAIResponse, fragment: `"metadata":{"session_id":"cache-owner"}`},
		{name: "implicit_input", from: sdktranslator.FormatOpenAIResponse, fragment: `"input":"hello"`},
		{name: "implicit_messages", from: sdktranslator.FormatOpenAI, fragment: `"messages":[{"role":"user","content":"hello"}]`},
		{name: "implicit_cached_content", from: sdktranslator.FormatOpenAI, fragment: `"system":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral"}}]`},
		{name: "implicit_escaped_input", from: sdktranslator.FormatOpenAIResponse, fragment: `"input":"hel\u006co"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "{" + tc.fragment + `,"extension":"` + strings.Repeat("x", 1<<20) + `"}`
			request := coreexecutor.Request{Model: t.Name(), Payload: []byte(body)}
			got, err := snapshot.ReferenceCacheID(context.Background(), tc.from, request, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Clone(got)
			for i := range request.Payload {
				request.Payload[i] = 'x'
			}
			if got != want {
				t.Fatal("returned ID aliases the original request")
			}
			request.Payload = []byte(body)
			next, errNext := snapshot.ReferenceCacheID(context.Background(), tc.from, request, nil, nil, false)
			if errNext != nil || next != want {
				t.Fatalf("request mutation corrupted the retained cache key: %q / %v", next, errNext)
			}
			ref, retained, errRetained := codexCacheReadRetention(snapshot, tc.from, t.Name(), body)
			if errRetained != nil {
				t.Fatal(errRetained)
			}
			for range 3 {
				runtime.GC()
			}
			if ref.Value() != nil {
				t.Fatal("cache or returned ID retained the unrelated request body")
			}
			runtime.KeepAlive(retained)
			runtime.KeepAlive(snapshot)
		})
	}
}

//go:noinline
func codexCacheReadRetention(snapshot *CodexIdentitySnapshot, from sdktranslator.Format, model, body string) (weak.Pointer[byte], string, error) {
	payload := []byte(body)
	ref := weak.Make(&payload[0])
	id, err := snapshot.ReferenceCacheID(context.Background(), from, coreexecutor.Request{Model: model, Payload: payload}, nil, nil, false)
	return ref, id, err
}

func TestCodexReferenceCacheReadRetentionControl(t *testing.T) {
	ref, borrowed := codexCacheReadBorrowedControl()
	for range 3 {
		runtime.GC()
	}
	if ref.Value() == nil {
		t.Fatal("retention probe failed to detect a borrowed field retaining its source")
	}
	runtime.KeepAlive(borrowed)
}

//go:noinline
func codexCacheReadBorrowedControl() (weak.Pointer[byte], string) {
	payload := []byte(`{"prompt_cache_key":"borrowed","extension":"` + strings.Repeat("x", 1<<20) + `"}`)
	return weak.Make(&payload[0]), ojson.GetBytesNoCopy(payload, "prompt_cache_key").String()
}

func BenchmarkCodexReferenceCacheRead(b *testing.B) {
	for _, size := range []int{0, 64 << 10} {
		for _, branch := range []string{"Explicit", "ClaudeUser", "ResponsesHeader", "ResponsesText", "ChatHeader", "ChatText", "ChatWS", "Gemini"} {
			b.Run(fmt.Sprintf("%s/%d", branch, size), func(b *testing.B) {
				snapshot := codexCacheCostSnapshot(b)
				from := sdktranslator.FormatOpenAIResponse
				var headers http.Header
				fragment := `"input":"hello"`
				websocket := false
				switch branch {
				case "Explicit":
					fragment += `,"prompt_cache_key":"cache-key"`
				case "ClaudeUser":
					from = sdktranslator.FormatClaude
					fragment += `,"metadata":{"user_id":"cache-user"}`
				case "ResponsesHeader":
					headers = http.Header{"Session-Id": {"cache-header"}}
				case "ChatHeader", "ChatText", "ChatWS":
					from = sdktranslator.FormatOpenAI
					fragment = `"messages":[{"role":"user","content":"hello"}]`
					if branch == "ChatHeader" {
						headers = http.Header{"Session-Id": {"cache-header"}}
					}
					websocket = branch == "ChatWS"
				case "Gemini":
					from = sdktranslator.FormatGemini
				}
				payload := []byte("{" + fragment + `,"extension":"` + strings.Repeat("x", size) + `"}`)
				req := coreexecutor.Request{Model: "gpt-5.2", Payload: payload}
				want, err := snapshot.ReferenceCacheID(context.Background(), from, req, headers, nil, websocket)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.SetBytes(int64(len(payload)))
				for b.Loop() {
					got, errCache := snapshot.ReferenceCacheID(context.Background(), from, req, headers, nil, websocket)
					if errCache != nil || got != want {
						b.Fatalf("cache changed: %q / %v", got, errCache)
					}
				}
			})
		}
	}
}

// Literal hashes are independently computed from SHA-256("hello")[:16].
// Duplicate-member vectors also protect metadata lookup and repeated-read semantics.
func TestCodexReferenceCacheSeedIndependent(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"unrelated metadata value", `{"extension":"metadata","input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"nested unrelated metadata", `{"extension":{"metadata":{"session_id":"wrong"}},"input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"client metadata is not seed metadata", `{"client_metadata":{"session_id":"wrong"},"input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"escaped metadata name", `{"meta\u0064ata":{"session_id":"chosen"},"input":"hello"}`, "metadata.session_id:chosen"},
		{"unknown exact integer", `{"extension":9007199254740993,"input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"unknown overflow exponent", `{"extension":1e9999,"input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"unknown huge integer", `{"extension":` + strings.Repeat("9", 64<<10) + `,"input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"cache first null", `{"promptCacheKey":null,"promptCacheKey":"late","input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"cache first empty", `{"promptCacheKey":"","promptCacheKey":"late","input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"cache first value", `{"promptCacheKey":"first","promptCacheKey":"late","input":"hello"}`, "promptCacheKey:first"},
		{"messages first empty", `{"messages":[],"messages":[{"role":"user","content":"hello"}]}`, ""},
		{"input first null", `{"input":null,"input":"later","messages":[{"role":"user","content":"hello"}]}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"decoded first null", `{"session\u005fid":null,"session_id":"late","input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"decoded first empty", `{"session\u0049d":"","sessionId":"late","input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"decoded first value", `{"session\u0049d":"first","sessionId":"late","input":"hello"}`, "sessionId:first"},
		{"null metadata then object", `{"metadata":null,"metadata":{"session_id":"late"},"input":"hello"}`, "metadata.session_id:late"},
		{"nested first null", `{"metadata":{"session_id":null,"session_id":"late"},"input":"hello"}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"metadata before cache", `{"prompt_cache_key":"later","metadata":{"user_id":{"session_id":"chosen","x":9007199254740993}},"input":"hello"}`, "metadata.user_id.session_id:chosen"},
		{"large numeric identity", `{"conversationId":9007199254740993,"input":"hello"}`, "conversationId:9007199254740993"},
		{"object identity lexical", `{"conversation_id":{ "x":9007199254740993 },"input":"hello"}`, `conversation_id:{ "x":9007199254740993 }`},
		{"input blank blocks messages", `{"input":"  ","messages":[{"role":"user","content":"hello"}]}`, ""},
		{"input null permits messages", `{"input":null,"messages":[{"role":"user","content":"hello"}]}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"first array empty uses messages", `{"input":["",{"role":"user","content":"later"}],"messages":[{"role":"user","content":"hello"}]}`, "first_user:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"first user empty blocks second", `{"messages":[{"role":"user","content":""},{"role":"user","content":"hello"}]}`, ""},
		{"ephemeral content order", `{"system":[{"type":"text","text":"he","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"llo","cache_control":{"type":"ephemeral"}}]}]}`, "cache_control:2cf24dba5fb0a30e26e83b2ac5b9e29e"},
		{"control value intact", `{"session_id":"a\u001fb"}`, "session_id:a\x1fb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if actual := codexReferenceCacheSeed(nil, nil, ojson.Parse(tc.raw)); actual != tc.want {
				t.Fatalf("seed=%q want=%q", actual, tc.want)
			}
		})
	}
}

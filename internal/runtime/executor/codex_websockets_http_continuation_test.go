package executor

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The public websocket can replay a transcript over HTTP SSE. Its normalized
// second request no longer contains the parent ID that the client actually sent.
func TestCodexPublicWebsocketHTTPContinuation(t *testing.T) {
	const model = "websocket-http-convergence-model"
	var mu sync.Mutex
	var threads []string
	var turns []string
	roots := []string{"first-root", "different-continuation-source", "independent-root"}
	const clientRequestID = "reused-downstream-request"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		thread := r.Header.Get("Thread-Id")
		turn := ojson.Parse(ojson.GetBytesNoCopy(body, "client_metadata.x-codex-turn-metadata").Str)
		threads = append(threads, thread)
		turns = append(turns, turn.Get("turn_id").Str)
		round := len(threads) - 1
		if round >= len(roots) {
			t.Error("unexpected extra HTTP attempt")
			http.Error(w, "extra request", http.StatusBadRequest)
			return
		}
		if got := r.Header.Get("X-Client-Request-Id"); got != clientRequestID {
			t.Errorf("fallback request ID = %q, want %q", got, clientRequestID)
		}
		if got := ojson.GetBytesNoCopy(body, "prompt_cache_key").Str; got != roots[round] {
			t.Errorf("fallback cache key = %q, want %q", got, roots[round])
		}
		flatTurn := ojson.GetBytesNoCopy(body, "client_metadata.turn_id")
		// Existing fallback metadata aligns a present flat turn with the saved
		// nested client turn. A missing flat turn remains absent.
		if round == 1 && flatTurn.Exists() || round != 1 && flatTurn.Str != fmt.Sprintf("round-%d", round) {
			t.Errorf("fallback flat turn on round %d = %s", round, flatTurn.Raw)
		}
		if got := turn.Get("turn_started_at_unix_ms").Int(); got != 1900000000000+int64(round) {
			t.Errorf("fallback nested time on round %d = %d", round, got)
		}
		output := fmt.Sprintf(`[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"receipt %d"}]}]`, len(threads))
		if len(threads) == 1 {
			output = `[{"type":"function_call","call_id":"real-http-call","name":"lookup","arguments":"{}","status":"completed"}]`
		}
		if len(threads) == 2 {
			input := ojson.GetBytesNoCopy(body, "input")
			call := input.Get("#(type==function_call)")
			result := input.Get("#(type==function_call_output)")
			if call.Get("call_id").Str != "real-http-call" || result.Get("call_id").Str != "real-http-call" || result.Get("output").Str != "confirmed" {
				t.Error("HTTP continuation lost its issued tool call or the downstream result")
			}
		}
		event := fmt.Sprintf(`{"type":"response.completed","response":{"id":"actual_http_%d","model":%q,"status":"completed","object":"response","output":%s}}`, len(threads), model, output)
		t.Logf("PUBLIC_WS_HTTP_RECEIVER round=%d path=%q thread=%q request_id=%q body=%s terminal=%s", len(threads), r.URL.Path, thread, r.Header.Get("X-Client-Request-Id"), body, event)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", event)
	}))
	defer peer.Close()
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "session"}}
	auth := codexOAuthTestAuth(peer.URL)
	auth.ID = "http-ws-fixture.json"
	auth.Metadata["chatgpt_user_id"] = "local-member"
	raw, _ := json.Marshal(auth.Metadata)
	auth.BindFileSnapshot(auth.ID, raw)
	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(NewCodexExecutor(cfg))
	if _, err := manager.Register(t.Context(), auth); err != nil {
		t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model}})
	defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
	h := openai.NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
	router := gin.New()
	router.GET("/v1/responses", func(c *gin.Context) {
		if c.GetHeader("Authorization") != "Bearer local-only" {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("userApiKey", "verified-http-socket-fixture")
		h.ResponsesWebsocket(c)
	})
	service := httptest.NewServer(router)
	defer service.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(service.URL, "http")+"/v1/responses", http.Header{"Authorization": {"Bearer local-only"}, "X-Client-Request-Id": {clientRequestID}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	last := ""
	for round, session := range roots {
		doc := ojson.NewDocString(`{"type":"response.create","input":[{"role":"user","content":"next"}]}`)
		_ = doc.Set("model", model)
		_ = doc.Set("client_metadata.session_id", session)
		_ = doc.Set("prompt_cache_key", session)
		if round != 1 {
			_ = doc.Set("client_metadata.turn_id", "reused-flat-turn")
		}
		_ = doc.Set("client_metadata.x-codex-turn-metadata", fmt.Sprintf(`{"turn_id":"round-%d","turn_started_at_unix_ms":190000000000%d}`, round, round))
		if round == 1 {
			_ = doc.SetRaw("input", `[{"type":"function_call_output","call_id":"real-http-call","output":"confirmed"}]`)
			_ = doc.Set("previous_response_id", last)
		}
		if err := conn.WriteMessage(websocket.TextMessage, doc.Bytes()); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			switch ojson.GetBytesNoCopy(data, "type").String() {
			case "response.completed":
				last = ojson.GetBytesNoCopy(data, "response.id").String()
			case "error":
				t.Fatalf("handler error %s", data)
			default:
				continue
			}
			break
		}
		if last != fmt.Sprintf("actual_http_%d", round+1) {
			t.Fatalf("wrong receipt %q", last)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(threads) != 3 || threads[0] == "" || threads[0] != threads[1] || threads[1] == threads[2] {
		t.Fatalf("continuation and replacement thread IDs = %v", threads)
	}
	for i, turn := range turns {
		if turn != fmt.Sprintf("round-%d", i) {
			t.Fatalf("turn %d = %q", i, turn)
		}
	}
}

package executor

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Equal public identities must never serve as the lookup key for execution
// state. In particular, two executions authenticated as the same caller can
// share every client identifier and still receive independent tool receipts.
func TestCodexConvergedWebsocketConcurrentExecutions(t *testing.T) {
	for _, mode := range []string{"session", "full"} {
		for _, sameCaller := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/same_caller_%t/stream_%t", mode, sameCaller, stream), func(t *testing.T) {
					type receipt struct {
						Connection int32
						Frame      int
						Headers    http.Header
						Body       string
						Response   string
					}
					var connections atomic.Int32
					var mu sync.Mutex
					var wire []receipt
					peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
						if err != nil {
							t.Error(err)
							return
						}
						defer conn.Close()
						n := connections.Add(1)
						previous := ""
						for frame := 1; ; frame++ {
							_, raw, err := conn.ReadMessage()
							if err != nil {
								return
							}
							if frame > 1 {
								if got := ojson.GetBytesNoCopy(raw, "previous_response_id").Str; got != previous {
									t.Errorf("connection %d got foreign parent %q, expected %q", n, got, previous)
									return
								}
								if got := ojson.GetBytesNoCopy(raw, "input.0.output").Str; got != fmt.Sprintf("tool-receipt-%d", n) {
									t.Errorf("connection %d got wrong tool output %q", n, got)
									return
								}
							}
							previous = fmt.Sprintf("isolation-response-%d-%d", n, frame)
							headers := r.Header.Clone()
							headers.Del("Authorization")
							headers.Del("Sec-Websocket-Key")
							mu.Lock()
							wire = append(wire, receipt{n, frame, headers, string(raw), previous})
							mu.Unlock()
							output := fmt.Sprintf(`[{"type":"function_call","call_id":"same-call-id","name":"lookup","arguments":"{\"receipt\":\"tool-receipt-%d\"}"}]`, n)
							for _, event := range []string{"response.created", "response.completed"} {
								payload := fmt.Sprintf(`{"type":%q,"response":{"id":%q,"status":"completed","output":%s}}`, event, previous, output)
								if err := conn.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
									return
								}
							}
						}
					}))
					defer peer.Close()
					e := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
					e.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
					auth := codexDeviceWSAuth(peer.URL)
					auth.Metadata["chatgpt_user_id"] = "concurrent-member"
					auth.Metadata["plan_type"] = "team"
					var options [2]core.Options
					for i := range options {
						caller := "trusted-caller-A"
						if i == 1 && !sameCaller {
							caller = "trusted-caller-B"
						}
						execution := fmt.Sprintf("%s/execution-%d", t.Name(), i)
						defer e.CloseExecutionSession(execution)
						options[i] = core.Options{SourceFormat: translator.FromString("codex"), Metadata: map[string]any{core.CallerScopeMetadataKey: caller, core.ExecutionSessionMetadataKey: execution}, Headers: http.Header{"Session-Id": {"same-client-session"}, "Thread-Id": {"same-client-thread"}}}
					}
					invoke := func(i int, body []byte) ([]byte, error) {
						req := core.Request{Model: "gpt-5.4", Payload: body}
						// Manager dispatch supplies a per-selection snapshot; usage reporting
						// initializes fields on that snapshot even for the same credential.
						selected := auth.Clone()
						if !stream {
							res, err := e.Execute(t.Context(), selected, req, options[i])
							if response := ojson.GetBytesNoCopy(res.Payload, "response"); response.IsObject() {
								return []byte(response.Raw), err
							}
							return res.Payload, err
						}
						res, err := e.ExecuteStream(t.Context(), selected, req, options[i])
						if err != nil {
							return nil, err
						}
						var response []byte
						for chunk := range res.Chunks {
							if chunk.Err != nil {
								return nil, chunk.Err
							}
							payload := bytes.TrimSpace(bytes.TrimPrefix(chunk.Payload, []byte("data:")))
							if ojson.GetBytesNoCopy(payload, "type").Str == "response.completed" {
								response = []byte(ojson.GetBytesNoCopy(payload, "response").Raw)
							}
						}
						return response, nil
					}
					var results [2][]byte
					var errs [2]error
					var wg sync.WaitGroup
					for i := range options {
						wg.Add(1)
						go func() {
							defer wg.Done()
							results[i], errs[i] = invoke(i, []byte(`{"input":[{"role":"user","content":"lookup"}],"client_metadata":{"session_id":"same-client-session","thread_id":"same-client-thread"}}`))
						}()
					}
					wg.Wait()
					var ids, toolReceipts [2]string
					for i := range results {
						if errs[i] != nil {
							t.Fatal(errs[i])
						}
						ids[i] = ojson.GetBytesNoCopy(results[i], "id").Str
						args := ojson.GetBytesNoCopy(results[i], "output.0.arguments").Str
						toolReceipts[i] = ojson.Get(args, "receipt").Str
						if ids[i] == "" || toolReceipts[i] == "" {
							t.Fatalf("execution %d lacks actual receipt: %s", i, results[i])
						}
					}
					if ids[0] == ids[1] || toolReceipts[0] == toolReceipts[1] {
						t.Fatal("independent upstream executions shared response/tool receipt")
					}
					followup := func(parent, output string) []byte {
						return []byte(fmt.Sprintf(`{"previous_response_id":%q,"input":[{"type":"function_call_output","call_id":"same-call-id","output":%q}]}`, parent, output))
					}
					for i := range options {
						if _, err := invoke(i, followup(ids[1-i], toolReceipts[i])); !core.IsUpstreamWebsocketReplayRequired(err) {
							t.Fatalf("execution %d accepted the other response: %v", i, err)
						}
						response, err := invoke(i, followup(ids[i], toolReceipts[i]))
						if err != nil {
							t.Fatalf("execution %d own continuation: %v", i, err)
						}
						args := ojson.GetBytesNoCopy(response, "output.0.arguments").Str
						if ojson.Get(args, "receipt").Str != toolReceipts[i] || ojson.GetBytesNoCopy(response, "id").Str == ids[i] {
							t.Fatalf("execution %d wrong final receipt: %s", i, response)
						}
						t.Logf("WS_EXECUTION_ISOLATION_TERMINAL execution=%d response=%s", i, response)
					}
					mu.Lock()
					defer mu.Unlock()
					if len(wire) != 4 || connections.Load() != 2 {
						t.Fatalf("got %d wire frames on %d connections, want 4 on 2", len(wire), connections.Load())
					}
					a, b := wire[0].Headers, wire[1].Headers
					if a.Get("Session_id") == "" || a.Get("Session_id") != b.Get("Session_id") {
						t.Fatal("same upstream member did not share its public session")
					}
					wantSameThread := mode == "full" || sameCaller
					if (a.Get("Thread-Id") == b.Get("Thread-Id")) != wantSameThread {
						t.Fatalf("thread equality %t, expected %t", a.Get("Thread-Id") == b.Get("Thread-Id"), wantSameThread)
					}
					for _, rec := range wire {
						encoded, _ := json.Marshal(rec)
						t.Logf("WS_EXECUTION_ISOLATION_RECEIVER %s", encoded)
					}
				})
			}
		}
	}
}

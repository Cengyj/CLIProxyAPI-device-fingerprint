package executor

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	internalcache "github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityIsolationAliasReasoningOwner(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, change := range []string{"account", "user"} {
			t.Run(string(mode)+"/"+change, func(t *testing.T) {
				internalcache.ClearCodexReasoningReplayCache()
				t.Cleanup(internalcache.ClearCodexReasoningReplayCache)
				encrypted := validCodexReasoningEncryptedContentForTestSeed(173)
				captured := make(chan []byte, 4)
				var sends, foreignRejections atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					captured <- body
					attempt := sends.Add(1)
					if r.Header.Get("Authorization") == "Bearer other-owner" && bytes.Contains(body, []byte(encrypted)) {
						foreignRejections.Add(1)
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"foreign_history","message":"reasoning belongs to the original alias subject"}}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if attempt == 1 {
						_, _ = io.WriteString(w, `data: {"type":"response.output_item.done","item":{"id":"rs_alias_A","type":"reasoning","summary":[],"encrypted_content":"`+encrypted+`"},"output_index":0}`+"\n\n")
					}
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"alias-owner-response\",\"status\":\"completed\",\"output\":[]}}\n\n")
				}))
				defer server.Close()
				cfg := codexIdentityIntegrationConfig()
				cfg.Codex.IdentityConvergence.Mode = mode
				exec := NewCodexExecutor(cfg)
				aliases := codexIdentityIntegrationAuth(server.URL)
				aliases.ID = t.Name() + "/same.json"
				aliases.Metadata["accountId"], aliases.Metadata["chatgptUserId"] = "account-A", "user-A"
				delete(aliases.Metadata, "account_id")
				delete(aliases.Metadata, "chatgpt_user_id")
				equivalent := aliases.Clone()
				equivalent.Metadata["account_id"], equivalent.Metadata["chatgpt_user_id"] = "account-A", "user-A"
				delete(equivalent.Metadata, "accountId")
				delete(equivalent.Metadata, "chatgptUserId")
				other := aliases.Clone()
				other.Metadata["access_token"] = "other-owner"
				if change == "account" {
					other.Metadata["accountId"] = "account-B"
				} else {
					other.Metadata["chatgptUserId"] = "user-B"
				}
				rotated := aliases.Clone()
				rotated.Metadata["access_token"] = "original-owner-rotated"
				req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","metadata":{"user_id":"{\"device_id\":\"client\",\"account_uuid\":\"\",\"session_id\":\"alias-history-session\"}"},"messages":[{"role":"user","content":[{"type":"text","text":"continue"}]}]}`)}
				opts := core.Options{SourceFormat: sdktranslator.FormatClaude}
				for _, auth := range []*cliproxyauth.Auth{aliases, equivalent} {
					result, errExecute := exec.Execute(t.Context(), auth, req, opts)
					if errExecute != nil || !bytes.Contains(result.Payload, []byte("alias-owner-response")) {
						t.Fatalf("original or equivalent alias subject failed: %v", errExecute)
					}
				}
				_, errOther := exec.Execute(t.Context(), other, req, opts)
				result, errOwn := exec.Execute(t.Context(), rotated, req, opts)
				if errOwn != nil || !bytes.Contains(result.Payload, []byte("alias-owner-response")) {
					t.Fatalf("original subject lost history after token rotation: %v", errOwn)
				}
				first, same, foreign, own := <-captured, <-captured, <-captured, <-captured
				if bytes.Contains(first, []byte(encrypted)) || !bytes.Contains(same, []byte(encrypted)) || !bytes.Contains(own, []byte(encrypted)) || sends.Load() != 4 {
					t.Fatal("same-subject history was lost across alias spelling or token rotation")
				}
				foreignReplay := bytes.Contains(foreign, []byte(encrypted))
				if mode == config.CodexConvergenceOff {
					if !foreignReplay || errOther == nil || foreignRejections.Load() != 1 {
						t.Fatalf("off behavior changed: foreign=%t err=%v rejections=%d", foreignReplay, errOther, foreignRejections.Load())
					}
				} else if foreignReplay || errOther != nil || foreignRejections.Load() != 0 {
					t.Fatalf("alias subject change reused foreign history: foreign=%t err=%v rejections=%d", foreignReplay, errOther, foreignRejections.Load())
				}
			})
		}
	}
}

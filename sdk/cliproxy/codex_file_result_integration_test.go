package cliproxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFileCredentialManagerLate401AfterFileReplacement(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, reuseBearer := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/same-bearer=%t", stream, reuseBearer), func(t *testing.T) {
				received := make(chan serviceDeviceCapture, 4)
				release := make(chan struct{})
				var sends atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						return
					}
					n := sends.Add(1)
					received <- serviceDeviceCapture{headers: r.Header.Clone(), body: body}
					if n == 1 {
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
						http.Error(w, "expired selected credential", http.StatusUnauthorized)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"after-replacement\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
				}))
				t.Cleanup(upstream.Close)
				h := newServiceDeviceHarness(t, false, "device")
				h.upstreamURL = upstream.URL
				h.loadAuth(reloadMemberAuth("A"))
				manager := h.service.coreManager
				invoke := func() error {
					opts := h.options()
					req := coreexecutor.Request{Model: serviceDeviceModel, Payload: []byte(reloadRequest)}
					if !stream {
						_, err := manager.Execute(t.Context(), []string{"codex"}, req, opts)
						return err
					}
					result, err := manager.ExecuteStream(t.Context(), []string{"codex"}, req, opts)
					if result != nil {
						for chunk := range result.Chunks {
							if chunk.Err != nil {
								err = chunk.Err
							}
						}
					}
					return err
				}
				done := make(chan error, 1)
				go func() { done <- invoke() }()
				select {
				case first := <-received:
					checkReloadWire(t, "selected-request", first, "A", "2d1c341a-5607-4894-ae5e-6cf59c2e7dde")
				case <-time.After(5 * time.Second):
					close(release)
					t.Fatal("selected request did not reach local upstream")
				}
				replacement := reloadMemberAuth("B")
				alias := "B"
				if reuseBearer {
					alias = "A"
					if err := replacement.Set("access_token", "audit-a"); err != nil {
						t.Fatal(err)
					}
				}
				h.loadAuth(replacement)
				close(release)
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("late upstream 401 was hidden")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("late upstream response did not terminate")
				}
				after, _ := manager.GetByID(h.authID)
				if after.RejectedAccessToken != "" || after.Failed != 0 || after.Unavailable || sends.Load() != 1 {
					t.Fatalf("late result contaminated replacement: failed=%d rejected=%q unavailable=%t sends=%d", after.Failed, after.RejectedAccessToken, after.Unavailable, sends.Load())
				}
				if err := invoke(); err != nil {
					t.Fatalf("new member did not dispatch after stale result: %v", err)
				}
				checkReloadWire(t, "new-member-request", <-received, alias, reloadMemberBID)
				if sends.Load() != 2 {
					t.Fatalf("unexpected upstream send count: %d", sends.Load())
				}
			})
		}
	}
}

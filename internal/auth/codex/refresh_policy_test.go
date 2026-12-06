package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func refreshPolicyReceiverClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	target, errURL := url.Parse(server.URL)
	if errURL != nil {
		t.Fatal(errURL)
	}
	transport := server.Client().Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		cloned := req.Clone(req.Context())
		cloned.URL.Scheme, cloned.URL.Host = target.Scheme, target.Host
		return transport.RoundTrip(cloned)
	})}
}

func TestCodexConvergenceRefreshWirePolicy(t *testing.T) {
	for _, reason := range []string{"off", RefreshReasonProactiveExpiry, RefreshReasonScheduled, RefreshReasonUnauthorizedRecovery, RefreshReasonForced} {
		t.Run(reason, func(t *testing.T) {
			var requests atomic.Int32
			client := refreshPolicyReceiverClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Error(errRead)
				}
				if r.URL.Path != "/oauth/token" || r.Method != http.MethodPost {
					t.Errorf("unexpected token route: %s %s", r.Method, r.URL.Path)
				}
				if reason == "off" {
					form, errForm := url.ParseQuery(string(body))
					if errForm != nil || len(form) != 4 || form.Get("scope") != "openid profile email" || form.Get("refresh_reason") != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.Header.Get("Originator") != "" {
						t.Errorf("off wire changed: headers=%v form=%v err=%v", r.Header, form, errForm)
					}
				} else {
					doc := ojson.ParseBytes(body)
					if !doc.IsObject() || len(doc.Map()) != 4 || doc.Get("client_id").String() != ClientID || doc.Get("grant_type").String() != "refresh_token" || doc.Get("refresh_token").String() != "synthetic-"+reason || doc.Get("refresh_reason").String() != reason || doc.Get("scope").Exists() {
						t.Errorf("invalid JSON token protocol: %s", body)
					}
					if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("User-Agent") != "codex_cli_rs/0.200.0" || r.Header.Get("Originator") != "codex_cli_rs" {
						t.Errorf("invalid auth identity: %v", r.Header)
					}
				}
				for _, key := range []string{"Version", "OpenAI-Beta", "X-Codex-Beta-Features", "Session_id", "X-Codex-Installation-Id"} {
					if r.Header.Get(key) != "" {
						t.Errorf("inference header %s leaked to auth", key)
					}
				}
				_, _ = io.WriteString(w, `{"access_token":"synthetic-new","refresh_token":"synthetic-rotated","expires_in":864000}`)
			}))
			original := NewCodexAuth(&config.Config{AuthDir: t.TempDir()})
			original.httpClient = client
			svc := original
			if reason != "off" {
				svc = original.WithRefreshRequestPolicy(" codex_cli_rs/0.200.0 ", "codex_cli_rs", reason, client)
			}
			if _, errRefresh := svc.RefreshTokensWithRetry(t.Context(), "synthetic-"+reason, 3); errRefresh != nil {
				t.Fatal(errRefresh)
			}
			if requests.Load() != 1 || original.refreshPolicy != nil {
				t.Fatalf("unexpected send count or mutated shared service: %d", requests.Load())
			}
		})
	}
}

func TestCodexConvergenceRefreshRejectionsAndUnknownNeverReplay(t *testing.T) {
	for _, code := range []string{"invalid_refresh_token", "account_deactivated", "app_session_terminated", "unauthorized_client", "access_denied", "invalid_scope", "transient_503", "lost_body"} {
		t.Run(code, func(t *testing.T) {
			var count atomic.Int32
			client := refreshPolicyReceiverClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				if code == "lost_body" {
					w.Header().Set("Content-Length", "9999")
					_, _ = io.WriteString(w, `{"access_token":`)
					return
				}
				status := http.StatusBadRequest
				if code == "transient_503" {
					status = http.StatusServiceUnavailable
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"error":"%s"}`, code)
			}))
			cfg := &config.Config{AuthDir: t.TempDir()}
			for repeat := 0; repeat < 2; repeat++ {
				svc := NewCodexAuth(cfg).WithRefreshRequestPolicy("codex_cli_rs/0.200.0", "codex_cli_rs", RefreshReasonUnauthorizedRecovery, client)
				_, errRefresh := svc.RefreshTokensWithRetry(t.Context(), "synthetic-"+code, 3)
				if code == "transient_503" || code == "lost_body" {
					if !IsRefreshOutcomeUnknown(errRefresh) {
						t.Fatalf("ambiguous result = %v", errRefresh)
					}
				} else {
					var rejected *RefreshGrantRejection
					if !errors.As(errRefresh, &rejected) || rejected.Code != code || rejected.StatusCode() != 400 {
						t.Fatalf("terminal classification lost on repeat %d: %v", repeat, errRefresh)
					}
				}
			}
			if count.Load() != 1 {
				t.Fatalf("consumed grant replayed: %d requests", count.Load())
			}
		})
	}
}

func TestCodexConvergenceRefreshSingleflightAndCancellation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var count atomic.Int32
	client := refreshPolicyReceiverClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			close(entered)
		}
		<-release
		_, _ = io.WriteString(w, `{"access_token":"new","refresh_token":"rotated","expires_in":864000}`)
	}))
	svc := NewCodexAuth(&config.Config{AuthDir: t.TempDir()}).WithRefreshRequestPolicy("codex_cli_rs/0.200.0", "codex_cli_rs", RefreshReasonScheduled, client)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, errRefresh := svc.RefreshTokens(ctx, "synthetic-singleflight-070")
			if errRefresh == nil && (result == nil || result.AccessToken != "new") {
				errRefresh = fmt.Errorf("missing completed rotation")
			}
			errs <- errRefresh
		}()
	}
	<-entered
	cancel()
	close(release)
	wg.Wait()
	close(errs)
	for errRefresh := range errs {
		if errRefresh != nil {
			t.Fatal(errRefresh)
		}
	}
	if count.Load() != 1 {
		t.Fatalf("concurrent canceled callers sent %d refreshes", count.Load())
	}
}

func TestCodexConvergenceRefreshSIWCServiceIsolation(t *testing.T) {
	var calls atomic.Int32
	client := refreshPolicyReceiverClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if errParse := r.ParseForm(); errParse != nil {
			t.Error(errParse)
		}
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.Header.Get("Originator") != "" || r.Form.Get("refresh_reason") != "" || r.Form.Get("client_id") != "issued-client" {
			t.Errorf("outer protocol leaked to SIWC: headers=%v form=%v", r.Header, r.Form)
		}
		_, _ = io.WriteString(w, `{"access_token":"siwc-new","refresh_token":"siwc-next","expires_in":86400,"scope":"resource.invoke chatgpt.tokens.use.direct"}`)
	}))
	svc := NewCodexAuth(&config.Config{AuthDir: t.TempDir()})
	svc.httpClient = client
	outer := svc.WithRefreshRequestPolicy("codex_cli_rs/0.200.0", "codex_cli_rs", RefreshReasonForced, nil)
	if outer == svc || svc.refreshPolicy != nil {
		t.Fatal("outer policy mutated the shared service")
	}
	_, errRefresh := svc.RefreshSIWCTokensWithRetry(t.Context(), "synthetic-siwc-070", "issued-client", "11111111-1111-4111-8111-111111111111", 3)
	if errRefresh != nil || calls.Load() != 1 {
		t.Fatalf("SIWC refresh: count=%d err=%v", calls.Load(), errRefresh)
	}
	for _, reason := range []string{RefreshReasonScheduled, RefreshReasonForced, RefreshReasonUnauthorizedRecovery, RefreshReasonProactiveExpiry, "bad"} {
		if got := RefreshReasonFromContext(WithRefreshReason(t.Context(), " "+reason+" ")); got != strings.TrimSpace(reason) && reason != "bad" || reason == "bad" && got != "" {
			t.Fatalf("invalid reason normalization: %q", got)
		}
	}
}

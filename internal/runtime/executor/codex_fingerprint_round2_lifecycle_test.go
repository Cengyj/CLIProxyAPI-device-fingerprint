package executor

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type round2FingerprintVerifyExecutor struct {
	*CodexExecutor
	fallback bool
	refresh  atomic.Int32
}

func (e *round2FingerprintVerifyExecutor) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req core.Request, opts core.Options) (*core.StreamResult, error) {
	if e.fallback {
		return nil, statusErr{code: http.StatusNotImplemented, msg: "synthetic executor stream fallback"}
	}
	return e.CodexExecutor.ExecuteStream(ctx, auth, req, opts)
}

func (e *round2FingerprintVerifyExecutor) Refresh(_ context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	e.refresh.Add(1)
	updated := auth.Clone()
	updated.Metadata["access_token"] = "synthetic-refreshed-access"
	updated.Metadata["refresh_token"] = "synthetic-refreshed-refresh"
	updated.Metadata["expired"] = time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(auth.Metadata, updated.Metadata, true, false)
	return updated, nil
}

func TestCodexFingerprintRound2VerifyInferenceRefreshRetainsLogicalTurn(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, fallback := range []bool{false, true} {
			name := string(mode) + "/stream"
			if fallback {
				name = string(mode) + "/fallback"
			}
			t.Run(name, func(t *testing.T) {
				captures := make(chan fingerprintRequestCapture, 3)
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, errRead := io.ReadAll(r.Body)
					if errRead != nil {
						t.Error(errRead)
						return
					}
					captures <- fingerprintRequestCapture{r.Header.Clone(), body}
					if requests.Add(1) == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = io.WriteString(w, `{"error":{"message":"synthetic expired access token","type":"authentication_error","code":"invalid_token"}}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"synthetic-verified\",\"status\":\"completed\",\"output\":[]}}\n\n")
				}))
				defer server.Close()
				cfg := fingerprintWebsocketConfig(mode)
				cfg.Payload.Replace = []config.PayloadReplaceRule{{Models: []config.PayloadModelRule{{Name: "*"}}, Target: config.PayloadReplaceTarget{Role: "user", Positions: []int{1}}, Replacements: []config.PayloadReplacement{{"ping": "ping!"}}}}
				exec := &round2FingerprintVerifyExecutor{CodexExecutor: NewCodexExecutor(cfg), fallback: fallback}
				manager := cliproxyauth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				manager.RegisterExecutor(exec)
				auth := fingerprintExecutorAuth(server.URL)
				auth.ID = t.Name()
				auth.Metadata["refresh_token"] = "synthetic-refresh"
				auth.Metadata["expired"] = time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
				if _, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), auth); errRegister != nil {
					t.Fatal(errRegister)
				}
				registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: "gpt-6-astra"}})
				defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
				for range 2 {
					verified, errVerify := manager.VerifyInference(t.Context(), auth.ID, "gpt-6-astra")
					if errVerify != nil || verified == nil || !verified.InferenceVerified {
						t.Fatalf("verification did not complete after synthetic refresh: %v", errVerify)
					}
				}
				if requests.Load() != 3 || exec.refresh.Load() != 1 {
					t.Fatalf("unexpected verification attempts=%d refreshes=%d", requests.Load(), exec.refresh.Load())
				}
				first, retry, independent := <-captures, <-captures, <-captures
				firstTurn := ojson.GetBytes(first.body, "client_metadata.turn_id").String()
				retryTurn := ojson.GetBytes(retry.body, "client_metadata.turn_id").String()
				if firstTurn == "" || retryTurn != firstTurn || ojson.GetBytes(independent.body, "client_metadata.turn_id").String() == firstTurn {
					t.Fatalf("verification retry lost its logical turn: first=%s retry=%s", firstTurn, retryTurn)
				}
				for _, got := range []fingerprintRequestCapture{first, retry, independent} {
					if ojson.GetBytes(got.body, "input.0.content.0.text").String() != "ping!" || got.headers.Get("X-Codex-Installation-Id") == "" {
						t.Fatal("verification repeated payload replacement or omitted fingerprint headers")
					}
				}
			})
		}
	}
}

func TestCodexFingerprintRound2ManagerReprepareRetainsOriginalHeaders(t *testing.T) {
	for _, target := range []string{"same", "different", "off", "api-key", "siwc"} {
		t.Run(target, func(t *testing.T) {
			server, captures := fingerprintArbitraryServer(t)
			defer server.Close()
			cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
			manager := cliproxyauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			manager.RegisterExecutor(NewCodexExecutor(cfg))
			first := fingerprintExecutorAuth(server.URL)
			first.ID = t.Name()
			if target == "siwc" {
				first.Metadata["use_siwc"] = true
				first.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
			}
			first, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), first)
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			body := []byte("opaque\x00business contract")
			headers := http.Header{"User-Agent": {"compat-client/1.0"}, "Session-Id": {"source-session"}, "Thread-Id": {"source-thread"}, "X-Codex-Turn-Metadata": {`{"turn_id":"source-turn","unknown":"keep"}`}}
			originalCtx, cancelOriginal := context.WithCancel(t.Context())
			request, errRequest := manager.NewHttpRequest(originalCtx, first, http.MethodPost, server.URL+"/opaque", body, headers)
			if errRequest != nil {
				t.Fatal(errRequest)
			}
			cancelOriginal()
			initial := helps.CodexFingerprintFromContext(request.Context())
			next := first.Clone()
			switch target {
			case "different":
				next.ID += "/other"
				next.Metadata["codex_fingerprint"].(map[string]any)["seed"] = "12345678-1234-4234-9234-123456789abc"
			case "off":
				next.ID += "/off"
				next.Metadata["codex_fingerprint"].(map[string]any)["mode"] = "off"
			case "api-key":
				next.Attributes[cliproxyauth.AttributeAuthKind] = cliproxyauth.AuthKindAPIKey
				next.Attributes[cliproxyauth.AttributeAPIKey] = "synthetic-api-key"
			}
			// A new caller context supplies cancellation without discarding the
			// request's original business headers or its unsent turn ownership.
			type callerValueKey struct{}
			freshCtx, cancel := context.WithCancel(context.WithValue(t.Context(), callerValueKey{}, "fresh-caller"))
			defer cancel()
			if errPrepare := manager.PrepareHttpRequest(freshCtx, next, request); errPrepare != nil {
				t.Fatal(errPrepare)
			}
			if request.Context().Err() != nil || request.Context().Value(callerValueKey{}) != "fresh-caller" {
				t.Fatal("repreparation inherited cancellation or values from the old request context")
			}
			if target == "off" || target == "api-key" {
				if request.Header.Get("X-Codex-Installation-Id") != "" || request.Header.Get("Session-Id") != "source-session" || request.Header.Get("Thread-Id") != "source-thread" || request.Header.Get("User-Agent") != "compat-client/1.0" {
					t.Fatal("manager reprepare leaked the previous credential's fingerprint into a disabled path")
				}
			} else {
				snapshot := helps.CodexFingerprintFromContext(request.Context())
				if snapshot == nil || snapshot.Source.Session != "source-session" || snapshot.Source.Thread != "source-thread" {
					t.Fatal("manager reprepare treated rewritten identity as original sources")
				}
				if target != "different" && snapshot.Turn != initial.Turn {
					t.Fatal("manager reprepare rerolled an unsent logical turn")
				}
				if target == "siwc" && request.Header.Get("Authorization") != "Bearer synthetic-siwc" {
					t.Fatal("manager reprepare let the profile change the SIWC credential partition")
				}
			}
			response, errSend := manager.HttpRequest(freshCtx, next, request)
			if errSend != nil {
				t.Fatal(errSend)
			}
			closeFingerprintHTTPResponse(t, response)
			if got := <-captures; !bytes.Equal(got.body, body) {
				t.Fatal("arbitrary preparation changed the opaque body")
			}
		})
	}
}

func TestCodexFingerprintRound2ManagerReprepareFreshExecutionAdoptsOff(t *testing.T) {
	server, captures := fingerprintArbitraryServer(t)
	defer server.Close()
	cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(NewCodexAutoExecutor(cfg))
	auth := fingerprintExecutorAuth(server.URL)
	registered, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), auth)
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	request, errRequest := manager.NewHttpRequest(t.Context(), registered, http.MethodGet, server.URL+"/opaque", nil, http.Header{"Session-Id": {"source-session"}, "Thread-Id": {"source-thread"}})
	if errRequest != nil {
		t.Fatal(errRequest)
	}
	first := helps.CodexFingerprintFromContext(request.Context())
	negative := registered.Clone()
	negative.Metadata["codex_fingerprint"].(map[string]any)["mode"] = "off"
	if errPrepare := manager.PrepareHttpRequest(t.Context(), negative, request); errPrepare != nil {
		t.Fatal(errPrepare)
	}
	if current := helps.CodexFingerprintFromContext(request.Context()); current == nil || current.Turn != first.Turn {
		t.Fatal("configuration update changed an already prepared active turn")
	}
	response, errSend := manager.HttpRequest(request.Context(), negative, request)
	if errSend != nil {
		t.Fatal(errSend)
	}
	closeFingerprintHTTPResponse(t, response)
	<-captures
	// A fresh external context after sending defines a new execution.
	freshCtx, cancel := context.WithCancel(t.Context())
	if errPrepare := manager.PrepareHttpRequest(freshCtx, negative, request); errPrepare != nil {
		t.Fatal(errPrepare)
	}
	if helps.CodexFingerprintFromContext(request.Context()) != nil || request.Header.Get("X-Codex-Installation-Id") != "" || request.Header.Get("Session-Id") != "source-session" || request.Header.Get("Thread-Id") != "source-thread" {
		t.Fatal("fresh disabled execution retained the previous active fingerprint")
	}
	cancel()
	if request.Context().Err() != context.Canceled {
		t.Fatal("fresh caller cancellation was lost during context inheritance")
	}
}

func TestCodexFingerprintRound2VerifyInferenceOwnsIsolatedOperation(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, parentOperation := range []bool{false, true} {
			name := string(mode) + "/fresh-caller"
			if parentOperation {
				name = string(mode) + "/existing-caller-operation"
			}
			t.Run(name, func(t *testing.T) {
				captures := make(chan fingerprintRequestCapture, 2)
				server := fingerprintCaptureServer(t, captures)
				defer server.Close()
				cfg := fingerprintWebsocketConfig(mode)
				manager := cliproxyauth.NewManager(nil, nil, nil)
				manager.SetConfig(cfg)
				manager.RegisterExecutor(NewCodexExecutor(cfg))
				auth := fingerprintExecutorAuth(server.URL)
				auth.ID = t.Name()
				registered, errRegister := manager.Register(cliproxyauth.WithSkipPersist(t.Context()), auth)
				if errRegister != nil {
					t.Fatal(errRegister)
				}
				registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: "gpt-6-astra"}})
				defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)
				caller := t.Context()
				parentTurn := ""
				if parentOperation {
					var errParent error
					caller = core.WithCodexFingerprintOperation(caller, &core.CodexFingerprintOperation{})
					caller, errParent = helps.PrepareCodexFingerprint(caller, cfg, registered, core.Request{Payload: []byte(`{"input":"separate business operation"}`)}, core.Options{})
					if errParent != nil {
						t.Fatal(errParent)
					}
					parentTurn = helps.CodexFingerprintFromContext(caller).Turn
				}
				for range 2 {
					if _, errVerify := manager.VerifyInference(caller, auth.ID, "gpt-6-astra"); errVerify != nil {
						t.Fatal(errVerify)
					}
				}
				first, second := <-captures, <-captures
				firstTurn := ojson.GetBytes(first.body, "client_metadata.turn_id").String()
				secondTurn := ojson.GetBytes(second.body, "client_metadata.turn_id").String()
				if firstTurn == "" || firstTurn == secondTurn || firstTurn == parentTurn || secondTurn == parentTurn {
					t.Fatal("independent verification probes inherited an existing logical turn")
				}
				firstThread := ojson.GetBytes(first.body, "client_metadata.thread_id").String()
				secondThread := ojson.GetBytes(second.body, "client_metadata.thread_id").String()
				if mode == config.CodexFingerprintSession && firstThread == secondThread {
					t.Fatal("session mode ignored the probe's explicitly isolated logical session")
				}
				if mode == config.CodexFingerprintFull && firstThread != secondThread {
					t.Fatal("full mode failed to converge independent probe threads")
				}
			})
		}
	}
}

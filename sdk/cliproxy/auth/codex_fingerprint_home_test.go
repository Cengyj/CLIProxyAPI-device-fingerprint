package auth

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executionregistry"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type fingerprintHomeDispatcher struct {
	provider string
	metadata map[string]any
	apiKey   bool
}

func (*fingerprintHomeDispatcher) HeartbeatOK() bool       { return true }
func (*fingerprintHomeDispatcher) AbortAmbiguousDispatch() {}
func (d *fingerprintHomeDispatcher) RPopAuth(ctx context.Context, model, session string, headers http.Header, count int) ([]byte, error) {
	return d.RPopAuthWithConstraints(ctx, model, session, headers, count, nil, "")
}
func (d *fingerprintHomeDispatcher) RPopAuthWithConstraints(_ context.Context, _, _ string, _ http.Header, _ int, excluded []string, pinned string) ([]byte, error) {
	for _, id := range []string{"credential-a", "credential-b"} {
		if slices.Contains(excluded, id) || (pinned != "" && pinned != id) {
			continue
		}
		attributes := map[string]string{AttributeSourceBackend: AuthSourceMemory}
		if d.apiKey {
			attributes[AttributeAPIKey] = "synthetic-key"
			attributes[AttributeAuthKind] = AuthKindAPIKey
		}
		return json.Marshal(homeAuthDispatchResponse{Auth: Auth{ID: id, Provider: d.provider, Status: StatusActive, Metadata: d.metadata, Attributes: attributes}})
	}
	return nil, home.ErrAuthNotFound
}

type fingerprintHomeAttempt struct {
	authID    string
	operation *core.CodexFingerprintOperation
	marker    string
}

type fingerprintHomeExecutor struct {
	provider string
	mu       sync.Mutex
	attempts []fingerprintHomeAttempt
}

func (e *fingerprintHomeExecutor) Identifier() string { return e.provider }
func (e *fingerprintHomeExecutor) record(ctx context.Context, auth *Auth) {
	e.mu.Lock()
	defer e.mu.Unlock()
	operation := core.CodexFingerprintOperationFromContext(ctx)
	marker := ""
	if operation != nil {
		value, errCreate := operation.LoadOrCreate(auth.ID, func() (any, error) { return fmt.Sprintf("turn-%d", len(e.attempts)), nil })
		if errCreate == nil {
			marker, _ = value.(string)
		}
	}
	e.attempts = append(e.attempts, fingerprintHomeAttempt{auth.ID, operation, marker})
}
func (e *fingerprintHomeExecutor) Execute(ctx context.Context, auth *Auth, _ core.Request, _ core.Options) (core.Response, error) {
	e.record(ctx, auth)
	core.MarkUpstreamAttempt(ctx)
	return core.Response{}, &Error{HTTPStatus: http.StatusBadGateway, Message: "synthetic upstream unavailable"}
}
func (e *fingerprintHomeExecutor) ExecuteStream(ctx context.Context, auth *Auth, _ core.Request, _ core.Options) (*core.StreamResult, error) {
	e.record(ctx, auth)
	core.MarkUpstreamAttempt(ctx)
	return nil, &Error{HTTPStatus: http.StatusBadGateway, Message: "synthetic upstream unavailable"}
}
func (e *fingerprintHomeExecutor) CountTokens(ctx context.Context, auth *Auth, _ core.Request, _ core.Options) (core.Response, error) {
	e.record(ctx, auth)
	return core.Response{Payload: []byte(`{"input_tokens":1}`)}, nil
}
func (*fingerprintHomeExecutor) Refresh(context.Context, *Auth) (*Auth, error) { return nil, nil }
func (*fingerprintHomeExecutor) HttpRequest(context.Context, *Auth, *http.Request) (*http.Response, error) {
	return nil, nil
}

func TestCodexFingerprintHomeRetryOperationLifetimeAndNegativeControls(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name     string
			mode     config.CodexFingerprintMode
			provider string
			apiKey   bool
		}{
			{"enabled", config.CodexFingerprintFull, "codex", false},
			{"off", config.CodexFingerprintOff, "codex", false},
			{"apikey", config.CodexFingerprintFull, "codex", true},
			{"other_provider", config.CodexFingerprintFull, "claude", false},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				metadata := map[string]any{"access_token": "synthetic-access", "codex_fingerprint": map[string]any{"seed": codexFingerprintSDKSeed, "algorithm_version": 1}}
				dispatcher := &fingerprintHomeDispatcher{provider: tc.provider, metadata: metadata, apiKey: tc.apiKey}
				executor := &fingerprintHomeExecutor{provider: tc.provider}
				manager := NewManager(nil, nil, nil)
				manager.SetConfig(&config.Config{Home: config.HomeConfig{Enabled: true}, Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: tc.mode}}})
				manager.SetRetryConfig(1, 0, 2)
				manager.PublishHomeDispatch(dispatcher, executionregistry.New(), 1)
				manager.RegisterExecutor(executor)
				if stream {
					if _, errExecute := manager.ExecuteStream(t.Context(), []string{tc.provider}, core.Request{Model: "synthetic-model"}, core.Options{}); errExecute == nil {
						t.Fatal("synthetic failure unexpectedly succeeded")
					}
				} else if _, errExecute := manager.Execute(t.Context(), []string{tc.provider}, core.Request{Model: "synthetic-model"}, core.Options{}); errExecute == nil {
					t.Fatal("synthetic failure unexpectedly succeeded")
				}
				if len(executor.attempts) < 4 {
					t.Fatalf("did not execute credential retry rounds: %d attempts", len(executor.attempts))
				}
				enabled := tc.mode.Capabilities().Enabled && tc.provider == "codex" && !tc.apiKey
				markers := make(map[string]string)
				counts := make(map[string]int)
				var shared *core.CodexFingerprintOperation
				for _, attempt := range executor.attempts {
					counts[attempt.authID]++
					if (attempt.operation != nil) != enabled {
						t.Fatal("Home mode gate allocated or omitted fingerprint operation")
					}
					if !enabled {
						continue
					}
					if shared == nil {
						shared = attempt.operation
					}
					if attempt.operation != shared {
						t.Fatal("Home redispatch or transport retry replaced the logical operation")
					}
					if marker, exists := markers[attempt.authID]; exists && marker != attempt.marker {
						t.Fatal("same credential retries changed turn snapshot")
					}
					markers[attempt.authID] = attempt.marker
				}
				if counts["credential-a"] < 2 || counts["credential-b"] < 2 {
					t.Fatal("test did not redispatch both credentials")
				}
				if enabled && markers["credential-a"] == markers["credential-b"] {
					t.Fatal("different credentials shared turn snapshot")
				}
			})
		}
	}
}

func TestCodexFingerprintHomeCountTokensDoesNotAllocateIdentity(t *testing.T) {
	dispatcher := &fingerprintHomeDispatcher{provider: "codex", metadata: map[string]any{"access_token": "synthetic-access"}}
	executor := &fingerprintHomeExecutor{provider: "codex"}
	manager := NewManager(nil, nil, nil)
	manager.SetConfig(&config.Config{Home: config.HomeConfig{Enabled: true}, Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintFull}}})
	manager.PublishHomeDispatch(dispatcher, executionregistry.New(), 1)
	manager.RegisterExecutor(executor)
	if _, errCount := manager.ExecuteCount(t.Context(), []string{"codex"}, core.Request{Model: "synthetic-model"}, core.Options{}); errCount != nil {
		t.Fatal(errCount)
	}
	if len(executor.attempts) != 1 || executor.attempts[0].operation != nil {
		t.Fatal("Home token counting allocated an operation or initialized missing seed")
	}
}

func TestCodexFingerprintHomeOwnerDoesNotEnableContinuityPolicy(t *testing.T) {
	owner := &continuitySession{}
	ctx := bindCodexFingerprintContinuityOwner(t.Context(), owner)
	if continuitySessionFromContext(ctx) != nil {
		t.Fatal("fingerprint ownership changed the pre-existing continuity-policy context")
	}
	manager := NewManager(nil, nil, nil)
	auth := codexFingerprintSDKAuth("")
	if got := manager.withCodexFingerprintExecution(ctx, auth); got != ctx || owner.fingerprintOperation != nil {
		t.Fatal("off allocated fingerprint ownership state")
	}
	manager.SetConfig(&config.Config{Codex: config.CodexConfig{Fingerprint: config.CodexFingerprintConfig{Mode: config.CodexFingerprintSession}}})
	first := manager.withCodexFingerprintExecution(ctx, auth)
	second := manager.withCodexFingerprintExecution(ctx, auth)
	if core.CodexFingerprintOperationFromContext(first) == nil || core.CodexFingerprintOperationFromContext(first) != core.CodexFingerprintOperationFromContext(second) {
		t.Fatal("existing Home execution owner did not retain lazy operation")
	}
	if continuitySessionFromContext(first) != nil {
		t.Fatal("enabled fingerprint ownership changed continuity policy")
	}
}

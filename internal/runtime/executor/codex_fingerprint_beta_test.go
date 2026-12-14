package executor

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const betaFeatures = "X-Codex-Beta-Features"
const betaMerged = "alpha,shared,beta,gamma"

func betaClientHeaders(mixed bool) http.Header {
	h := http.Header{"Session-Id": {"client-session"}, "Thread-Id": {"client-thread"}}
	h.Add(betaFeatures, "alpha, shared")
	h.Add(betaFeatures, "beta")
	if mixed {
		h["x-codex-beta-features"] = []string{"gamma, shared"}
	} else {
		h.Add(betaFeatures, "gamma, shared")
	}
	return h
}

func betaWebsocketTurn(t *testing.T, exec *CodexWebsocketsExecutor, auth *cliproxyauth.Auth, captures <-chan fingerprintWebsocketCapture, h http.Header, stream bool, previous string, trigger bool) fingerprintWebsocketCapture {
	t.Helper()
	ctx := core.WithDownstreamWebsocket(t.Context())
	body := ojson.NewDocString(`{"model":"gpt-6-astra","input":[]}`)
	if previous != "" {
		ctx = core.WithRequiredUpstreamWebsocket(ctx)
		if err := body.Set("previous_response_id", previous); err != nil {
			t.Fatal(err)
		}
	}
	if trigger {
		if err := body.SetRaw("input", `[{"type":"compaction_trigger"}]`); err != nil {
			t.Fatal(err)
		}
	}
	opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, Headers: h.Clone(), Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
	req := core.Request{Model: "gpt-6-astra", Payload: body.Bytes(), Metadata: opts.Metadata}
	var terminal []string
	if stream {
		result, err := exec.ExecuteStream(ctx, auth, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		for chunk := range result.Chunks {
			if chunk.Err != nil {
				t.Fatal(chunk.Err)
			}
			for line := range bytes.SplitSeq(chunk.Payload, []byte("\n")) {
				frame := ojson.ParseBytes(bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:"))))
				if frame.Get("type").Str == "response.completed" {
					terminal = append(terminal, frame.Get("response.id").Str)
				}
			}
		}
	} else {
		result, err := exec.Execute(ctx, auth, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		terminal = append(terminal, ojson.GetBytes(result.Payload, "id").Str)
	}
	wire := <-captures
	if !reflect.DeepEqual(opts.Headers, h) {
		t.Fatal("modified SDK headers")
	}
	if !slices.Equal(terminal, []string{wire.responseID}) || ojson.GetBytes(wire.body, "previous_response_id").Str != previous {
		t.Fatalf("wrong terminal or parent: got %v, want %s (parent %q)", terminal, wire.responseID, previous)
	}
	t.Logf("connection=%d features=%q response=%s delivered=%s parent=%q", wire.connection, wire.headers.Values(betaFeatures), wire.responseID, terminal[0], previous)
	return wire
}

func TestCodexFingerprintBetaWebsocketReuse(t *testing.T) {
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintOff, config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		for _, profile := range []string{"isolated-v2", "legacy-v1"} {
			for _, stream := range []bool{false, true} {
				for _, mixed := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/stream=%t/mixed=%t", mode, profile, stream, mixed), func(t *testing.T) {
						server, captures := fingerprintWebsocketServer(t)
						defer server.Close()
						exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(mode))
						exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
						defer exec.CloseExecutionSession(t.Name())
						auth := fingerprintExecutorAuth(server.URL)
						auth.Metadata["codex_fingerprint"].(map[string]any)["identity_profile"] = profile
						h := betaClientHeaders(mixed)
						var first []string
						var upgrades int32
						wrong := 0
						for i := range 64 {
							got := betaWebsocketTurn(t, exec, auth, captures, h, stream, "", false)
							if got.responseID != fmt.Sprintf("response_%d", i+1) {
								t.Fatalf("unexpected delivery %s", got.responseID)
							}
							upgrades = got.connection
							features := got.headers.Values(betaFeatures)
							if i == 0 {
								first = features
							}
							if !slices.Equal(first, features) || mode != config.CodexFingerprintOff && profile == "isolated-v2" && !slices.Equal(features, []string{betaMerged}) {
								wrong++
							}
						}
						t.Logf("upgrades=%d reuse=%d delivered=64 inconsistent=%d", upgrades, 64-upgrades, wrong)
						if upgrades != 1 || wrong != 0 || len(captures) != 0 {
							t.Error("unchanged capabilities must reuse one handshake")
						}
					})
				}
			}
		}
	}
}

func TestCodexFingerprintBetaWebsocketRenegotiate(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			server, captures := fingerprintWebsocketServer(t)
			defer server.Close()
			exec := NewCodexWebsocketsExecutor(fingerprintWebsocketConfig(config.CodexFingerprintSession))
			exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
			defer exec.CloseExecutionSession(t.Name())
			auth := isolationAuth(server.URL)
			h := betaClientHeaders(false)
			turn := func(previous string, trigger bool, wantConn int32, want string) string {
				t.Helper()
				got := betaWebsocketTurn(t, exec, auth, captures, h, stream, previous, trigger)
				if got.connection != wantConn || !slices.Equal(got.headers.Values(betaFeatures), []string{want}) {
					t.Errorf("want connection %d with %q", wantConn, want)
				}
				return got.responseID
			}
			parent := turn("", false, 1, betaMerged)
			h.Add(betaFeatures, "opt")
			turn(parent, false, 1, betaMerged)
			turn("", false, 2, betaMerged+",opt")
			h[betaFeatures] = []string{"beta", "alpha, shared", "gamma, shared"}
			turn("", false, 3, "beta,alpha,shared,gamma")
			h = betaClientHeaders(false)
			turn("", false, 4, betaMerged)
			turn("", true, 5, betaMerged+",remote_compaction_v2")
			auth.Attributes["header:"+betaFeatures] = "explicit"
			turn("", true, 6, "explicit")
			h = betaClientHeaders(true)
			turn("", false, 6, "explicit")
		})
	}
}

func TestCodexFingerprintBetaHTTPInput(t *testing.T) {
	raw := "POST /v1/responses HTTP/1.1\r\nHost: localhost\r\nX-Codex-Beta-Features: alpha, shared\r\nX-Codex-Beta-Features: beta\r\nx-codex-beta-features: gamma, shared\r\n\r\n"
	incoming, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = incoming.Body.Close() }()
	if !reflect.DeepEqual(incoming.Header, http.Header{betaFeatures: {"alpha, shared", "beta", "gamma, shared"}}) {
		t.Fatalf("unexpected normalized input %v", incoming.Header)
	}
	for _, stream := range []bool{false, true} {
		captures := make(chan fingerprintRequestCapture, 1)
		server := fingerprintCaptureServer(t, captures)
		defer server.Close()
		exec := NewCodexExecutor(fingerprintWebsocketConfig(config.CodexFingerprintSession))
		auth := isolationAuth(server.URL)
		for _, h := range []http.Header{incoming.Header, betaClientHeaders(false), betaClientHeaders(true)} {
			opts := core.Options{Headers: h.Clone(), SourceFormat: sdktranslator.FormatOpenAIResponse}
			req := core.Request{Model: "gpt-6-astra", Payload: []byte(`{"input":[]}`)}
			isolationPathExecute(t, t.Context(), exec, auth, req, opts, stream)
			got := (<-captures).headers.Values(betaFeatures)
			t.Logf("stream=%t features=%q", stream, got)
			if !slices.Equal(got, []string{betaMerged}) || !reflect.DeepEqual(opts.Headers, h) {
				t.Errorf("beta header changed: %v", got)
			}
		}
	}
}

func TestCodexFingerprintBetaHeaderOrder(t *testing.T) {
	const model = "codex-beta-operator"
	const meta = "X-Codex-Turn-Metadata"
	reg := registry.GetGlobalRegistry()
	for _, duplicate := range []bool{false, true} {
		name := fmt.Sprintf("%s-%t", model, duplicate)
		overrides := map[string]string{betaFeatures: "model", "User-Agent": "operator (Mac OS)", "Session-Id": ""}
		if duplicate {
			// The pre-projection model header participates in validation.
			overrides[meta] = `{"thread_id":"one","thread_id":"two"}`
		}
		reg.RegisterClient(name, "codex", []*registry.ModelInfo{{ID: name, Config: &registry.ModelConfig{OverrideHeader: overrides}}})
		t.Cleanup(func() { reg.UnregisterClient(name) })
		for _, stream := range []bool{false, true} {
			for _, ws := range []bool{false, true} {
				t.Run(fmt.Sprintf("duplicate=%t/ws=%t/stream=%t", duplicate, ws, stream), func(t *testing.T) {
					cfg := fingerprintWebsocketConfig(config.CodexFingerprintSession)
					models := []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}
					cfg.Payload.Override = []config.PayloadRule{{Models: models, Params: map[string]any{"audit.-1": "once"}}}
					cfg.Payload.Filter = []config.PayloadFilterRule{{Models: models, Params: []string{"client_metadata", "prompt_cache_key"}}}
					body := []byte(`{"input":[],"prompt_cache_key":"remove"}`)
					req := core.Request{Model: name, Payload: body}
					opts := core.Options{Headers: betaClientHeaders(true), SourceFormat: sdktranslator.FormatOpenAIResponse, ResponseFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body}
					auth := isolationAuth("")
					auth.Attributes["header:"+betaFeatures] = "credential"
					auth.Attributes["header:X-Extra"] = "preserve"
					var got fingerprintRequestCapture
					var err error
					ctx := t.Context()
					var executor coreTestBetaExecutor
					if ws {
						server, captures := fingerprintWebsocketServer(t)
						defer server.Close()
						auth.Attributes["base_url"] = server.URL
						ctx = core.WithDownstreamWebsocket(ctx)
						exec := NewCodexWebsocketsExecutor(cfg)
						exec.store = &codexWebsocketSessionStore{sessions: make(map[string]*codexWebsocketSession)}
						executor = exec
						defer func() {
							if duplicate && len(captures) > 0 {
								t.Error("sent invalid model metadata")
							}
						}()
						read := func() fingerprintRequestCapture {
							wire := <-captures
							return fingerprintRequestCapture{wire.headers, wire.body}
						}
						got, err = betaExecuteCapture(ctx, executor, auth, req, opts, stream, read)
					} else {
						captures := make(chan fingerprintRequestCapture, 1)
						server := fingerprintCaptureServer(t, captures)
						defer server.Close()
						auth.Attributes["base_url"] = server.URL
						got, err = betaExecuteCapture(ctx, NewCodexExecutor(cfg), auth, req, opts, stream, func() fingerprintRequestCapture { return <-captures })
						if duplicate && len(captures) > 0 {
							t.Error("sent invalid model metadata")
						}
					}
					if duplicate {
						if err == nil || !strings.Contains(err.Error(), "duplicate") {
							t.Fatalf("missing duplicate check: %v", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got.headers.Values(betaFeatures), []string{"model"}) || got.headers.Get("X-Extra") != "preserve" || got.headers.Get("User-Agent") != "operator (Mac OS)" || got.headers.Get("Session-Id") != "" {
						t.Error("lost operator priority")
					}
					if ojson.GetBytes(got.body, "audit").Raw != `["once"]` || ojson.GetBytes(got.body, "client_metadata").Exists() || ojson.GetBytes(got.body, "prompt_cache_key").Exists() {
						t.Error("payload rules repeated or overwritten")
					}
				})
			}
		}
	}
}

type coreTestBetaExecutor interface {
	Execute(context.Context, *cliproxyauth.Auth, core.Request, core.Options) (core.Response, error)
	ExecuteStream(context.Context, *cliproxyauth.Auth, core.Request, core.Options) (*core.StreamResult, error)
}

func betaExecuteCapture(ctx context.Context, exec coreTestBetaExecutor, auth *cliproxyauth.Auth, req core.Request, opts core.Options, stream bool, read func() fingerprintRequestCapture) (fingerprintRequestCapture, error) {
	if stream {
		res, err := exec.ExecuteStream(ctx, auth, req, opts)
		if err != nil {
			return fingerprintRequestCapture{}, err
		}
		for c := range res.Chunks {
			if c.Err != nil {
				return fingerprintRequestCapture{}, c.Err
			}
		}
	} else if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
		return fingerprintRequestCapture{}, err
	}
	return read(), nil
}

package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexResponsesOutboundTurnReceiver(t *testing.T) {
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			peer, received := fingerprintHTTPServer(t, false)
			auth := fingerprintHTTPAuth(peer.URL)
			auth.Metadata["plan_type"] = "team"
			auth.Metadata["chatgpt_user_id"] = "member-a"
			exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: mode}})
			headers := http.Header{"Session-Id": {"header-root"}, "Session_id": {"underscore-root"}, "X-Client-Request-Id": {"client-request"}, "X-Codex-Turn-Metadata": {`{"turn_id":"old","turn_started_at_unix_ms":42,"n":9007199254740993}`, `{}`}}
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: headers, Metadata: map[string]any{core.CallerScopeMetadataKey: "caller"}}
			raw := []byte(`{"input":"hello","prompt_cache_key":"root","client_metadata":{"session_id":"root","turn_id":"repeated","x-codex-turn-metadata":"{\"turn_id\":\"old\",\"turn_started_at_unix_ms\":42,\"n\":9007199254740993}","turn-id":"similar","n":9007199254740993}}`)
			public := mode == "session" || mode == "full"
			var lastTurn, lastThread string
			for i := range 3 {
				if i == 2 {
					headers.Del("X-Client-Request-Id")
					headers.Del("X-Codex-Turn-Metadata")
					raw = []byte(`{"input":"new","prompt_cache_key":"root","client_metadata":{"session_id":"root","turn-id":"similar","n":9007199254740993}}`)
				}
				before, beforeHeaders := bytes.Clone(raw), headers.Clone()
				start := time.Now().UnixMilli()
				fingerprintRunHTTP(t, t.Context(), exec, auth, core.Request{Model: "gpt-5.4", Payload: raw}, opts, i == 1)
				r := <-received
				if !bytes.Equal(raw, before) || !reflect.DeepEqual(headers, beforeHeaders) {
					t.Fatal("outbound writes reached the caller")
				}
				body := ojson.ParseBytes(r.body)
				meta := body.Get("client_metadata")
				turn, session, thread := meta.Get("turn_id").Str, meta.Get("session_id").Str, r.headers.Get("Thread-Id")
				cache, request := body.Get("prompt_cache_key").Str, r.headers.Get("X-Client-Request-Id")
				if meta.Get("turn-id").Str != "similar" || meta.Get("n").Raw != "9007199254740993" {
					t.Error("unknown metadata changed")
				}
				if !public {
					wantRequest := headers.Values("X-Client-Request-Id")
					if mode == "device" {
						wantRequest = nil
					}
					if cache != "root" || !reflect.DeepEqual(r.headers.Values("X-Client-Request-Id"), wantRequest) || turn != ojson.GetBytes(raw, "client_metadata.turn_id").Str {
						t.Errorf("mode %s changed input request, turn or cache", mode)
					}
					continue
				}
				if request != thread || thread == "" || r.headers.Get("X-Codex-Window-Id") != thread+":0" || meta.Get("thread_id").Str != thread || (i > 0 && thread != lastThread) {
					t.Errorf("bad thread/request/window relation: thread=%q request=%q", thread, request)
				}
				if cache != session || session == "root" || r.headers.Get("Session-Id") != session || r.headers.Get("Session_id") != session || (mode == "full" && thread != session) {
					t.Errorf("bad original cache/session relation: cache=%q session=%q", cache, session)
				}
				id, err := uuid.Parse(turn)
				if err != nil || id.Version() != 7 || turn == lastTurn {
					t.Errorf("new logical turn got %q after %q", turn, lastTurn)
				}
				if i < 2 {
					bodyTurn := ojson.Parse(meta.Get("x-codex-turn-metadata").Str)
					startMS := bodyTurn.Get("turn_started_at_unix_ms").Int()
					if bodyTurn.Get("turn_id").Str != turn || startMS < start || startMS > time.Now().UnixMilli() || bodyTurn.Get("n").Raw != "9007199254740993" {
						t.Errorf("nested body turn = %s", bodyTurn.Raw)
					}
					values := r.headers.Values("X-Codex-Turn-Metadata")
					if len(values) != 2 || ojson.Get(values[0], "n").Raw != "9007199254740993" {
						t.Errorf("nested headers lost order/precision: %q", values)
					}
					for _, rawHeader := range values {
						inner := ojson.Parse(rawHeader)
						if inner.Get("turn_id").Str != turn || inner.Get("turn_started_at_unix_ms").Int() != startMS || inner.Get("session_id").Str != session || inner.Get("thread_id").Str != thread {
							t.Errorf("nested header inconsistent: %s", rawHeader)
						}
					}
				} else if meta.Get("x-codex-turn-metadata").Exists() || r.headers.Get("X-Codex-Turn-Metadata") != "" {
					t.Error("created missing nested turn carrier")
				}
				lastTurn, lastThread = turn, thread
			}
		})
	}
}

func TestCodexResponsesCacheRequiresOriginalEvidence(t *testing.T) {
	peer, received := fingerprintHTTPServer(t, false)
	auth := fingerprintHTTPAuth(peer.URL)
	auth.Metadata["plan_type"] = "plus"
	exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}})
	for _, tc := range []struct {
		name, original, candidate, baseline string
		match                               bool
	}{
		{"exact", `"prompt_cache_key":"r","client_metadata":{"session_id":"r"}`, "", "r", true},
		{"matching padded strings", `"prompt_cache_key":" r ","client_metadata":{"session_id":" r "}`, "", " r ", true},
		{"different padding", `"prompt_cache_key":"r","client_metadata":{"session_id":" r "}`, "", "r", false},
		{"blank", `"prompt_cache_key":"  ","client_metadata":{"session_id":"  "}`, "", "  ", false},
		{"empty", `"prompt_cache_key":"","client_metadata":{"session_id":""}`, "", "", false},
		{"independent", `"prompt_cache_key":"custom","client_metadata":{"session_id":"r"}`, "", "custom", false},
		{"header only", `"prompt_cache_key":"r"`, "", "r", false},
		{"nested only", `"prompt_cache_key":"r","client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"r\"}"}`, "", "r", false},
		{"numbers", `"prompt_cache_key":123,"client_metadata":{"session_id":123}`, "", "123", false},
		{"non-string session", `"prompt_cache_key":"123","client_metadata":{"session_id":123}`, "", "123", false},
		{"array session", `"prompt_cache_key":"r","client_metadata":{"session_id":["r"]}`, "", "r", false},
		{"duplicate cache", `"prompt_cache_key":"r","prompt\u005fcache_key":"s","client_metadata":{"session_id":"r"}`, "", "r", false},
		{"duplicate session", `"prompt_cache_key":"r","client_metadata":{"session_id":"r","session\u005fid":"r"}`, "", "r", false},
		{"injected cache", `"client_metadata":{"session_id":"r"}`, `"prompt_cache_key":"r","client_metadata":{"session_id":"r"}`, "r", false},
		{"injected session", `"prompt_cache_key":"r"`, `"prompt_cache_key":"r","client_metadata":{"session_id":"r"}`, "r", false},
		{"replaced candidate", `"prompt_cache_key":"r","client_metadata":{"session_id":"r"}`, `"prompt_cache_key":"custom","client_metadata":{"session_id":"r"}`, "custom", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"input":"hello",` + tc.original + "}")
			req := core.Request{Model: "gpt-5.4", Payload: raw}
			if tc.candidate != "" {
				req.Payload = []byte(`{"input":"hello",` + tc.candidate + "}")
			}
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, OriginalRequest: raw, Headers: http.Header{"Session-Id": {"r"}}}
			fingerprintRunHTTP(t, t.Context(), exec, auth, req, opts, false)
			r := <-received
			want := tc.baseline
			if tc.match {
				want = ojson.GetBytes(r.body, "client_metadata.session_id").Str
			}
			if got := ojson.GetBytes(r.body, "prompt_cache_key").String(); got != want {
				t.Errorf("candidate cache %q, want %q", got, want)
			}
		})
	}
}

func TestCodexResponsesOutboundRulesOnWire(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			const model = "responses-outbound-rules"
			match := []config.PayloadModelRule{{Name: "*"}}
			cfg := codexCompressionConfig()
			cfg.Codex.DeviceFingerprintMode = "full"
			cfg.Payload.Default = []config.PayloadRule{{Models: match, Params: map[string]any{"client_metadata.turn_id": "default-turn"}}}
			cfg.Payload.Override = []config.PayloadRule{{Models: match, Params: map[string]any{"prompt_cache_key": "admin-cache"}}}
			cfg.Payload.Filter = []config.PayloadFilterRule{{Models: match, Params: []string{"client_metadata.thread_id"}}}
			peer, received := fingerprintHTTPServer(t, true)
			dest, err := url.Parse(peer.URL)
			if err != nil {
				t.Fatal(err)
			}
			rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				mapped := req.Clone(req.Context())
				mapped.URL.Scheme, mapped.URL.Host, mapped.Host = dest.Scheme, dest.Host, dest.Host
				return http.DefaultTransport.RoundTrip(mapped)
			})
			auth := fingerprintHTTPAuth("https://chatgpt.com/backend-api/codex")
			auth.Metadata["plan_type"] = "plus"
			auth.Attributes["header:X-Client-Request-Id"] = "credential-request"
			auth.Attributes["header:Session_id"] = "$X-Client-Request-Id"
			auth.Attributes["header:Conversation_id"] = "$X-Client-Request-Id"
			registry.GetGlobalRegistry().RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{ID: model, Type: "codex", Config: &registry.ModelConfig{OverrideHeader: map[string]string{"X-Client-Request-Id": "model-request"}}}})
			t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(t.Name()) })
			doc := ojson.NewDocString(`{"prompt_cache_key":"root","client_metadata":{"session_id":"root","x-codex-turn-metadata":"{}"}}`)
			if err := doc.Set("input", strings.Repeat("compressible ", 1000)); err != nil {
				t.Fatal(err)
			}
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"root"}, "X-Codex-Turn-Metadata": {`{}`}, "X-Client-Request-Id": {"ingress-request"}}}
			fingerprintRunHTTP(t, context.WithValue(t.Context(), "cliproxy.roundtripper", rt), NewCodexExecutor(cfg), auth, core.Request{Model: model, Payload: doc.Bytes()}, opts, stream)
			first, retry := <-received, <-received
			if first.headers.Get("Content-Encoding") != "zstd" || retry.headers.Get("Content-Encoding") != "" || !bytes.Equal(first.body, retry.body) {
				t.Fatal("compression fallback did not replay the finalized payload")
			}
			for _, attempt := range []fingerprintHTTPCapture{first, retry} {
				body := ojson.ParseBytes(attempt.body)
				meta := body.Get("client_metadata")
				if body.Get("prompt_cache_key").Str != "admin-cache" || meta.Get("turn_id").Str != "default-turn" || meta.Get("thread_id").Exists() {
					t.Errorf("finalized body cache/turn/thread = %s/%s/%s", body.Get("prompt_cache_key").Raw, meta.Get("turn_id").Raw, meta.Get("thread_id").Raw)
				}
				if attempt.headers.Get("X-Client-Request-Id") != "model-request" || attempt.headers.Get("Session_id") != "ingress-request" || attempt.headers.Get("Conversation_id") != "ingress-request" || len(attempt.headers.Values("Session-Id")) != 0 {
					t.Errorf("finalized headers = %v", attempt.headers)
				}
				id, err := uuid.Parse(ojson.Get(attempt.headers.Get("X-Codex-Turn-Metadata"), "turn_id").Str)
				if err != nil || id.Version() != 7 || attempt.headers.Get("X-Codex-Turn-Metadata") != first.headers.Get("X-Codex-Turn-Metadata") {
					t.Error("fallback changed the independently finalized nested turn")
				}
			}
		})
	}
}

func TestCodexResponsesOutboundScope(t *testing.T) {
	for _, path := range []string{"compact", "public-ws-fallback", "chat-ingress", "messages-ingress", "downgraded", "siwc"} {
		t.Run(path, func(t *testing.T) {
			peer, received := fingerprintHTTPServer(t, false)
			auth := fingerprintHTTPAuth(peer.URL)
			auth.Metadata["plan_type"] = "plus"
			exec := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}})
			ctx := t.Context()
			req := core.Request{Model: "gpt-5.4", Payload: []byte(`{"input":"hello","prompt_cache_key":"root","client_metadata":{"session_id":"root","turn_id":"original"}}`)}
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"root"}, "X-Client-Request-Id": {"client"}}}
			switch path {
			case "compact":
				opts.Alt = "responses/compact"
			case "public-ws-fallback":
				ctx = core.WithDownstreamWebsocket(ctx)
			case "chat-ingress", "messages-ingress":
				ingress := opts
				ingress.SourceFormat = translator.FormatOpenAI
				if path == "messages-ingress" {
					ingress.SourceFormat = translator.FormatClaude
				}
				ctx = coreauth.WithCodexTurnSource(ctx, []string{"codex"}, req, ingress)
			case "downgraded":
				auth.Metadata["plan_type"] = "team"
				delete(auth.Metadata, "chatgpt_user_id")
			case "siwc":
				auth.Metadata["use_siwc"] = true
				auth.Metadata["siwc"] = map[string]any{"access_token": makeTestCodexRefreshJWT("plus", "workspace"), "device_id": fingerprintOperatorID}
			}
			fingerprintRunHTTP(t, ctx, exec, auth, req, opts, path == "public-ws-fallback")
			attempt := <-received
			meta := ojson.GetBytes(attempt.body, "client_metadata")
			if meta.Get("turn_id").Str != "original" || ojson.GetBytes(attempt.body, "prompt_cache_key").Str != "root" {
				t.Fatalf("unexpected ordinary-response rewrite: %s", attempt.body)
			}
			if path == "siwc" {
				if attempt.headers.Get("X-Client-Request-Id") != "root" {
					t.Fatalf("SIWC request ID %q", attempt.headers.Get("X-Client-Request-Id"))
				}
			} else if path == "downgraded" {
				for _, name := range []string{"Session-Id", "Session_id", "Conversation_id", "Thread-Id", "X-Client-Request-Id"} {
					if len(attempt.headers.Values(name)) != 0 {
						t.Fatalf("downgraded credential produced %s", name)
					}
				}
			} else if attempt.headers.Get("X-Client-Request-Id") != "client" {
				t.Fatal("rewrote non-ordinary request ID")
			}
		})
	}
}

func TestCodexResponsesConcurrentRepeatedIDs(t *testing.T) {
	peer, received := fingerprintHTTPServer(t, false)
	auth := fingerprintHTTPAuth(peer.URL)
	auth.Metadata["plan_type"] = "plus"
	const model = "outbound-concurrent-turns"
	cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "full"}}
	manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(NewCodexExecutor(cfg))
	auth.Status = coreauth.StatusActive
	auth.ID = t.Name()
	if _, err := manager.Register(t.Context(), auth); err != nil {
		t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model, Type: "codex"}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Headers: http.Header{"X-Client-Request-Id": {"same"}}, Metadata: map[string]any{core.RequestIDMetadataKey: "same", core.CallerScopeMetadataKey: fmt.Sprintf("caller-%d", i%2)}}
			_, err := manager.Execute(t.Context(), []string{"codex"}, core.Request{Model: model, Payload: []byte(`{"input":"hello","client_metadata":{"session_id":"root","turn_id":"repeat"}}`)}, opts)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	turns := map[string]bool{}
	var thread string
	for range 8 {
		r := <-received
		meta := ojson.GetBytes(r.body, "client_metadata")
		turn := meta.Get("turn_id").Str
		if turn == "" || turns[turn] || r.headers.Get("X-Client-Request-Id") != meta.Get("session_id").Str || (thread != "" && r.headers.Get("Thread-Id") != thread) {
			t.Fatalf("duplicate or inconsistent concurrent turn %q", turn)
		}
		thread = r.headers.Get("Thread-Id")
		turns[turn] = true
	}
}

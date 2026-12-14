package helps

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func identityBenchmarkToken(n int, id string) string {
	doc := ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"account-A","chatgpt_user_id":"user-A"}}`)
	_ = doc.Set("jti", id)
	_ = doc.Set("padding", strings.Repeat("p", n))
	return "fixture." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".local"
}

func BenchmarkCodexIdentityLive(b *testing.B) {
	for _, test := range []struct {
		name         string
		size, tokens int
	}{
		{"opaque", 0, 0}, {"one", 256, 1}, {"two", 256, 2}, {"large", 8192, 2},
	} {
		for _, mode := range []config.CodexConvergenceMode{"off", "device"} {
			b.Run(string(mode)+"/"+test.name, func(b *testing.B) {
				a := identityTestAuth()
				rotate := func(auth *coreauth.Auth, nonce string) {
					auth.Metadata["access_token"] = "synthetic-" + nonce
					for i, key := range []string{"access_token", "id_token"} {
						if i < test.tokens {
							auth.Metadata[key] = identityBenchmarkToken(test.size, key+nonce)
						}
					}
				}
				rotate(a, "one")
				cfg := &config.Config{}
				cfg.Codex.IdentityConvergence.Mode = mode
				m := coreauth.NewManager(nil, nil, nil)
				m.SetConfig(cfg)
				ctx := coreauth.WithSkipPersist(b.Context())
				auth, err := m.Register(ctx, a)
				if err != nil {
					b.Fatal(err)
				}
				fixed := m.WithCodexWebsocketLookup(ctx, func(string) (*coreauth.Auth, bool) { return auth, true })
				live := m.WithCodexWebsocketLookup(ctx, m.GetByID)
				opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"Session-Id": {"s"}, "Thread-Id": {"t"}}, Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: "test"}}
				req := coreexecutor.Request{Model: "gpt-5.5", Payload: []byte(`{"input":"test"}`)}
				initial, err := WithCodexIdentity(ctx, cfg, auth, false, &req, &opts, true)
				if err != nil {
					b.Fatal(err)
				}
				s := CodexIdentity(initial)
				scope := s.SocketScope(initial, auth, false, req, opts)
				handshake := s.Handshake(opts.Headers, scope)
				b.Run("grant", func(b *testing.B) {
					for b.Loop() {
						_ = codexGrant(auth)
					}
				})
				b.Run("lookup", func(b *testing.B) {
					for b.Loop() {
						_, _ = m.GetByID(auth.ID)
					}
				})
				b.Run("fixed", func(b *testing.B) {
					for b.Loop() {
						if errLive := s.CheckLive(fixed, cfg, auth, req, opts, scope); errLive != nil {
							b.Fatal(errLive)
						}
					}
				})
				b.Run("manager", func(b *testing.B) {
					for b.Loop() {
						if errLive := s.CheckLive(live, cfg, auth, req, opts, scope); errLive != nil {
							b.Fatal(errLive)
						}
					}
				})
				b.Run("turn", func(b *testing.B) {
					for b.Loop() {
						if !s.MatchesTurn(live, cfg, auth, req, opts, scope) {
							b.Fatal("lost owner")
						}
					}
				})
				b.Run("interrupt", func(b *testing.B) {
					for b.Loop() {
						if errCheck := handshake.CheckInterrupt(live, auth.ID); errCheck != nil {
							b.Fatal(errCheck)
						}
					}
				})
				next := auth.Clone()
				rotate(next, "two")
				if _, errUpdate := m.Update(ctx, next); errUpdate != nil {
					b.Fatal(errUpdate)
				}
				b.Run("rotated", func(b *testing.B) {
					for b.Loop() {
						if errLive := s.CheckLive(live, cfg, auth, req, opts, scope); errLive != nil {
							b.Fatal(errLive)
						}
					}
				})
			})
		}
	}
}

func BenchmarkCodexIdentityInputs(b *testing.B) {
	for _, n := range []int{0, 16, 64} {
		h := http.Header{"Session-Id": {"s"}, "Thread-Id": {"t"}, "X-Codex-Turn-Metadata": {`{"window_id":"w"}`}}
		for i := range n {
			h.Set(fmt.Sprintf("X-Field-%02d", i), "value")
		}
		b.Run(fmt.Sprintf("headers-%d", n), func(b *testing.B) {
			for b.Loop() {
				_ = codexIdentityInputs(h)
			}
		})
	}
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = "device"
	for _, n := range []int{4095, 4096, 4097, 65536} {
		part := `{"type":"function","name":"tool"},`
		arr := "[" + strings.Repeat(part, (n-28)/len(part)) + `{"a":1,"b":2}]`
		arr = strings.Replace(arr, "[", "["+strings.Repeat(" ", n-len(arr)), 1)
		good := []byte(`{"input":"x","tools":` + arr + `}`)
		changed := bytes.Replace(good, []byte(`"b"`), []byte(`"c"`), 1)
		req := coreexecutor.Request{Model: "gpt-5.5", Payload: good}
		opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
		ctx, err := WithCodexIdentity(b.Context(), cfg, identityTestAuth(), false, &req, &opts, true)
		if err != nil {
			b.Fatal(err)
		}
		s := CodexIdentity(ctx)
		b.Run(fmt.Sprintf("copy-%d", n), func(b *testing.B) {
			for b.Loop() {
				_ = bytes.Clone(good)
			}
		})
		b.Run(fmt.Sprintf("valid-%d", n), func(b *testing.B) {
			for b.Loop() {
				if !ojson.ValidBytes(good) {
					b.Fatal("invalid fixture")
				}
			}
		})
		for _, tc := range []struct {
			name string
			body []byte
		}{{"same", good}, {"changed", changed}} {
			b.Run(fmt.Sprintf("%s-%d", tc.name, n), func(b *testing.B) {
				for b.Loop() {
					if errCheck := s.CheckBody(tc.body); errCheck != nil {
						b.Fatal(errCheck)
					}
				}
			})
		}
	}
}

package helps

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func identityTestAuth() *coreauth.Auth {
	return &coreauth.Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"access_token": "synthetic", "account_id": "account-A", "chatgpt_user_id": "user-A"}}
}

func TestCodexIdentityLargeFinalArrays(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	for _, name := range []string{"input", "tools"} {
		t.Run(name, func(t *testing.T) {
			// Same length and prefix as the valid input, with a duplicate only in the final nested object.
			prefix := strings.Repeat(`{"type":"message","content":[{"n":9007199254740993}]},`, 256)
			raw := func(last string) []byte { return []byte(`  {"` + name + `":[` + prefix + last + `]}`) }
			good := raw(`{"tail":{"k":1,"\u006c":2}}`)
			bad := raw(`{"tail":{"k":1,"\u006b":2}}`)
			opts := coreexecutor.Options{SourceFormat: "openai-response"}
			req := coreexecutor.Request{Payload: good}
			ctx, err := WithCodexIdentity(t.Context(), cfg, identityTestAuth(), false, &req, &opts, true)
			if err != nil {
				t.Fatal(err)
			}
			s := CodexIdentity(ctx)
			if s.CheckBody(good) != nil || !IsCodexIdentityError(s.CheckBody(bad)) || !IsCodexIdentityError(s.CheckOriginal(bad)) {
				t.Fatal("changed subtree reused stale validation")
			}
			if name == "input" {
				doc := ojson.NewDoc(good)
				_ = doc.Set("INPUT", "ambiguous")
				if !IsCodexIdentityError(s.CheckBody(doc.Bytes())) {
					t.Fatal("duplicate history input escaped final validation")
				}
				encrypted := raw(`{"type":"reasoning","encrypted_content":"old"}`)
				req.Payload = encrypted
				next, errNext := WithCodexIdentity(t.Context(), cfg, identityTestAuth(), false, &req, &opts, true)
				if errNext != nil {
					t.Fatal(errNext)
				}
				frame, errFrame := CodexIdentity(next).CheckFrame(encrypted, true)
				if errFrame != nil || !frame.Continuation {
					t.Fatal("unchanged input bypassed owner check")
				}
			}
		})
	}
}

func TestCodexIdentityLiveCredentialLookup(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence.Mode = mode
			a := identityTestAuth()
			req := coreexecutor.Request{Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: "request"}}
			opts := coreexecutor.Options{}
			ctx, err := WithCodexIdentity(t.Context(), cfg, a, false, &req, &opts, true)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := CodexIdentity(ctx)
			manager := coreauth.NewManager(nil, nil, nil)
			manager.SetConfig(cfg)
			current, lookups := a.Clone(), 0
			ctx = manager.WithCodexWebsocketLookup(ctx, func(id string) (*coreauth.Auth, bool) {
				lookups++
				return current, current != nil && id == current.ID
			})
			if err = snapshot.CheckLive(ctx, cfg, a, req, opts); err != nil || lookups != 1 {
				t.Fatalf("first check: error=%v lookups=%d", err, lookups)
			}
			denied := coreexecutor.WithWebsocketAuthCheck(ctx, func(string) bool { return false })
			if err = snapshot.CheckLive(denied, cfg, a, req, opts); err == nil || lookups != 1 {
				t.Fatal("SDK denial did not short-circuit the lookup")
			}
			current.Status = coreauth.StatusDisabled
			if err = snapshot.CheckLive(ctx, cfg, a, req, opts); err == nil || lookups != 2 {
				t.Fatal("disabled credential was not checked again")
			}
			current = nil
			if err = snapshot.CheckLive(ctx, cfg, a, req, opts); err == nil || lookups != 3 {
				t.Fatal("removed credential was not checked again")
			}
		})
	}
}

func TestCodexIdentity070IndependentVectors(t *testing.T) {
	vectors := map[string]string{
		"client-session":                           "client-session-74ed1d76e301f75d",
		"019b2000-1234-7abc-8def-0123456789ab":     "019b2000-1234-71b7-9728-916009143667",
		"019B2000-1234-7ABC-8DEF-0123456789AB":     "019b2000-1234-7b7c-91a2-7b75f1c3e376",
		"{019b2000-1234-7abc-8def-0123456789ab}":   "019b2000-1234-743f-aa94-0d88de26a5bb",
		"019b2000-1234-7abc-8def-0123456789ab:003": "019b2000-1234-71b7-9728-916009143667:003",
	}

	for raw, want := range vectors {
		opts := coreexecutor.Options{Headers: http.Header{"Session-Id": {" " + raw + " "}, "Session_id": {"other"}, "Thread-Id": {raw}, "X-Codex-Window-Id": {raw}, "X-Client-Request-Id": {raw}}}
		a := identityTestAuth()
		for range 2 {
			s := newCodexIdentity(nil, a, opts, false)
			if s.values.installation != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
				t.Error("installation vector")
			}
			for _, k := range []string{"session", "thread", "window", "request", "conversation"} {
				if s.values.get(k) != want {
					t.Errorf("wrong %s", k)
				}
			}
			a.Metadata["access_token"] = "refreshed"
			a.ID = "other-file"
		}
	}
}

func TestCodexIdentitySubjects(t *testing.T) {
	for _, tc := range []struct {
		name, account, user, authID, installation string
	}{
		{"ambiguous_account", "a\x1fb", "c", "fixture", "70a86f55-5f51-4a31-8ca7-1745b432f72d"},
		{"ambiguous_user", "a", "b\x1fc", "fixture", "d51060d9-18af-43e3-9dfd-f21bda53bc6f"},
		{"account_only", "a\x1fb", "", "fixture", "75f771fa-6130-4d3c-a2da-b9792a4673e4"},
		{"credential_fallback", "", "", "a\x1fb", "481b6aa7-032c-43ee-9e0a-f6a0f2834f9b"},
		{"leading_separator", "\x1faccount", "user", "fixture", "d4dbfd2f-30dd-406e-93a8-b12cfcd288af"},
		{"trailing_separator", "account", "user\x1f", "fixture", "a4458545-f50a-4c52-b3b0-8fc041fbd409"},
	} {

		a := identityTestAuth()
		a.ID = tc.authID
		a.Metadata["account_id"] = nil
		a.Metadata["accountId"] = " " + tc.account + " "
		a.Metadata["chatgpt_user_id"] = false
		a.Metadata["chatgptUserId"] = tc.user
		s := newCodexIdentity(nil, a, coreexecutor.Options{}, false)
		if s.values.installation != tc.installation {
			t.Errorf("wrong subject %s", tc.name)
		}
	}
}

func TestCodexIdentityBodyAndTurn(t *testing.T) {
	a := identityTestAuth()
	s := newCodexIdentity(nil, a, coreexecutor.Options{}, false)
	for _, tc := range []struct{ raw, expected string }{
		{`null`, `null`}, {`""`, `""`}, {`" "`, `" "`},
		{`9007199254740993`, `"9007199254740993-56e7addadbf169f8"`},
		{`false`, `"false-a2a03137ba12ea71"`},
		{`{"a":1}`, `"{\"a\":1}-d787c4a221f5c12a"`},
		{`[1,2]`, `"[1,2]-ba96a9795090f900"`},
	} {

		doc := ojson.NewDocString(`{"client_metadata":{"session_id":` + tc.raw + `}}`)
		if err := s.ProjectBody(doc); err != nil || doc.Get("client_metadata.session_id").Raw != tc.expected {
			t.Errorf("type %s: %v", tc.raw, err)
		}
	}
	for _, input := range []string{`{}`, `{"client_metadata":[]}`, `{"client_metadata":null}`, `{"client_metadata":{"x-codex-turn-metadata":"not-json"}}`} {
		doc := ojson.NewDocString(input)
		if err := s.ProjectBody(doc); err != nil || doc.String() != input {
			t.Error("changed absent or malformed fields")
		}
	}
	doc := ojson.NewDocString(`{"client_metad\u0061ta":{"session_\u0069d":"body-session","x-client-request-id":"keep","conversation_id":"keep"}}`)
	turn := `{"session_\u0069d":"inner-session","session_id":"second","turn_id":9007199254740993,"extension":1,"extension":2}`
	if err := doc.Set("client_metadata.x-codex-turn-metadata", turn); err != nil {
		t.Fatal(err)
	}
	if err := s.ProjectBody(doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Get("client_metadata.x-codex-turn-metadata").String()
	if doc.Get("client_metadata.session_id").String() != "body-session-23e74f312361f7f0" || ojson.Get(got, "session_id").String() != "inner-session-c0ad0b916b8f4aa5" || strings.Contains(got, "second") || !strings.Contains(got, `"extension":1,"extension":2`) || ojson.Get(got, "turn_id").Raw != "9007199254740993" || doc.Get("client_metadata.conversation_id").String() != "keep" || doc.Get("client_metadata.x-client-request-id").String() != "keep" || s.CheckBody(doc.Bytes()) != nil {
		t.Error("escaped or duplicate turn keys, precision or non-target fields")
	}
}

func TestCodexIdentityValidation(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: "device", InstallationID: "pin"}
	a := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"access_token": "opaque", "email": "unused"}}
	opts := coreexecutor.Options{}
	for _, input := range []string{`{"prompt_cache_key":"a","prompt_cache_\u006bey":"b"}`, `{"input":[{"x":1,"x":2}]}`, `{"unknown":1,"unknown":2}`} {
		req := coreexecutor.Request{Payload: []byte(input)}
		if _, err := WithCodexIdentity(t.Context(), cfg, a, false, &req, &opts, false); err == nil {
			t.Error("accepted duplicate")
		}
		ctx, err := WithCodexIdentity(t.Context(), cfg, a, false, &coreexecutor.Request{}, &opts, true)
		s := CodexIdentity(ctx)
		if err != nil || s == nil || s.Projects() || s.CheckBody(req.Payload) == nil {
			t.Error("missing subject must only validate")
		}
		if _, err = WithCodexIdentity(t.Context(), cfg, a, true, &req, &opts, false); err != nil {
			t.Error("SIWC unexpectedly validated")
		}
	}
}

func TestCodexIdentityContainerKeys(t *testing.T) {
	s := &CodexIdentitySnapshot{foldHistory: true}
	const wide = `{"a":0,"b":1,"c":2,"d":3,"e":4,"f":5,"g":6,"h":7,"i":8,`
	for _, depth := range []int{0, 24, 25, 97} {
		for _, name := range []string{`"\u0061"`, `"\u0069"`, `"j"`} {
			raw := []byte(strings.Repeat("[", depth) + wide + name + `:9,"ext":{"input":[],"INPUT":[]}}` + strings.Repeat("]", depth))
			reject := name != `"j"`
			if IsCodexIdentityError(s.CheckOriginal(raw)) != reject || IsCodexIdentityError(s.CheckBody(raw)) != reject {
				t.Errorf("depth=%d, name=%s", depth, name)
			}
		}
	}
	// A repaired request must be validated again and supply its own cache fields.
	a := identityTestAuth()
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	for _, bad := range []bool{false, true} {
		opts := coreexecutor.Options{SourceFormat: "openai-response"}
		req := coreexecutor.Request{Payload: []byte(`{"prompt_cache_key":"original"}`)}
		ctx := coreauth.WithCodexWebsocketHistory(t.Context(), coreauth.CodexWebsocketHistory{Prepare: func(string, bool, []byte) ([]byte, bool) {
			if bad {
				return []byte(`{"input":[],"INPUT":[]}`), true
			}
			return []byte(`{"prompt_cache_\u006bey":"explicit-cache"}`), true
		}})
		ctx, err := WithCodexIdentity(ctx, cfg, a, false, &req, &opts, false)
		if bad {
			if !IsCodexIdentityError(err) {
				t.Error("ambiguous repaired history accepted")
			}
		} else if err != nil || CodexIdentity(ctx).cacheID != "explicit-cache-d5b292b021598170" {
			t.Error("cache did not use the repaired request")
		}
	}
}

func TestCodexIdentityHeaderSpellings(t *testing.T) {
	for _, first := range []string{"", "  ", " client-session "} {
		h := http.Header{
			"SESSION-ID": {first, "ignored"},
			"session-id": {"other"},
			"Session-Id": nil,
			"Session_id": {"fallback"},
		}
		want := strings.TrimSpace(first)
		if want == "" {
			want = "fallback"
		}
		if got := codexIdentityInputs(h); got.originalSession != want || got.session != want {
			t.Error("header spelling order, first value or fallback changed")
		}
		s := newCodexIdentity(nil, identityTestAuth(), coreexecutor.Options{Headers: h}, false)
		out := http.Header{"session_id": {"cache"}, "Session_id": {"cache"}}
		s.ApplyHeaders(out, h)
		wantHyphen := strings.TrimSpace(first) != ""
		if len(out) != 1 && !wantHyphen || len(out) != 2 && wantHyphen ||
			out.Get("Session_id") != s.values.session || (out.Get("Session-Id") == s.values.session) != wantHyphen ||
			h["SESSION-ID"][0] != first {
			t.Error("duplicate alias or input changed")
		}
	}
}

func TestCodexIdentityAnonymousHistory(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	owner := func(execution string) string {
		t.Helper()
		opts := coreexecutor.Options{Metadata: map[string]any{coreexecutor.ExecutionSessionMetadataKey: execution}}
		var scope string
		ctx := coreauth.WithCodexWebsocketHistory(t.Context(), coreauth.CodexWebsocketHistory{Prepare: func(id string, enabled bool, b []byte) ([]byte, bool) {
			scope = id
			return b, enabled
		}})
		ctx, err := WithCodexIdentity(ctx, cfg, identityTestAuth(), false, &coreexecutor.Request{}, &opts, false)
		if err != nil {
			t.Fatal(err)
		}
		if execution == "" && CodexIdentity(ctx).HistoryKey("self-reported") != "" {
			t.Error("missing caller created shared history")
		}
		return scope
	}
	first := owner("private-socket-1")
	if first == "" || first != owner("private-socket-1") || first == owner("private-socket-2") || owner("") != "" {
		t.Error("anonymous fallback history not isolated by execution")
	}
}

func TestCodexIdentityHistoryKeySpelling(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceDevice
	for _, raw := range []string{
		`{"input":[],"INP\u0055T":[]}`, `{"previous_response_id":"","PREVIOUS_RESPONSE_ID":""}`,
	} {
		for _, path := range []string{"http", "native", "fallback", "retry", "off"} {
			ctx := t.Context()
			opts := coreexecutor.Options{}
			auth := identityTestAuth()
			switch path {
			case "fallback":
				ctx = coreauth.WithCodexWebsocketHistory(ctx, coreauth.CodexWebsocketHistory{
					Original: []byte(raw),
					Prepare: func(string, bool, []byte) ([]byte, bool) {
						t.Fatal("ambiguous history reached repair")
						return nil, false
					},
				})
			case "retry":
				opts.Metadata = map[string]any{coreexecutor.CrossAccountFailoverMetadataKey: true}
			case "off":
				auth.Metadata["codex_convergence_mode"] = "off"
			}
			req := coreexecutor.Request{Payload: []byte(`{"input":[],"extension":{"input":[],"INPUT":[]}}`)}
			if path != "fallback" {
				opts.OriginalRequest = []byte(raw)
			}
			ws := path == "native" || path == "off"
			_, err := WithCodexIdentity(ctx, cfg, auth, false, &req, &opts, ws)
			reject := path != "http" && path != "off"
			if IsCodexIdentityError(err) != reject {
				t.Errorf("%s: incorrect original history validation: %v", path, err)
			}
			if path == "fallback" {
				continue
			}
			opts.OriginalRequest = nil
			current, err := WithCodexIdentity(ctx, cfg, auth, false, &req, &opts, ws)
			if err != nil || IsCodexIdentityError(CodexIdentity(current).CheckBody([]byte(raw))) != reject {
				t.Errorf("%s: nested or final history validation", path)
			}
		}
	}
}

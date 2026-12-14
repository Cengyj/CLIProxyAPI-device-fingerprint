package helps

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityInputsHeaderPriority(t *testing.T) {
	h := http.Header{
		"Session-Id": nil, "SESSION-ID": {"  ", "later"}, "session-id": {"wrong"}, "SESSION_ID": {"alias"},
		"THREAD-ID": {"  first  ", "second"}, "thread-id": {"last"},
		"X-CODEX-WINDOW-ID": {""}, "X-Codex-Window-Id": {"wrong"},
		"X-CODEX-TURN-METADATA": {`{"session_id":"other","window_id":"window"}`},
		"X-Codex-Turn-Metadata": {`{"window_id":"wrong"}`},
	}
	want := codexIdentityInput{originalSession: "alias", session: "alias", thread: "first", window: "window"}
	for range 32 {
		if got := codexIdentityInputs(h); got != want {
			t.Fatalf("header precedence %+v, want %+v", got, want)
		}
	}
}

func TestCodexIdentityCacheOwner(t *testing.T) {
	cfg := &config.Config{}
	cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: "device", InstallationID: "fixed"}
	for _, format := range []sdktranslator.Format{sdktranslator.FormatOpenAIResponse, sdktranslator.FormatClaude} {
		t.Run(format.String(), func(t *testing.T) {
			cache := func(caller, credential, token string, ws bool) (string, string, string) {
				t.Helper()
				a := identityTestAuth()
				a.ID = credential
				a.Metadata["access_token"] = token
				req := coreexecutor.Request{Model: t.Name(), Payload: []byte(`{"input":"same","metadata":{"user_id":"shared"}}`)}
				opts := coreexecutor.Options{SourceFormat: format, Headers: http.Header{"Session-Id": {"shared"}}, Metadata: map[string]any{coreexecutor.CallerScopeMetadataKey: caller}}
				ctx, err := WithCodexIdentity(t.Context(), cfg, a, false, &req, &opts, ws)
				s := CodexIdentity(ctx)
				if err != nil || s == nil || s.cacheID == "" || s.values.session == "" || s.values.installation != "fixed" {
					t.Fatalf("incomplete projection: %v", err)
				}
				return s.cacheID, s.values.session, s.HistoryKey("shared")
			}
			first, session, owner := cache("client", "one", "old", false)
			if next, id, key := cache("client", "one", "new", true); next != first || id != session || key == "" || key != owner {
				t.Error("rotation lost the session")
			}
			for _, other := range [][2]string{{"other", "one"}, {"client", "two"}} {
				if next, id, key := cache(other[0], other[1], "new", false); next != first || id != session || key == "" || key == owner {
					t.Error("common wire key must not merge caller or credential histories")
				}
			}
		})
	}
}

func TestCodexOAuthRecoveryContent(t *testing.T) {
	for _, test := range []struct {
		content string
		ok      bool
	}{
		{`[{}]`, false}, {`[{"type":"input_text","text":""}]`, false},
		{`[{"type":"input_text","text":"    "}]`, false},
		{`[{"type":"input_text","text":" "},{"type":"input_text","text":"next"}]`, true},
		{`[{"type":"input_image","file_id":"file"}]`, true},
		{`[{"type":"input_file","file_id":"file"}]`, true},
	} {
		raw := []byte(`{"input":[{"role":"user","content":` + test.content + `}]}`)
		if CodexFullContext(raw) != test.ok {
			t.Errorf("recovery content %s, expected %t", test.content, test.ok)
		}
	}
}

func TestCodexIdentityArrayThreshold(t *testing.T) {
	for _, size := range []int{4095, 4096, 4097, 65536} {
		for _, field := range []string{"input", "tools"} {
			t.Run(fmt.Sprint(field, "/", size), func(t *testing.T) {
				const small = `[{"a":1,"b":2,"text":""}]`
				arr := strings.Replace(small, `""`, `"`+strings.Repeat("x", size-len(small))+`"`, 1)
				valid := []byte(`{"` + field + `":` + arr + `}`)
				bad := []byte(strings.Replace(string(valid), `"b"`, `"a"`, 1))
				cfg := &config.Config{}
				cfg.Codex.IdentityConvergence.Mode = "device"
				req := coreexecutor.Request{Payload: valid}
				opts := coreexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse}
				ctx, err := WithCodexIdentity(t.Context(), cfg, identityTestAuth(), false, &req, &opts, true)
				s := CodexIdentity(ctx)
				if err != nil || s == nil || (s.checkedArray != nil) != (size >= 4096) || len(valid) != len(bad) || s.CheckBody(valid) != nil || !IsCodexIdentityError(s.CheckBody(bad)) {
					t.Fatalf("incorrect threshold or final validation at %d: %v", size, err)
				}
			})
		}
	}
}

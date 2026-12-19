package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexCloakingRespectsConfiguredOAuthUserAgent(t *testing.T) {
	const configured = "test-oauth/2"
	oauth := codexOAuthTestAuth("")
	custom := codexOAuthTestAuth("")
	custom.Attributes["header:User-Agent"] = "credential-ua"
	custom.Attributes["header:Originator"] = "credential-origin"
	force := custom.Clone()
	force.Attributes[cliproxyauth.AttributeCodexDisableCloaking] = "false"
	disable := custom.Clone()
	disable.Attributes[cliproxyauth.AttributeCodexDisableCloaking] = "true"
	siwc := codexOAuthTestAuth("")
	siwc.Metadata["use_siwc"] = true

	for _, tc := range []struct {
		name               string
		auth               *cliproxyauth.Auth
		ua                 string
		disabled           bool
		existing           string
		wantUA, wantOrigin string
	}{
		{"default", oauth, "", false, "", codexUserAgent, codexOriginator},
		{"whitespace", oauth, " \t ", false, "", codexUserAgent, codexOriginator},
		{"configured", oauth, configured, false, "", configured, codexOriginator},
		{"cloaked credential", custom, "  " + configured + "  ", false, "existing", configured, codexOriginator},
		{"credential forces cloaking", force, configured, true, "", configured, codexOriginator},
		{"credential disables cloaking", disable, configured, false, "", "credential-ua", "credential-origin"},
		{"uncloaked credential", custom, configured, true, "", "credential-ua", "credential-origin"},
		{"uncloaked existing", oauth, configured, true, "existing", "existing", "client-origin"},
		{"uncloaked OAuth default", oauth, configured, true, "", configured, "client-origin"},
		{"uncloaked client", oauth, "", true, "", "client-ua", "client-origin"},
		{"API key", codexAPIKeyTestAuth(""), configured, false, "", codexUserAgent, codexOriginator},
		{"missing auth", nil, configured, false, "", codexUserAgent, codexOriginator},
		{"SIWC", siwc, configured, false, "", codexSIWCUserAgent(nil), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Codex:               config.CodexConfig{DisableCodexCloaking: tc.disabled},
				CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: tc.ua},
			}
			client := http.Header{"User-Agent": {"client-ua"}, "Originator": {"client-origin"}}
			for _, mode := range []string{"http", "sse", "ws", "native-ws"} {
				t.Run(mode, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodPost, "/responses", nil)
					if tc.existing != "" {
						req.Header.Set("User-Agent", tc.existing)
					}
					if mode == "http" || mode == "sse" {
						applyCodexHeadersFromSources(req, tc.auth, "test-token", mode == "sse", cfg, client)
					} else {
						req.Header = applyCodexWebsocketHeaders(context.Background(), req.Header, tc.auth, "test-token", cfg, mode == "native-ws", client)
					}
					if ua, origin := req.UserAgent(), req.Header.Get("Originator"); ua != tc.wantUA || origin != tc.wantOrigin {
						t.Fatalf("User-Agent / Originator = %q / %q, want %q / %q", ua, origin, tc.wantUA, tc.wantOrigin)
					}
				})
			}
		})
	}
}

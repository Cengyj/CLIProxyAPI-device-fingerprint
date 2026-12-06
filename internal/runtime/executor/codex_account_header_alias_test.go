package executor

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
)

// The account selector must agree with the trusted subject used by fingerprint
// projection. Client headers and discovery-only attribute fallbacks are not
// account identity sources for model requests.
func TestCodexDeviceAccountHeaderAliases(t *testing.T) {
	for _, test := range []struct {
		name     string
		metadata map[string]any
		want     string
	}{
		{"camel", map[string]any{"accountId": " account-A "}, "account-A"},
		{"chatgpt", map[string]any{"chatgpt_account_id": "account-A"}, "account-A"},
		{"canonical_wins", map[string]any{"account_id": " account-A ", "accountId": "account-B"}, "account-A"},
		{"empty_falls_through", map[string]any{"account_id": " ", "accountId": "account-A"}, "account-A"},
		{"null_falls_through", map[string]any{"account_id": nil, "accountId": "account-A"}, "account-A"},
		{"type_falls_through", map[string]any{"account_id": 7, "accountId": false, "chatgpt_account_id": "account-A"}, "account-A"},
		{"missing", map[string]any{}, ""},
	} {
		for _, branch := range []string{"device", "default_off", "credential_off", "apikey", "siwc", "operator_override"} {
			t.Run(test.name+"/"+branch, func(t *testing.T) {
				cfg := codexIdentityIntegrationConfig()
				auth := codexIdentityIntegrationAuth("http://example.invalid")
				delete(auth.Metadata, "account_id")
				for key, value := range test.metadata {
					auth.Metadata[key] = value
				}
				auth.Attributes["account_id"] = "stale-discovery-account"
				useSIWC := branch == "siwc"
				switch branch {
				case "default_off":
					cfg.Codex.IdentityConvergence.Mode = ""
				case "credential_off":
					auth.Metadata["codex_convergence_mode"] = "off"
				case "apikey":
					auth.Attributes["auth_kind"] = "apikey"
				case "siwc":
					auth.Metadata["use_siwc"] = true
					auth.Metadata["siwc"] = map[string]any{"access_token": "synthetic-siwc"}
				case "operator_override":
					auth.Attributes["header:Chatgpt-Account-Id"] = "operator-account"
				}
				raw := []byte(`{"model":"gpt-5.4","input":"hello"}`)
				snapshot, err := helps.PrepareCodexIdentity(t.Context(), cfg, auth, useSIWC, nil, raw, ojson.NewDoc(raw))
				if err != nil {
					t.Fatal(err)
				}
				ctx := helps.WithCodexIdentity(t.Context(), snapshot)
				client := http.Header{"Chatgpt-Account-Id": {"untrusted-client-account"}}
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.invalid/responses", nil)
				if err != nil {
					t.Fatal(err)
				}
				applyCodexHeaders(request, auth, "synthetic-token", true, cfg, client)
				wsHeaders := applyCodexWebsocketHeaders(ctx, nil, auth, "synthetic-token", cfg, true, client)
				wantHTTP, wantWS := test.want, test.want
				if snapshot.Mode() == config.CodexConvergenceOff {
					wantHTTP, _ = test.metadata["account_id"].(string)
					wantWS = strings.TrimSpace(wantHTTP)
				}
				if branch == "apikey" || useSIWC {
					wantHTTP, wantWS = "", ""
				}
				if branch == "operator_override" {
					wantHTTP, wantWS = "operator-account", "operator-account"
				}
				if got := request.Header.Get("Chatgpt-Account-Id"); got != wantHTTP {
					t.Errorf("HTTP account = %q; want %q", got, wantHTTP)
				}
				// WS intentionally preserves native header spelling.
				if got := headerValueCaseInsensitive(wsHeaders, "Chatgpt-Account-Id"); got != wantWS {
					t.Errorf("WS account = %q; want %q", got, wantWS)
				}
			})
		}
	}
}

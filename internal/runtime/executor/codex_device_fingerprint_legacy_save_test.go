package executor

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	fileauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexDeviceFingerprintLegacySaveAndModeSwitch(t *testing.T) {
	const record = "legacy.json"
	const workspace = "acc-team-1"
	const memberID = "fd5de10e-f853-4dd0-92f4-ece041b115a9"
	const workspaceID = "c2a63432-aabe-4908-8fe6-ec89af8327c9"
	const fallbackID = "3103e1c1-d503-4382-aa37-42f317262e54"
	const previousAccount = "acc-test-2"
	const previousID = "3216ba40-955f-42a6-aabf-a9ac6ae94a30"
	const timestamp = "2026-11-01T00:00:00Z"
	token := deviceRound3Token(ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acc-team-1","chatgpt_user_id":"user-bbb","chatgpt_plan_type":"team"}}`))
	foreignToken := deviceRound3Token(ojson.NewDocString(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acc-test-2","chatgpt_plan_type":"free"}}`))
	memberToken := codexDeviceRefreshPlanToken(t, "team")
	bearerAliases := map[string]string{
		"Bearer current-bearer": "current", "Bearer earlier-bearer": "earlier",
		"Bearer renewed-bearer": "renewed", "Bearer " + memberToken: "member-a",
		"Bearer " + foreignToken: "other-account", "Bearer " + token: "member-b",
	}
	stale := map[string]any{"access_token": "earlier-bearer", "account_id": previousAccount, "plan_type": "free"}
	for _, tc := range []struct {
		name                    string
		disk, update            map[string]any
		bearer, account, device string
	}{
		{"canonical-refresh-time", map[string]any{"last_refresh": timestamp}, stale, "current-bearer", workspace, memberID},
		{"camel-refresh-time", map[string]any{"lastRefresh": timestamp}, stale, "current-bearer", workspace, memberID},
		{"snake-refreshed-at", map[string]any{"last_refreshed_at": timestamp}, stale, "current-bearer", workspace, memberID},
		{"camel-refreshed-at", map[string]any{"lastRefreshedAt": timestamp}, stale, "current-bearer", workspace, memberID},
		{"numeric-refresh-time", map[string]any{"last_refresh": 1793491200}, stale, "current-bearer", workspace, memberID},
		{"invalid-refresh-alias", map[string]any{"lastRefresh": "never"}, stale, "earlier-bearer", previousAccount, previousID},
		{"invalid-existing-canonical", map[string]any{"last_refresh": "never"}, stale, "current-bearer", workspace, memberID},
		{"legacy-date-refresh-alias", map[string]any{"lastRefresh": "2026-11-01 00:00"}, stale, "current-bearer", workspace, memberID},
		{"no-refresh-provenance", nil, stale, "earlier-bearer", previousAccount, previousID},
		{"empty-refresh-time", map[string]any{"lastRefresh": " "}, stale, "earlier-bearer", previousAccount, previousID},
		{"zero-refresh-time", map[string]any{"last_refresh": 0}, stale, "earlier-bearer", previousAccount, previousID},
		{"first-zero-masks-later-alias", map[string]any{"lastRefresh": 0, "last_refreshed_at": timestamp}, stale, "earlier-bearer", previousAccount, previousID},
		{"invalid-first-valid-later-alias", map[string]any{"lastRefresh": "never", "last_refreshed_at": timestamp}, stale, "current-bearer", workspace, memberID},
		{"settings-only", nil, nil, "current-bearer", workspace, memberID},
		{"clear-canonical-plan", nil, map[string]any{"plan_type": nil}, "current-bearer", workspace, workspaceID},
		{"clear-claim-plan", nil, map[string]any{"chatgpt_plan_type": "  "}, "current-bearer", workspace, workspaceID},
		{"adopt-fresh-token-plan", nil, map[string]any{"plan_type": nil, "id_token": codexDeviceRefreshPlanToken(t, "team")}, "current-bearer", workspace, "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"rotate-bearer-adopt-fresh-plan", nil, map[string]any{"access_token": "renewed-bearer", "plan_type": nil, "id_token": codexDeviceRefreshPlanToken(t, "business")}, "renewed-bearer", workspace, "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"clear-account-with-reissued-prior-token", nil, map[string]any{"account_id": nil, "id_token": token + "2"}, "current-bearer", "", fallbackID},
		{"clear-account-only-prior-token", map[string]any{"account_id": nil}, map[string]any{"account_id": nil, "id_token": token + "2"}, "current-bearer", "", fallbackID},
		{"clear-old-account-distinct-token", nil, map[string]any{"account_id": nil, "id_token": foreignToken}, "current-bearer", "", previousID},
		{"rotated-member-reissued-old-id-token", nil, map[string]any{"access_token": memberToken, "id_token": token + "2"}, memberToken, "", fallbackID},
		{"rotated-account-reissued-old-id-token", nil, map[string]any{"access_token": foreignToken, "id_token": token + "2"}, foreignToken, "", fallbackID},
		{"rotated-member-confirmed-id-token", nil, map[string]any{"access_token": memberToken, "id_token": memberToken + "2"}, memberToken, workspace, "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"opaque-bearer-reissued-id-token", nil, map[string]any{"access_token": "renewed-bearer", "id_token": token + "2"}, "renewed-bearer", workspace, memberID},
		{"first-bearer-conflicting-submitted-token", map[string]any{"access_token": nil}, map[string]any{"access_token": memberToken, "id_token": token + "2"}, memberToken, "", fallbackID},
		{"first-bearer-conflicting-stored-member", map[string]any{"access_token": nil}, map[string]any{"access_token": memberToken}, memberToken, "", fallbackID},
		{"first-bearer-conflicting-stored-token", map[string]any{"access_token": nil, "chatgpt_user_id": nil}, map[string]any{"access_token": memberToken}, memberToken, "", fallbackID},
		{"first-bearer-matching-stored-identity", map[string]any{"access_token": nil}, map[string]any{"access_token": token}, token, workspace, memberID},
		{"same-bearer-fresh-conflicting-token", map[string]any{"access_token": memberToken}, map[string]any{"id_token": token + "2"}, memberToken, "", fallbackID},
		{"same-bearer-fresh-confirmed-token", map[string]any{"access_token": memberToken}, map[string]any{"id_token": memberToken + "2"}, memberToken, workspace, "2d1c341a-5607-4894-ae5e-6cf59c2e7dde"},
		{"same-bearer-settings-only", map[string]any{"access_token": memberToken}, nil, memberToken, workspace, memberID},
		{"same-bearer-explicit-selection", map[string]any{"access_token": memberToken}, map[string]any{"id_token": token + "2", "account_id": workspace, "chatgpt_user_id": "user-bbb", "plan_type": "team"}, memberToken, workspace, memberID},
		{"explicit-free", nil, map[string]any{"plan_type": "free"}, "current-bearer", workspace, workspaceID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, record)
			initial := map[string]any{
				"type": "codex", "access_token": "current-bearer", "id_token": token,
				"account_id": workspace, "chatgpt_user_id": "user-bbb",
				"plan_type": "team", "chatgpt_plan_type": "team",
				"siwc": map[string]any{"access_token": "independent-siwc"}, "use_siwc": false,
			}
			maps.Copy(initial, tc.disk)
			raw, err := json.Marshal(initial)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			store := fileauth.NewFileTokenStore()
			store.SetBaseDir(dir)
			server, wire := fingerprintHTTPServer(t, false)
			req := core.Request{Model: "gpt-5.4", Payload: []byte(fingerprintHTTPBody)}
			opts := core.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"X-Codex-Turn-Metadata": {`{"installation_id":"client-device"}`}}}
			var first map[string]any
			for index, mode := range []string{"off", "device", "off"} {
				metadata := map[string]any{"type": "codex", "codex_device_fingerprint": mode, "operator_note": "keep"}
				if index == 0 {
					maps.Copy(metadata, tc.update)
				}
				update := &cliproxyauth.Auth{ID: record, Provider: "codex", Metadata: metadata}
				if _, err := store.Save(t.Context(), update); err != nil {
					t.Fatal(err)
				}
				loaded, err := store.List(t.Context())
				if err != nil || len(loaded) != 1 {
					t.Fatalf("reloaded %d records: %v", len(loaded), err)
				}
				auth := loaded[0]
				if auth.Metadata["codex_device_fingerprint"] != mode || auth.Metadata["operator_note"] != "keep" ||
					!reflect.DeepEqual(auth.Metadata["siwc"], initial["siwc"]) || auth.Metadata["use_siwc"] != false {
					t.Error("independent credential or operator setting changed during save")
				}
				fields := maps.Clone(auth.Metadata)
				delete(fields, "codex_device_fingerprint")
				if index == 0 {
					first = fields
				} else if !reflect.DeepEqual(first, fields) {
					t.Errorf("%s changed credentials or settings during a mode-only save", mode)
				}
				auth.Attributes["base_url"] = server.URL
				fingerprintRunHTTP(t, t.Context(), NewCodexExecutor(&config.Config{}), auth, req, opts, false)
				response := <-wire
				bearer := response.headers.Get("Authorization")
				account := response.headers.Get("ChatGPT-Account-ID")
				bodyID := ojson.GetBytes(response.body, "client_metadata.x-codex-installation-id").String()
				headerID := ojson.Get(response.headers.Get("X-Codex-Turn-Metadata"), "installation_id").String()
				wantID := "client-device"
				if mode == "device" {
					wantID = tc.device
				}
				identity := map[string]any{}
				for _, key := range []string{"account_id", "chatgpt_user_id", "plan_type", "chatgpt_plan_type", "plan_type_defaulted", "id_token"} {
					if value, present := fields[key]; present {
						identity[key] = value
					}
				}
				if savedToken, ok := identity["id_token"].(string); ok && savedToken != "" {
					switch savedToken {
					case token:
						identity["id_token"] = "initial"
					case token + "2":
						identity["id_token"] = "reissued-initial"
					case foreignToken:
						identity["id_token"] = "distinct-account"
					default:
						identity["id_token"] = "new-member"
					}
				}
				persisted, err := json.Marshal(identity)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("save=%d mode=%s bearer=%q account=%q body_installation=%q turn_header_installation=%q persisted=%s",
					index+1, mode, bearerAliases[bearer], account, bodyID, headerID, persisted)
				if bearer != "Bearer "+tc.bearer || account != tc.account || bodyID != wantID || headerID != wantID {
					t.Errorf("%s: bearer matches=%t, expected account %q and installation %q", mode, bearer == "Bearer "+tc.bearer, tc.account, wantID)
				}
			}
		})
	}
}

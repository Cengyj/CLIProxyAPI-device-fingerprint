package cliproxy

import (
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestHomeCodexIdentityPolicyPreservesOAuthScope(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   string
		want    config.CodexConvergenceMode
		invalid bool
	}{
		{name: "device", value: "device", want: config.CodexConvergenceDevice},
		{name: "session_rejected", value: "session", invalid: true},
		{name: "full_rejected", value: "full", invalid: true},
		{name: "explicit_off", value: "off", want: config.CodexConvergenceOff},
		{name: "missing_is_default_off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Staging reads plugin tasks even when plugins are disabled. Reuse the
			// existing local RESP fixture; no external Home service is required.
			client, statusWrites := newHomePluginTaskTestClient(t, nil, 0)
			base := &config.Config{
				Host: "127.0.0.1", Port: 8317,
				ServerID: "11111111-1111-4111-8111-111111111111",
				TLS:      config.TLSConfig{Enable: true, Cert: "local-cert", Key: "local-key"},
				Home:     config.HomeConfig{Enabled: true, Host: "local-home", Port: 6379, NodeID: "local-node"},
				Codex:    config.CodexConfig{IdentityConvergence: config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice}},
			}
			baseBefore := base.CloneForRuntime()
			service := &Service{cfg: base}
			raw := "config-version: 8\nserver:\n  host: 192.0.2.2\n  port: 9999\n  server-id: 22222222-2222-4222-8222-222222222222\n  tls:\n    enable: true\n    cert: remote-cert\n    key: remote-key\n"
			if tc.value != "" {
				raw += "oauth:\n  providers:\n    codex:\n      identity-convergence:\n        mode: " + tc.value + "\n"
			}
			remote, errParse := config.ParseConfigBytes([]byte(raw))
			if tc.invalid {
				if errParse == nil || service.cfg != base || !reflect.DeepEqual(base, baseBefore) || statusWrites.Load() != 0 {
					t.Fatal("invalid remote mode entered staging or changed active state")
				}
				return
			}
			if errParse != nil {
				t.Fatal(errParse)
			}
			remoteBefore := remote.CloneForRuntime()
			work, errStage := service.stageHomeOverlayWithClient(t.Context(), remote, client)
			if errStage != nil {
				t.Fatal(errStage)
			}
			if work == nil || work.config == nil || work.committed {
				t.Fatal("staging did not produce an uncommitted configuration")
			}
			staged := work.config
			if staged.Codex.IdentityConvergence.Mode != tc.want {
				t.Fatalf("staged mode=%q, want %q", staged.Codex.IdentityConvergence.Mode, tc.want)
			}
			if got := staged.OAuthOnlyFields["codex.identity-convergence.mode"]; got != (tc.value != "") {
				t.Fatalf("OAuth scope marker=%t for remote value %q", got, tc.value)
			}
			if staged.Host != base.Host || staged.Port != base.Port || staged.ServerID != base.ServerID || staged.TLS != base.TLS || staged.Home != base.Home {
				t.Fatal("remote overlay changed local listener or node identity")
			}
			if staged.ForAPIKey().Codex.IdentityConvergence.Mode != "" {
				t.Fatal("API-key configuration inherited the OAuth convergence mode")
			}
			if service.cfg != base || !reflect.DeepEqual(base, baseBefore) || !reflect.DeepEqual(remote, remoteBefore) {
				t.Fatal("staging or API-key filtering mutated an input configuration")
			}
			if got := statusWrites.Load(); got != 0 {
				t.Fatalf("uncommitted staging wrote %d plugin statuses", got)
			}
			t.Logf("remote_mode=%q staged_mode=%q api_key_mode=empty local_identity_preserved=true model_sends=0 stage_committed=false", tc.value, staged.Codex.IdentityConvergence.Mode)
		})
	}
}

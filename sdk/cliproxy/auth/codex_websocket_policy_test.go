package auth

import (
	"context"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexConvergenceWebsocketLivePolicy(t *testing.T) {
	manager := NewManager(nil, nil, nil)
	auth := &Auth{ID: "fixture", Provider: "codex", Metadata: map[string]any{"account_id": "account", "access_token": "test-token"}}
	ctx := WithWebsocketConvergencePolicy(t.Context(), manager.CodexConvergencePolicySnapshot)
	for _, mode := range []config.CodexConvergenceMode{"", config.CodexConvergenceDevice, config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: mode, InstallationID: "configured-installation"}
			cfg.CodexHeaderDefaults = config.CodexHeaderDefaults{UserAgent: "configured-agent", Version: "0.114.0", Originator: "configured-origin"}
			manager.SetConfig(cfg)
			snapshot, available := WebsocketConvergencePolicy(ctx, auth, false)
			want := mode
			if want == "" {
				want = config.CodexConvergenceOff
			}
			if !available || snapshot.Mode != want {
				t.Fatalf("live policy = %+v available=%t, want mode=%s", snapshot, available, want)
			}
			if want == config.CodexConvergenceOff {
				if snapshot.Identity != (config.CodexIdentityConvergenceConfig{}) || snapshot.HeaderDefaults != (config.CodexHeaderDefaults{}) {
					t.Fatal("off lookup returned identity settings")
				}
			} else {
				if snapshot.Identity.InstallationID != "configured-installation" || snapshot.HeaderDefaults.Version != "0.114.0" {
					t.Fatal("on lookup lost connection-bound configuration")
				}
				snapshot.Identity.InstallationID = "mutated-caller-copy"
				snapshot.HeaderDefaults.Version = "mutated-caller-copy"
				again, _ := WebsocketConvergencePolicy(ctx, auth, false)
				if again.Identity.InstallationID != "configured-installation" || again.HeaderDefaults.Version != "0.114.0" {
					t.Fatal("snapshot shared mutable configuration")
				}
			}
		})
	}
	for _, test := range []struct {
		name, override string
		apiKey, siwc   bool
		want           config.CodexConvergenceMode
	}{
		{name: "credential_off", override: "off", want: config.CodexConvergenceOff},
		{name: "credential_device", override: "device", want: config.CodexConvergenceDevice},
		{name: "actual_siwc", override: "device", siwc: true, want: config.CodexConvergenceOff},
		{name: "api_key", override: "device", apiKey: true, want: config.CodexConvergenceOff},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := auth.Clone()
			current.Metadata[config.CodexConvergenceMetadataKey] = test.override
			if test.apiKey {
				current.Attributes = map[string]string{"api_key": "synthetic-key"}
			}
			got, available := WebsocketConvergencePolicy(ctx, current, test.siwc)
			if !available || got.Mode != test.want {
				t.Fatalf("actual branch policy = %+v, want %s", got, test.want)
			}
		})
	}
	for _, empty := range []context.Context{nil, context.Background(), WithWebsocketConvergencePolicy(context.Background(), nil)} {
		if _, available := WebsocketConvergencePolicy(empty, auth, false); available {
			t.Fatal("absent lookup was reported as a live policy")
		}
	}
	var nilManager *Manager
	if got := nilManager.CodexConvergencePolicySnapshot(nil, false); got.Mode != config.CodexConvergenceOff {
		t.Fatal("nil manager did not preserve off")
	}
}

func TestCodexConvergenceWebsocketPolicyConcurrentPublication(t *testing.T) {
	manager := NewManager(nil, nil, nil)
	auth := &Auth{ID: "fixture", Provider: "codex"}
	ctx := WithWebsocketConvergencePolicy(t.Context(), manager.CodexConvergencePolicySnapshot)
	configs := make([]*config.Config, 2)
	for i, id := range []string{"version-a", "version-b"} {
		cfg := &config.Config{}
		cfg.Codex.IdentityConvergence = config.CodexIdentityConvergenceConfig{Mode: config.CodexConvergenceDevice, InstallationID: config.CodexInstallationID(id)}
		cfg.CodexHeaderDefaults.Version = id
		configs[i] = cfg
	}
	manager.SetConfig(configs[0])
	start := make(chan struct{})
	var group sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			for i := 0; i < 200; i++ {
				got, available := WebsocketConvergencePolicy(ctx, auth, false)
				if !available || string(got.Identity.InstallationID) != got.HeaderDefaults.Version || got.Mode != config.CodexConvergenceDevice {
					t.Errorf("mixed policy snapshot: %+v", got)
					return
				}
			}
		}()
	}
	close(start)
	for i := 0; i < 200; i++ {
		manager.SetConfig(configs[i%2])
	}
	group.Wait()
}

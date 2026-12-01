package auth

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

// Issue5783's independent refresh partitions also apply to registered files.
// Persist each accepted result so a safe memory merge cannot hide an unsafe
// full patch replay at the file-store boundary.
func TestCodexFileCredentialPartialRefreshPartitions(t *testing.T) {
	for _, trigger := range []string{"direct", "force"} {
		for _, failed := range []string{"outer", "siwc"} {
			for _, change := range []string{"token", "identity", "mode", "disable"} {
				t.Run(trigger+"/"+failed+"/"+change, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "file.json")
					a := &Auth{ID: "file.json", Provider: "codex", Status: StatusActive,
						Attributes: map[string]string{AttributePath: path, AttributeSourceBackend: AuthSourceFile},
						Metadata:   map[string]any{"type": "codex", "access_token": "old-outer", "refresh_token": "old-outer-refresh", "account_id": "account", "chatgpt_user_id": "old-member", "expired": "2099-01-01T00:00:00Z", "codex_device_fingerprint": "device", "siwc": map[string]any{"access_token": "old-siwc", "refresh_token": "old-siwc-refresh", "client_id": "old-client", "device_id": "old-device", "expired": "2099-01-01T00:00:00Z"}}}
					data, _ := json.Marshal(a.Metadata)
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
					a.BindFileSnapshot(path, data)
					m := NewManager(&callbackAuthStore{save: func(a *Auth) error { _, err := PersistCodexAuthFile(t.Context(), path, a); return err }}, nil, nil)
					base, err := m.Register(t.Context(), a)
					if err != nil || base.CodexFileCredentialDone() == nil {
						t.Fatalf("file registration: %v", err)
					}
					var current *Auth
					refresh := func(selected *Auth) (*Auth, error) {
						current, _, err = m.Modify(t.Context(), base.ID, base.RegistrationEpoch, func(a *Auth) error {
							switch change {
							case "token":
								if failed == "outer" {
									a.Metadata["access_token"], a.Metadata["refresh_token"] = "new-outer", "new-outer-refresh"
								} else {
									s := a.Metadata["siwc"].(map[string]any)
									s["access_token"], s["refresh_token"] = "new-siwc", "new-siwc-refresh"
								}
							case "identity":
								if failed == "outer" {
									a.Metadata["chatgpt_user_id"] = "new-member"
								} else {
									a.Metadata["siwc"].(map[string]any)["client_id"] = "new-client"
								}
							case "mode":
								a.Metadata["codex_device_fingerprint"] = "full"
							case "disable":
								a.Disabled, a.Status = true, StatusDisabled
							}
							// The watcher publishes an actual disk edit. A runtime-only
							// metadata edit could instead be reconciled back from disk.
							data, err := json.Marshal(a.Metadata)
							if err != nil {
								return err
							}
							if err = os.WriteFile(path, data, 0600); err != nil {
								return err
							}
							return nil
						})
						if err != nil {
							t.Fatal(err)
						}
						updated := selected.Clone()
						var outerErr, siwcErr error
						failure := errors.New(`token refresh failed with status 401: {"error":{"code":"refresh_token_reused"}}`)
						if failed == "outer" {
							s := updated.Metadata["siwc"].(map[string]any)
							s["access_token"], s["refresh_token"] = "rotated-siwc", "rotated-siwc-refresh"
							outerErr = failure
						} else {
							updated.Metadata["access_token"], updated.Metadata["refresh_token"] = "rotated-outer", "rotated-outer-refresh"
							siwcErr = codex.WrapSIWCRefreshError(failure)
						}
						updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(selected.Metadata, updated.Metadata, failed == "siwc", failed == "outer")
						updated.CodexRefreshPatch.SetPartitionErrors(outerErr, siwcErr)
						return updated, nil
					}
					if trigger == "force" {
						m.RegisterExecutor(&codexPartialRefreshExecutor{unauthorizedRefreshExecutor: unauthorizedRefreshExecutor{id: "codex"}, refresh: refresh})
						_, err = m.ForceRefreshAuth(t.Context(), base.ID)
					} else {
						updated, _ := refresh(base.Clone())
						_, err = m.UpdateRefreshedAuth(t.Context(), base, updated)
					}
					if err != nil {
						t.Fatalf("independent successful partition was lost: %v", err)
					}
					after, _ := m.GetByID(base.ID)
					check := func(label string, metadata map[string]any) {
						t.Helper()
						wantOuter, wantSIWC := current.Metadata["access_token"], current.Metadata["siwc"].(map[string]any)["access_token"]
						if failed == "outer" {
							wantSIWC = "rotated-siwc"
						} else {
							wantOuter = "rotated-outer"
						}
						if metadata["access_token"] != wantOuter || metadata["siwc"].(map[string]any)["access_token"] != wantSIWC || metadata["chatgpt_user_id"] != current.Metadata["chatgpt_user_id"] || metadata["siwc"].(map[string]any)["client_id"] != current.Metadata["siwc"].(map[string]any)["client_id"] {
							t.Fatalf("%s lost successful partition or overwrote replacement: %#v", label, metadata)
						}
					}
					check("memory", after.Metadata)
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if current.CodexFileCredentialDone() == base.CodexFileCredentialDone() {
						t.Fatal("fixture did not replace the selected file lifetime")
					}
					var disk map[string]any
					if err = json.Unmarshal(raw, &disk); err != nil {
						t.Fatal(err)
					}
					check("disk", disk)
					wantRejected := change == "mode" || change == "disable"
					if after.RequiresSignIn != wantRejected || (after.RejectedRefreshToken != "" || after.RejectedSIWCRefreshToken != "") != wantRejected {
						t.Fatalf("failed partition outcome crossed identity boundary: signIn=%v outer=%q siwc=%q", after.RequiresSignIn, after.RejectedRefreshToken, after.RejectedSIWCRefreshToken)
					}
					if after.Disabled != current.Disabled || after.Metadata["codex_device_fingerprint"] != current.Metadata["codex_device_fingerprint"] {
						t.Fatal("refresh lost administrator settings")
					}
				})
			}
		}
	}
}

func TestCodexFileCredentialPartialRefreshRejectsForeignResult(t *testing.T) {
	makeAuth := func() *Auth {
		a := codexFileObservation()
		a.Metadata["siwc"] = map[string]any{"access_token": "siwc", "refresh_token": "siwc-refresh"}
		return a
	}
	owner, other := NewManager(nil, nil, nil), NewManager(nil, nil, nil)
	base, err := owner.Register(t.Context(), makeAuth())
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := other.Register(t.Context(), makeAuth())
	if err != nil {
		t.Fatal(err)
	}
	updated := foreign.Clone()
	updated.Metadata["siwc"].(map[string]any)["access_token"] = "foreign-rotation"
	updated.CodexRefreshPatch = codex.NewCredentialRefreshPatch(foreign.Metadata, updated.Metadata, false, true)
	current, _, err := owner.Modify(t.Context(), base.ID, base.RegistrationEpoch, func(a *Auth) error {
		a.Metadata["chatgpt_user_id"] = "new-member"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	saves := 0
	owner.SetStore(&callbackAuthStore{save: func(*Auth) error { saves++; return nil }})
	_, err = owner.UpdateRefreshedAuth(t.Context(), base, updated)
	after, _ := owner.GetByID(base.ID)
	if err == nil || saves != 0 || !reflect.DeepEqual(current, after) {
		t.Fatal("partial refresh erased the original result's foreign registration before validating it")
	}
}

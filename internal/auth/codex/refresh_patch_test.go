package codex

import (
	"reflect"
	"testing"
)

func TestCredentialRefreshPatchChecksPartitionsIndependently(t *testing.T) {
	for _, rotated := range []string{"outer", "siwc"} {
		t.Run(rotated, func(t *testing.T) {
			before := map[string]any{
				"access_token": "outer-old", "refresh_token": "outer-ref-old", "last_refresh": "2026-10-12T12:00:00Z",
				"siwc": map[string]any{"access_token": "siwc-old", "refresh_token": "siwc-ref-old", "last_refresh": "2026-10-12T12:00:00Z"},
			}
			after := cloneStringAnyMap(before)
			after["access_token"], after["refresh_token"] = "outer-new", "outer-ref-new"
			after["siwc"].(map[string]any)["access_token"] = "siwc-new"
			after["siwc"].(map[string]any)["refresh_token"] = "siwc-ref-new"
			patch := NewCredentialRefreshPatch(before, after, true, true)
			disk := cloneStringAnyMap(before)
			wantOuter, wantSIWC := "outer-ref-new", "siwc-ref-new"
			if rotated == "outer" {
				disk["access_token"], disk["refresh_token"] = "outer-bound", "outer-ref-bound"
				wantOuter = "outer-ref-bound"
			} else {
				disk["siwc"].(map[string]any)["access_token"] = "siwc-bound"
				disk["siwc"].(map[string]any)["refresh_token"] = "siwc-ref-bound"
				wantSIWC = "siwc-ref-bound"
			}
			// Changing source/result maps later must not mutate the immutable patch.
			before["refresh_token"] = "mutated-before"
			after["refresh_token"] = "mutated-after"
			saved := patch.Apply(disk)
			if saved["refresh_token"] != wantOuter || saved["siwc"].(map[string]any)["refresh_token"] != wantSIWC {
				t.Fatalf("partition version check lost a valid refresh or overwrote a bind: %#v", saved)
			}
		})
	}
}

func TestCredentialRefreshPatchOuterMetadataDoesNotBlockRotation(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		for _, fields := range [][]string{nil, {"client_id"}, {"device_id"}, {"client_id", "device_id"}} {
			name := "absent"
			for _, field := range fields {
				name += "_" + field
			}
			t.Run(mode+"/"+name, func(t *testing.T) {
				before := map[string]any{"access_token": "old-access", "refresh_token": "old-refresh", "id_token": "old-id", "account_id": "account", "chatgpt_user_id": "user", "codex_convergence_mode": mode, "priority": 7, "weight": 3}
				for _, field := range fields {
					before[field] = "preserved-" + field
				}
				after := cloneStringAnyMap(before)
				after["access_token"], after["refresh_token"], after["id_token"] = "new-access", "new-refresh", "new-id"
				patch := NewCredentialRefreshPatchWithDiskBaseline(before, before, after, true, false, mode != "off")
				if mode == "off" && len(fields) > 0 {
					if patch.CanApplyTo(before) || !reflect.DeepEqual(patch.Apply(before), before) {
						t.Fatal("off changed the original client/device version rejection")
					}
					return
				}
				if !patch.CanApplyTo(before) {
					t.Fatal("unrelated outer metadata made the refresh patch inapplicable")
				}
				got := patch.Apply(before)
				if !reflect.DeepEqual(got, after) {
					t.Fatal("outer refresh did not rotate tokens while retaining metadata")
				}
				if !patch.CanApplyTo(got) || !reflect.DeepEqual(patch.Apply(got), got) {
					t.Fatal("a persisted refresh patch is not stable on repeat application")
				}
				if before["access_token"] != "old-access" {
					t.Fatal("refresh patch mutated its input snapshot")
				}
			})
		}
	}
}

func TestCredentialRefreshPatchPreservesConcurrentOuterMetadataEdits(t *testing.T) {
	for _, field := range []string{"client_id", "device_id", "codex_convergence_mode", "chatgpt_user_id", "priority", "weight"} {
		for _, operation := range []string{"add", "replace", "delete"} {
			t.Run(field+"/"+operation, func(t *testing.T) {
				before := map[string]any{"access_token": "old-access", "refresh_token": "old-refresh", "id_token": "old-id", "account_id": "account"}
				if operation != "add" {
					before[field] = "old-value"
				}
				after := cloneStringAnyMap(before)
				after["access_token"], after["refresh_token"] = "new-access", "new-refresh"
				patch := NewCredentialRefreshPatchWithDiskBaseline(before, before, after, true, false, true)
				disk := cloneStringAnyMap(before)
				if operation == "delete" {
					delete(disk, field)
				} else {
					disk[field] = "operator-new-value"
				}
				want := cloneStringAnyMap(disk)
				want["access_token"], want["refresh_token"] = "new-access", "new-refresh"
				if !patch.CanApplyTo(disk) || !reflect.DeepEqual(patch.Apply(disk), want) {
					t.Fatal("concurrent metadata edit blocked rotation or was overwritten")
				}
			})
		}
	}
}

func TestCredentialRefreshPatchOuterRotationStillRejectsChangedGrant(t *testing.T) {
	for _, key := range []string{"access_token", "refresh_token", "id_token", "account_id"} {
		t.Run(key, func(t *testing.T) {
			before := map[string]any{"access_token": "old-access", "refresh_token": "old-refresh", "id_token": "old-id", "account_id": "account", "client_id": "client", "device_id": "device"}
			after := cloneStringAnyMap(before)
			after["access_token"], after["refresh_token"] = "new-access", "new-refresh"
			patch := NewCredentialRefreshPatchWithDiskBaseline(before, before, after, true, false, true)
			disk := cloneStringAnyMap(before)
			disk[key] = "concurrent-credential"
			if patch.CanApplyTo(disk) || !reflect.DeepEqual(patch.Apply(disk), disk) {
				t.Fatalf("outer refresh overwrote concurrent %s replacement", key)
			}
		})
	}
}

func TestCredentialRefreshPatchSIWCClientDeviceBindingIsUnchanged(t *testing.T) {
	for _, key := range []string{"client_id", "device_id"} {
		t.Run(key, func(t *testing.T) {
			before := map[string]any{"client_id": "outer-client", "siwc": map[string]any{"access_token": "old-access", "refresh_token": "old-refresh", "client_id": "siwc-client", "device_id": "siwc-device"}}
			after := cloneStringAnyMap(before)
			after["siwc"].(map[string]any)["access_token"] = "new-access"
			after["siwc"].(map[string]any)["refresh_token"] = "new-refresh"
			patch := NewCredentialRefreshPatchWithDiskBaseline(before, before, after, false, true)
			if !patch.CanApplyTo(before) || !reflect.DeepEqual(patch.Apply(before), after) {
				t.Fatal("unchanged SIWC binding failed to refresh")
			}
			disk := cloneStringAnyMap(before)
			disk["siwc"].(map[string]any)[key] = "changed-binding"
			if patch.CanApplyTo(disk) || !reflect.DeepEqual(patch.Apply(disk), disk) {
				t.Fatal("SIWC refresh overwrote changed client/device binding")
			}
		})
	}
}

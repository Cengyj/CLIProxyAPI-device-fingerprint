package auth

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

func TestCodexFingerprintRuntimeSavePreservesOperatorFileUpdate(t *testing.T) {
	for _, storageBacked := range []bool{false, true} {
		for _, change := range []string{"installation-and-application", "mode-off", "remove-overrides", "first-enable"} {
			for _, action := range []string{"result", "prepare", "refresh", "metadata"} {
				name := change + "/metadata"
				if storageBacked {
					name = change + "/token-storage"
				}
				name += "/" + action
				t.Run(name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "auth.json")
					stale := codexFingerprintSDKAuth(path)
					if change != "first-enable" {
						stale.Metadata[codex.FingerprintMetadataKey] = map[string]any{
							"mode": "session", "seed": codexFingerprintSDKSeed, "algorithm_version": 1,
						}
					}
					if change == "remove-overrides" {
						stale.Metadata[codex.FingerprintMetadataKey].(map[string]any)["installation_id"] = "old-installation"
						stale.Metadata["headers"] = map[string]any{"User-Agent": "old-application/1.0"}
					}
					if storageBacked {
						stale.Storage = &codex.CodexTokenStorage{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh"}
					}
					if errWrite := codex.WriteJSONFileAtomic(path, stale.Metadata); errWrite != nil {
						t.Fatal(errWrite)
					}
					m := NewManager(&simpleCodexDiskStore{path: path}, nil, nil)
					registered, errRegister := m.Register(WithSkipPersist(t.Context()), stale)
					if errRegister != nil {
						t.Fatal(errRegister)
					}
					operator := registered.Clone()
					if change == "first-enable" {
						operator.Metadata[codex.FingerprintMetadataKey] = map[string]any{
							"mode": "session", "seed": codexFingerprintSDKSeed, "algorithm_version": 1,
						}
					}
					switch change {
					case "installation-and-application", "first-enable":
						operator.Metadata[codex.FingerprintMetadataKey].(map[string]any)["installation_id"] = "operator-installation"
						operator.Metadata["headers"] = map[string]any{"User-Agent": "operator-application/1.0", "X-Operator-Field": "preserved"}
					case "mode-off":
						operator.Metadata[codex.FingerprintMetadataKey].(map[string]any)["mode"] = "off"
					case "remove-overrides":
						delete(operator.Metadata[codex.FingerprintMetadataKey].(map[string]any), "installation_id")
						delete(operator.Metadata, "headers")
					}
					if errWrite := codex.WriteJSONFileAtomic(path, operator.Metadata); errWrite != nil {
						t.Fatal(errWrite)
					}
					// The request completes before the watcher can publish the file edit.
					saveCodexFingerprintTestRuntime(t, m, registered, action)
					raw, errRead := os.ReadFile(path)
					if errRead != nil {
						t.Fatal(errRead)
					}
					var saved map[string]any
					if errDecode := json.Unmarshal(raw, &saved); errDecode != nil {
						t.Fatal(errDecode)
					}
					current, _ := m.GetByID(registered.ID)
					for _, key := range []string{codex.FingerprintMetadataKey, "headers"} {
						want, wantPresent := operator.Metadata[key]
						got, gotPresent := saved[key]
						if wantPresent != gotPresent || !sameCodexFingerprintPersistValue(want, got) {
							t.Fatalf("runtime result save overwrote operator %s", key)
						}
						if got, present := current.Metadata[key]; present != wantPresent || !sameCodexFingerprintPersistValue(want, got) {
							t.Fatalf("runtime result save published stale %s", key)
						}
					}
					// A subsequent explicit configuration update retains its intent.
					configured := current.Clone()
					configured.Metadata[codex.FingerprintMetadataKey].(map[string]any)["mode"] = "full"
					configured.Metadata[codex.FingerprintMetadataKey].(map[string]any)["installation_id"] = "explicit-installation"
					configured.Metadata["headers"] = map[string]any{"User-Agent": "explicit-application/1.0"}
					updated, errUpdate := m.Update(t.Context(), configured)
					if errUpdate != nil {
						t.Fatal(errUpdate)
					}
					if got := updated.Metadata[codex.FingerprintMetadataKey].(map[string]any); got["mode"] != "full" || got["installation_id"] != "explicit-installation" {
						t.Fatal("explicit configuration update lost its fingerprint edits")
					}
					if !sameCodexFingerprintPersistValue(updated.Metadata["headers"], configured.Metadata["headers"]) {
						t.Fatal("explicit configuration update lost its application override")
					}
				})
			}
		}
	}
}

func saveCodexFingerprintTestRuntime(t *testing.T, m *Manager, registered *Auth, action string) {
	t.Helper()
	updated := registered.Clone()
	updated.Metadata["runtime_probe"] = "saved"
	switch action {
	case "result":
		m.MarkResult(t.Context(), Result{AuthID: registered.ID, Provider: "codex", Model: "test-model", Success: true})
	case "prepare":
		if _, errPrepare := m.UpdatePreparedAuth(t.Context(), registered, updated); errPrepare != nil {
			t.Fatal(errPrepare)
		}
	case "refresh":
		if _, errRefresh := m.UpdateRefreshedAuth(t.Context(), registered, updated); errRefresh != nil {
			t.Fatal(errRefresh)
		}
	case "metadata":
		if saved, _ := m.PersistMetadataEntry(t.Context(), registered.ID, registered.RegistrationEpoch, "runtime_probe", "saved", nil); !saved {
			t.Fatal("runtime metadata save failed")
		}
	default:
		t.Fatalf("unknown runtime save action %s", action)
	}
}

func TestCodexFingerprintRuntimeSaveRejectsInvalidDiskUpdate(t *testing.T) {
	for _, storageBacked := range []bool{false, true} {
		t.Run(map[bool]string{false: "metadata", true: "token-storage"}[storageBacked], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "auth.json")
			stale := codexFingerprintSDKAuth(path)
			stale.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "session", "seed": codexFingerprintSDKSeed, "algorithm_version": 1}
			if storageBacked {
				stale.Storage = &codex.CodexTokenStorage{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh"}
			}
			m := NewManager(&simpleCodexDiskStore{path: path}, nil, nil)
			registered, errRegister := m.Register(WithSkipPersist(t.Context()), stale)
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			invalid := registered.Clone()
			invalid.Metadata[codex.FingerprintMetadataKey].(map[string]any)["seed"] = "invalid-seed"
			if errWrite := codex.WriteJSONFileAtomic(path, invalid.Metadata); errWrite != nil {
				t.Fatal(errWrite)
			}
			before, errRead := os.ReadFile(path)
			if errRead != nil {
				t.Fatal(errRead)
			}
			m.MarkResult(t.Context(), Result{AuthID: registered.ID, Provider: "codex", Model: "test-model", Success: true})
			current, _ := m.GetByID(registered.ID)
			if !sameCodexFingerprintPersistValue(current.Metadata[codex.FingerprintMetadataKey], registered.Metadata[codex.FingerprintMetadataKey]) {
				t.Fatal("invalid operator edit displaced the last valid runtime configuration")
			}
			after, errRead := os.ReadFile(path)
			if errRead != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("runtime save rewrote an invalid operator edit")
			}
		})
	}
}

func TestCodexFingerprintRuntimeSavePreservesLegacyPersistenceWithoutFeature(t *testing.T) {
	for _, apiKey := range []bool{false, true} {
		t.Run(map[bool]string{false: "default-off", true: "api-key"}[apiKey], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "auth.json")
			stale := codexFingerprintSDKAuth(path)
			stale.Metadata["headers"] = map[string]any{"User-Agent": "old-application/1.0"}
			if apiKey {
				stale.Attributes[AttributeAuthKind] = AuthKindAPIKey
				stale.Metadata[codex.FingerprintMetadataKey] = map[string]any{"mode": "session", "seed": codexFingerprintSDKSeed, "algorithm_version": 1}
			}
			m := NewManager(&simpleCodexDiskStore{path: path}, nil, nil)
			registered, errRegister := m.Register(WithSkipPersist(t.Context()), stale)
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			operator := registered.Clone()
			operator.Metadata["headers"] = map[string]any{"User-Agent": "external-application/1.0"}
			if errWrite := codex.WriteJSONFileAtomic(path, operator.Metadata); errWrite != nil {
				t.Fatal(errWrite)
			}
			m.MarkResult(t.Context(), Result{AuthID: registered.ID, Provider: "codex", Model: "test-model", Success: true})
			raw, errRead := os.ReadFile(path)
			if errRead != nil {
				t.Fatal(errRead)
			}
			var saved map[string]any
			if errDecode := json.Unmarshal(raw, &saved); errDecode != nil {
				t.Fatal(errDecode)
			}
			if !sameCodexFingerprintPersistValue(saved["headers"], stale.Metadata["headers"]) {
				t.Fatal("fingerprint runtime policy changed the legacy persistence path")
			}
		})
	}
}

func TestCodexFingerprintDormantRuntimeSaveSkipsIdentityValidation(t *testing.T) {
	for _, storageBacked := range []bool{false, true} {
		t.Run(map[bool]string{false: "metadata", true: "token-storage"}[storageBacked], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "auth.json")
			stale := codexFingerprintSDKAuth(path)
			stale.Metadata[codex.FingerprintMetadataKey] = map[string]any{
				"mode": "off", "seed": "inactive-malformed-seed", "algorithm_version": "inactive-malformed-version",
			}
			if storageBacked {
				stale.Storage = &codex.CodexTokenStorage{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh"}
			}
			if errWrite := codex.WriteJSONFileAtomic(path, stale.Metadata); errWrite != nil {
				t.Fatal(errWrite)
			}
			original := stale.Clone()
			// An existing inactive snapshot is passively saved. The deliberately
			// malformed dormant identity proves no full identity validator ran.
			runtimeCtx := withCodexRuntimeSaveContext(t.Context(), stale)
			if handled, errSave := PersistCodexAuthFile(runtimeCtx, path, stale); errSave != nil || !handled {
				t.Fatalf("inactive runtime save validated identity: %v", errSave)
			}
			if !sameCodexFingerprintPersistValue(stale.Metadata[codex.FingerprintMetadataKey], original.Metadata[codex.FingerprintMetadataKey]) {
				t.Fatal("inactive runtime save repaired identity")
			}
			// Explicit configuration writes still reject malformed dormant data.
			if _, errSave := PersistCodexAuthFile(t.Context(), path, original); errSave == nil {
				t.Fatal("explicit configuration write accepted invalid dormant identity")
			}
		})
	}
}

func sameCodexFingerprintPersistValue(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && reflect.DeepEqual(left, right)
}

func TestCodexFingerprintRuntimeExtensionNumbers(t *testing.T) {
	const extra = `{"n":9007199254740993,"items":[-0,1.234567890123456789e-35]}`
	for _, kind := range []string{"metadata", "storage", "refresh", "siwc-refresh"} {
		for _, mode := range []string{"off", "session"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "fixture.json")
				src := `{"type":"codex","access_token":"fixture","refresh_token":"fixture-refresh","codex_fingerprint":{"mode":"` + mode + `","future":` + extra + `},"siwc":{"access_token":"secondary","future":` + extra + `},"extension":` + extra + `}`
				if err := os.WriteFile(path, []byte(src), 0600); err != nil {
					t.Fatal(err)
				}
				a := codexFingerprintSDKAuth(path)
				if err := json.Unmarshal([]byte(src), &a.Metadata); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "storage":
					a.Storage = &codex.CodexTokenStorage{AccessToken: "fixture", RefreshToken: "fixture-refresh"}
				case "siwc-refresh":
					next := a.Clone()
					next.Metadata["siwc"].(map[string]any)["access_token"] = "changed"
					a.CodexRefreshPatch = codex.NewCredentialRefreshPatch(a.Metadata, next.Metadata, false, true)
				case "refresh":
					next := a.Clone()
					next.Metadata["access_token"] = "updated"
					a.CodexRefreshPatch = codex.NewCredentialRefreshPatch(a.Metadata, next.Metadata, true, false)
				}
				a.Metadata["note"] = "runtime-save"
				handled, err := PersistCodexAuthFile(withCodexRuntimeSaveContext(t.Context(), a), path, a)
				if !handled || err != nil {
					t.Fatalf("save: handled=%v err=%v", handled, err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, field := range []string{"codex_fingerprint.future", "siwc.future", "extension"} {
					if ojson.GetBytesNoCopy(data, field).Raw != extra {
						t.Errorf("rounded operator field %s", field)
					}
				}
				if ojson.GetBytesNoCopy(data, "codex_fingerprint.seed").Exists() {
					t.Error("created identity on save")
				}
				if kind == "siwc-refresh" {
					if ojson.GetBytesNoCopy(data, "siwc.access_token").Str != "changed" {
						t.Fatal("lost SIWC refresh")
					}
				} else if kind == "refresh" {
					if ojson.GetBytesNoCopy(data, "access_token").Str != "updated" {
						t.Fatal("lost refresh")
					}
				} else if ojson.GetBytesNoCopy(data, "note").Str != "runtime-save" {
					t.Fatal("lost runtime change")
				}
			})
		}
	}
}

// The result path must not rewrite a configured credential just to change
// member order or whitespace. An actual update must still reach the file.
func TestCodexFingerprintRuntimeUnchangedFile(t *testing.T) {
	const extension = `{"big":9007199254740993,"values":[1,2]}`
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runtime.json")
			raw := []byte(`{ "type": "codex", "disabled":false, "access_token":"fixture",
				"codex_fingerprint":{"mode":"` + mode + `","future":` + extension + `},
				"settings":{"order":[1,2],"empty":null} }` + "\n")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			a := codexFingerprintSDKAuth(path)
			a.Metadata = nil
			if err := json.Unmarshal(raw, &a.Metadata); err != nil {
				t.Fatal(err)
			}
			ctx := withCodexRuntimeSaveContext(t.Context(), a)
			save := func() []byte {
				t.Helper()
				if ok, err := PersistCodexAuthFile(ctx, path, a); !ok || err != nil {
					t.Fatalf("save handled=%t err=%v", ok, err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			unchanged := save()
			after, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(before, after) || string(unchanged) != string(raw) {
				t.Error("unchanged runtime result rewrote the credential")
			}
			for _, step := range []struct {
				key   string
				value any
				raw   string
			}{
				{"empty", map[string]any{}, "{}"},
				{"order", []any{2, 1}, "[2,1]"},
				{"order", "changed", `"changed"`},
			} {
				a.Metadata["settings"].(map[string]any)[step.key] = step.value
				got := save()
				if ojson.GetBytesNoCopy(got, "settings."+step.key).Raw != step.raw {
					t.Errorf("dropped change to settings.%s", step.key)
				}
				if ojson.GetBytesNoCopy(got, "codex_fingerprint.future").Raw != extension {
					t.Error("changed precise extension")
				}
			}
		})
	}
}

func BenchmarkCodexFPStableFile(b *testing.B) {
	for _, mode := range []string{"none", "off", "session", "precise"} {
		b.Run(mode, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "synthetic.json")
			a := codexFingerprintSDKAuth(path)
			a.Metadata["disabled"] = false
			if mode != "none" {
				m := mode
				if mode == "precise" {
					m = "session"
				}
				fp := map[string]any{"mode": m, "identity_profile": "isolated-v2", "algorithm_version": 1, "seed": codexFingerprintSDKSeed}
				if mode == "precise" {
					fp["vendor"] = map[string]any{"n": int64(9007199254740993)}
				}
				a.Metadata[codex.FingerprintMetadataKey] = fp
			}
			raw, err := json.Marshal(a.Metadata)
			if err != nil {
				b.Fatal(err)
			}
			if err = os.WriteFile(path, raw, 0600); err != nil {
				b.Fatal(err)
			}
			a.Metadata = nil
			if err = json.Unmarshal(raw, &a.Metadata); err != nil {
				b.Fatal(err)
			}
			ctx := withCodexRuntimeSaveContext(b.Context(), a)
			b.ReportAllocs()
			for b.Loop() {
				if ok, err := PersistCodexAuthFile(ctx, path, a); !ok || err != nil {
					b.Fatalf("save handled=%v err=%v", ok, err)
				}
			}
			if data, errRead := os.ReadFile(path); errRead != nil || string(raw) != string(data) {
				b.Fatal("unchanged runtime result changed file contents")
			}
		})
	}
}

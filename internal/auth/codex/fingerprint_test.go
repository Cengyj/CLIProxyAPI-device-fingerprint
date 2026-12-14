package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

const fingerprintTestSeed = "12345678-1234-4234-9234-123456789abc"

func fingerprintFixture(t *testing.T, path string, fingerprint any) {
	t.Helper()
	doc := ojson.NewDocString(`{"type":"codex","access_token":"synthetic-access","refresh_token":"synthetic-refresh","client_unknown":{"preserve":true}}`)
	if fingerprint != nil {
		if errSet := doc.Set(FingerprintMetadataKey, fingerprint); errSet != nil {
			t.Fatal(errSet)
		}
	}
	if errWrite := os.WriteFile(path, doc.Bytes(), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
}

func readFingerprintFixture(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, errRead := os.ReadFile(path)
	if errRead != nil {
		t.Fatal(errRead)
	}
	var metadata map[string]any
	if errDecode := json.Unmarshal(raw, &metadata); errDecode != nil {
		t.Fatal(errDecode)
	}
	return metadata
}

func TestFingerprintModePriorityAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  config.CodexFingerprintMode
		bad   bool
	}{
		{"inherit_absent", nil, config.CodexFingerprintFull, false},
		{"inherit_null", map[string]any{"mode": nil}, config.CodexFingerprintFull, false},
		{"explicit_off", map[string]any{"mode": " off ", "seed": 99}, config.CodexFingerprintOff, false},
		{"device", map[string]any{"mode": "device"}, config.CodexFingerprintDevice, false},
		{"session", map[string]any{"mode": "session"}, config.CodexFingerprintSession, false},
		{"uppercase", map[string]any{"mode": "SESSION"}, "", true},
		{"empty", map[string]any{"mode": ""}, "", true},
		{"wrong_mode_type", map[string]any{"mode": false}, "", true},
		{"wrong_object_type", 1, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode, errMode := ResolveFingerprintMode(config.CodexFingerprintFull, map[string]any{FingerprintMetadataKey: tc.value})
			if (errMode != nil) != tc.bad || (!tc.bad && mode != tc.want) {
				t.Fatalf("mode=%q error=%v", mode, errMode)
			}
		})
	}
	for _, rawSeed := range []any{nil, "", "00000000-0000-0000-0000-000000000000", strings.ToUpper(fingerprintTestSeed), " " + fingerprintTestSeed, 42, true} {
		_, errResolve := ResolveFingerprintSettings(config.CodexFingerprintDevice, map[string]any{FingerprintMetadataKey: map[string]any{"seed": rawSeed}})
		if errResolve == nil {
			t.Fatalf("accepted invalid seed type/value %T", rawSeed)
		}
	}
	for _, invalid := range []any{"", " leading", "trailing ", "x\r\ny", "设备", strings.Repeat("x", 257), 13, nil} {
		_, errResolve := ResolveFingerprintSettings(config.CodexFingerprintDevice, map[string]any{FingerprintMetadataKey: map[string]any{"seed": fingerprintTestSeed, "installation_id": invalid}})
		if errResolve == nil {
			t.Fatal("accepted invalid installation override")
		}
	}
	for _, invalid := range []any{0, 2, "1", nil, true, 1.5} {
		_, errResolve := ResolveFingerprintSettings(config.CodexFingerprintDevice, map[string]any{FingerprintMetadataKey: map[string]any{"seed": fingerprintTestSeed, "algorithm_version": invalid}})
		if errResolve == nil {
			t.Fatal("accepted invalid algorithm version")
		}
	}
}

func TestFingerprintFileConcurrentInitializationAndLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	fingerprintFixture(t, path, nil)
	var generated atomic.Int32
	originalRandom := fingerprintNewSeed
	fingerprintNewSeed = func() (uuid.UUID, error) {
		generated.Add(1)
		return originalRandom()
	}
	t.Cleanup(func() { fingerprintNewSeed = originalRandom })
	start := make(chan struct{})
	var wg sync.WaitGroup
	settings := make([]FingerprintSettings, 24)
	errorsFound := make(chan error, len(settings))
	for i := range settings {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			metadata, errInitialize := InitializeFingerprintFile(t.Context(), path, config.CodexFingerprintSession)
			if errInitialize != nil {
				errorsFound <- errInitialize
				return
			}
			resolved, errResolve := ResolveFingerprintSettings(config.CodexFingerprintSession, metadata)
			settings[i] = resolved
			if errResolve != nil {
				errorsFound <- errResolve
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errorsFound)
	for errFound := range errorsFound {
		t.Error(errFound)
	}
	if generated.Load() != 1 {
		t.Fatalf("random source calls=%d, want exactly 1 under file lock", generated.Load())
	}
	for _, resolved := range settings {
		if resolved.Seed == uuid.Nil || resolved.Seed != settings[0].Seed || resolved.Generation != settings[0].Generation {
			t.Fatal("concurrent initialization published different identities")
		}
	}
	metadata := readFingerprintFixture(t, path)
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull, config.CodexFingerprintOff, config.CodexFingerprintSession} {
		committed, errInitialize := InitializeFingerprintFile(t.Context(), path, mode)
		if errInitialize != nil {
			t.Fatal(errInitialize)
		}
		resolved, errResolve := ResolveFingerprintSettings(config.CodexFingerprintSession, committed)
		if errResolve != nil || resolved.Seed != settings[0].Seed {
			t.Fatal("mode switch or off/on rotated seed")
		}
	}
	if generated.Load() != 1 {
		t.Fatal("existing identity caused additional random calls")
	}
	old := cloneStringAnyMap(metadata)
	if errReset := ResetFingerprintFile(t.Context(), path); errReset != nil {
		t.Fatal(errReset)
	}
	reset := readFingerprintFixture(t, path)
	resetSettings, _ := ResolveFingerprintSettings(config.CodexFingerprintSession, reset)
	if resetSettings.Seed == settings[0].Seed || resetSettings.Generation == settings[0].Generation {
		t.Fatal("explicit reset did not advance identity")
	}
	for _, merge := range []func(map[string]any, map[string]any) map[string]any{MergeWithDiskMap, MergeCodexCredentialsFromDisk} {
		merged := merge(reset, old)
		resolved, errResolve := ResolveFingerprintSettings(config.CodexFingerprintSession, merged)
		if errResolve != nil || resolved.Seed != resetSettings.Seed {
			t.Fatal("stale snapshot rolled back explicit reset")
		}
		delete(old, FingerprintMetadataKey)
		merged = merge(reset, old)
		resolved, errResolve = ResolveFingerprintSettings(config.CodexFingerprintSession, merged)
		if errResolve != nil || resolved.Seed != resetSettings.Seed {
			t.Fatal("stale snapshot deleted committed seed")
		}
	}
	patchAfter := cloneStringAnyMap(metadata)
	patchAfter["access_token"] = "synthetic-refreshed"
	patched := NewCredentialRefreshPatch(metadata, patchAfter, true, false).Apply(reset)
	resolved, errResolve := ResolveFingerprintSettings(config.CodexFingerprintSession, patched)
	if errResolve != nil || resolved.Seed != resetSettings.Seed {
		t.Fatal("refresh patch changed seed")
	}
	renamed := filepath.Join(filepath.Dir(path), "renamed.json")
	if errRename := os.Rename(path, renamed); errRename != nil {
		t.Fatal(errRename)
	}
	renamedMetadata, errInitialize := InitializeFingerprintFile(t.Context(), renamed, config.CodexFingerprintFull)
	if errInitialize != nil {
		t.Fatal(errInitialize)
	}
	resolved, errResolve = ResolveFingerprintSettings(config.CodexFingerprintFull, renamedMetadata)
	if errResolve != nil || resolved.Seed != resetSettings.Seed {
		t.Fatal("rename rotated identity")
	}
}

func TestFingerprintFileInitializationMultiProcess(t *testing.T) {
	if path := os.Getenv("CLIPROXY_FINGERPRINT_TEST_CHILD"); path != "" {
		committed, errInitialize := InitializeFingerprintFile(context.Background(), path, config.CodexFingerprintSession)
		if errInitialize != nil {
			t.Fatal(errInitialize)
		}
		settings, errResolve := ResolveFingerprintSettings(config.CodexFingerprintSession, committed)
		if errResolve != nil {
			t.Fatal(errResolve)
		}
		fmt.Println("synthetic-fingerprint-winner=" + settings.Seed.String())
		return
	}
	path := filepath.Join(t.TempDir(), "auth.json")
	fingerprintFixture(t, path, nil)
	var wg sync.WaitGroup
	errCommands := make(chan error, 8)
	observedSeeds := make(chan string, 8)
	start := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			cmd := exec.Command(os.Args[0], "-test.run=^TestFingerprintFileInitializationMultiProcess$", "-test.count=1")
			cmd.Env = append(os.Environ(), "CLIPROXY_FINGERPRINT_TEST_CHILD="+path)
			output, errCommand := cmd.CombinedOutput()
			if errCommand != nil {
				errCommands <- fmt.Errorf("initialize child: %w: %s", errCommand, output)
				return
			}
			for _, line := range strings.Split(string(output), "\n") {
				if seed, found := strings.CutPrefix(line, "synthetic-fingerprint-winner="); found {
					observedSeeds <- strings.TrimSpace(seed)
					return
				}
			}
			errCommands <- fmt.Errorf("initialize child did not report its committed synthetic identity")
		}()
	}
	close(start)
	wg.Wait()
	close(errCommands)
	close(observedSeeds)
	for errCommand := range errCommands {
		t.Error(errCommand)
	}
	metadata := readFingerprintFixture(t, path)
	settings, errResolve := ResolveFingerprintSettings(config.CodexFingerprintSession, metadata)
	if errResolve != nil || settings.Seed == uuid.Nil {
		t.Fatalf("cross-process identity not committed: %v", errResolve)
	}
	observedCount := 0
	for seed := range observedSeeds {
		observedCount++
		if seed != settings.Seed.String() {
			t.Fatal("independent processes published different seed values")
		}
	}
	if observedCount != 8 {
		t.Fatalf("observed %d process commits, want 8", observedCount)
	}
	// Every process re-reading the committed file must observe the winner.
	for range 5 {
		result, errInitialize := InitializeFingerprintFile(t.Context(), path, config.CodexFingerprintSession)
		if errInitialize != nil {
			t.Fatal(errInitialize)
		}
		got, _ := ResolveFingerprintSettings(config.CodexFingerprintSession, result)
		if got.Seed != settings.Seed {
			t.Fatal("cross-process seed changed after commit")
		}
	}
}

func TestFingerprintFileReadOnlyAndPersistenceFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	fingerprintFixture(t, path, nil)
	if errChmod := os.Chmod(path, 0o400); errChmod != nil {
		t.Fatal(errChmod)
	}
	if _, errInitialize := InitializeFingerprintFile(t.Context(), path, config.CodexFingerprintSession); errInitialize == nil || !strings.Contains(errInitialize.Error(), "read-only") {
		t.Fatalf("read-only missing seed error=%v", errInitialize)
	}
	if errChmod := os.Chmod(path, 0o600); errChmod != nil {
		t.Fatal(errChmod)
	}
	fingerprintFixture(t, path, map[string]any{"seed": fingerprintTestSeed, "algorithm_version": 1})
	if errChmod := os.Chmod(path, 0o400); errChmod != nil {
		t.Fatal(errChmod)
	}
	if _, errInitialize := InitializeFingerprintFile(t.Context(), path, config.CodexFingerprintSession); errInitialize != nil {
		t.Fatalf("preprovisioned read-only identity unusable: %v", errInitialize)
	}
	if errChmod := os.Chmod(path, 0o600); errChmod != nil {
		t.Fatal(errChmod)
	}
	fingerprintFixture(t, path, nil)
	originalSync := syncTempCredentialFile
	syncTempCredentialFile = func(*os.File) error { return errors.New("injected sync failure") }
	t.Cleanup(func() { syncTempCredentialFile = originalSync })
	if _, errInitialize := InitializeFingerprintFile(t.Context(), path, config.CodexFingerprintSession); errInitialize == nil {
		t.Fatal("initialization published before durable write")
	}
	metadata := readFingerprintFixture(t, path)
	if _, present := metadata[FingerprintMetadataKey]; present {
		t.Fatal("failed persistence changed original file")
	}
}

func TestFingerprintFileOperatorPathsRejectAPIKeysAndForeignProviders(t *testing.T) {
	for _, fixture := range []string{
		`{"type":"codex","api_key":"synthetic-key","codex_fingerprint":{"seed":"12345678-1234-4234-9234-123456789abc","algorithm_version":1}}`,
		`{"type":"claude","access_token":"synthetic-oauth","codex_fingerprint":{"seed":"12345678-1234-4234-9234-123456789abc","algorithm_version":1}}`,
		`{"type":"codex","auth_kind":"apikey","access_token":"synthetic-oauth","codex_fingerprint":{"seed":"12345678-1234-4234-9234-123456789abc","algorithm_version":1}}`,
	} {
		path := filepath.Join(t.TempDir(), "credential.json")
		if errWrite := os.WriteFile(path, []byte(fixture), 0o600); errWrite != nil {
			t.Fatal(errWrite)
		}
		if _, errRead := ReadFingerprintFileIdentity(path); errRead == nil {
			t.Fatal("operator status accepted a non-Codex-OAuth credential")
		}
		if _, errInitialize := InitializeFingerprintFile(t.Context(), path, config.CodexFingerprintSession); errInitialize == nil {
			t.Fatal("initialization accepted a non-Codex-OAuth credential")
		}
		if errReset := ResetFingerprintFile(t.Context(), path); errReset == nil {
			t.Fatal("operator reset accepted a non-Codex-OAuth credential")
		}
		observed, errRead := os.ReadFile(path)
		if errRead != nil || string(observed) != fixture {
			t.Fatal("rejected operator operation changed credential")
		}
	}
}

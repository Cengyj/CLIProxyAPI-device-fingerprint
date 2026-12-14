package helps_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Vectors were computed independently with Python hmac/hashlib, UTF-8 byte
// lengths packed by struct.pack(">I"), and UUID bytes in network order.
func TestCodexFingerprintAlgorithmIndependentV1Vectors(t *testing.T) {
	seed, errSeed := uuid.Parse("00112233-4455-6677-8899-aabbccddeeff")
	if errSeed != nil {
		t.Fatal(errSeed)
	}
	for _, tc := range []struct {
		kind   string
		values []string
		want   string
	}{
		{"installation", nil, "3af1c24f-136d-4612-876a-bf12a2a5a6cd"},
		{"session", nil, "b383fc91-7289-4598-adcb-59d7f7554635"},
		{"thread", []string{"ab", "c"}, "6e0b5c66-913f-4aa3-93d8-b96a987e4276"},
		{"thread", []string{"a", "bc"}, "8a126d07-7170-49e3-8da5-c53fcfba7f3b"},
		{"thread", []string{"", "thread"}, "f6d96d0a-26fa-4eb6-b29e-b2d749e11e88"},
		{"thread", []string{"session\x00x", "线程"}, "99ff7b5e-1566-4dc2-8108-1e6fe1cf2e58"},
		{"thread", []string{"é", "😀"}, "bd768d37-b705-4689-9c15-5e9b844b3a1e"},
	} {
		got := helps.DeriveCodexFingerprintID(seed, tc.kind, tc.values...)
		if got != tc.want {
			t.Fatalf("ID(%q,%q)=%s, want %s", tc.kind, tc.values, got, tc.want)
		}
		parsed, errParse := uuid.Parse(got)
		if errParse != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 {
			t.Fatalf("deterministic UUID compatibility shape invalid: %v", errParse)
		}
	}
}

type fingerprintErrorReader struct{}

func (fingerprintErrorReader) Read([]byte) (int, error) {
	return 0, errors.New("injected entropy failure")
}

func TestCodexFingerprintTurnTimeIndependentVectorAndNoOffRandomness(t *testing.T) {
	seed, errSeed := uuid.Parse("00112233-4455-6677-8899-aabbccddeeff")
	if errSeed != nil {
		t.Fatal(errSeed)
	}
	settings := cliproxyauth.CodexFingerprintSettings{Mode: config.CodexFingerprintSession, Seed: seed, AlgorithmVersion: 1}
	clockCalls := 0
	clock := func() time.Time {
		clockCalls++
		return time.UnixMilli(1796966400123)
	}
	snapshot, errSnapshot := helps.NewCodexFingerprintSnapshot(settings, "credential-a", helps.CodexFingerprintInput{}, clock, bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}))
	if errSnapshot != nil || snapshot.Turn != "01a2638b-407b-7001-8203-040506070809" || snapshot.StartedAtUnixMS != 1796966400123 || clockCalls != 1 {
		t.Fatalf("UUIDv7 and start-time vector mismatch: snapshot=%+v error=%v clockCalls=%d", snapshot, errSnapshot, clockCalls)
	}
	if snapshot.Thread != snapshot.Session || snapshot.Window != snapshot.Thread+":0" {
		t.Fatal("missing logical identity did not fall back to the stable session")
	}
	if _, errEntropy := helps.NewCodexFingerprintSnapshot(settings, "credential-a", helps.CodexFingerprintInput{}, clock, fingerprintErrorReader{}); errEntropy == nil {
		t.Fatal("turn entropy failure did not propagate")
	}
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintOff, config.CodexFingerprintDevice} {
		settings.Mode = mode
		callsBefore := clockCalls
		got, errSnapshot := helps.NewCodexFingerprintSnapshot(settings, "credential-a", helps.CodexFingerprintInput{}, clock, fingerprintErrorReader{})
		if errSnapshot != nil || clockCalls != callsBefore {
			t.Fatalf("%s used turn clock or entropy: %v", mode, errSnapshot)
		}
		if mode == config.CodexFingerprintOff && got != nil {
			t.Fatal("off created a snapshot")
		}
		if mode == config.CodexFingerprintDevice && (got.Turn != "" || got.StartedAtUnixMS != 0 || got.Session != "" || got.Thread != "") {
			t.Fatal("device created session/turn identity")
		}
	}
}

func TestCodexFingerprintSnapshotContextIsDetached(t *testing.T) {
	original := helps.CodexFingerprintSnapshot{CredentialID: "credential-a", Mode: config.CodexFingerprintSession, Thread: "original-thread", Source: helps.CodexFingerprintInput{Thread: "original-input"}}
	ctx := helps.WithCodexFingerprintSnapshot(context.Background(), &original)
	read := helps.CodexFingerprintFromContext(ctx)
	read.Thread = "mutated-thread"
	read.Source.Thread = "mutated-input"
	second := helps.CodexFingerprintFromContext(ctx)
	if second.Thread != "original-thread" || second.Source.Thread != "original-input" {
		t.Fatal("snapshot readers can mutate a shared turn")
	}
}

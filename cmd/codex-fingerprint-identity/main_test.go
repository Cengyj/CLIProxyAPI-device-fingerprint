package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

func TestIdentityCommandResetRequiresReviewedGenerationAndRedactsSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential.json")
	fixture := []byte(`{"type":"codex","access_token":"synthetic-token-must-not-print","refresh_token":"synthetic-refresh-must-not-print","codex_fingerprint":{"mode":"off","seed":"12345678-1234-4234-9234-123456789abc","algorithm_version":1}}`)
	if errWrite := os.WriteFile(path, fixture, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	var out bytes.Buffer
	if errStatus := run([]string{"--file", path}, &out); errStatus != nil {
		t.Fatal(errStatus)
	}
	for _, secret := range []string{"synthetic-token", "synthetic-refresh", "12345678-1234-4234-9234-123456789abc", "seed"} {
		if strings.Contains(out.String(), secret) {
			t.Fatal("identity status exposed private identity material")
		}
	}
	before := ojson.Get(out.String(), "generation").String()
	if before == "" {
		t.Fatal("status omitted generation")
	}
	if errReset := run([]string{"--file", path, "--action", "reset"}, &out); errReset == nil {
		t.Fatal("reset accepted without expected generation")
	}
	if errReset := run([]string{"--file", path, "--action", "reset", "--expected-generation", "stale"}, &out); errReset == nil {
		t.Fatal("reset accepted stale generation")
	}
	unchanged, _ := os.ReadFile(path)
	if !bytes.Equal(unchanged, fixture) {
		t.Fatal("rejected reset changed credential")
	}
	out.Reset()
	if errReset := run([]string{"--file", path, "--action", "reset", "--expected-generation", before}, &out); errReset != nil {
		t.Fatal(errReset)
	}
	identity, errRead := codex.ReadFingerprintFileIdentity(path)
	if errRead != nil || identity.Generation == before {
		t.Fatal("reset did not advance identity")
	}
	if strings.Contains(out.String(), identity.Seed.String()) || strings.Contains(out.String(), "synthetic-token") {
		t.Fatal("reset output exposed private material")
	}
	if errReset := run([]string{"--file", path, "--action", "reset", "--expected-generation", before}, &out); errReset == nil {
		t.Fatal("reset reused a stale reviewed generation")
	}
}

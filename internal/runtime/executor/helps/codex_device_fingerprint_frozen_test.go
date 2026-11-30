package helps

import (
	"fmt"
	"maps"
	"testing"
)

func BenchmarkCodexDeviceFingerprintFrozenAuth(b *testing.B) {
	for _, count := range []int{0, 8, 64} {
		b.Run(fmt.Sprintf("attributes-%d", count), func(b *testing.B) {
			auth := codexDeviceTestAuth("synthetic.json", "workspace")
			auth.Attributes = make(map[string]string, count+1)
			for i := 0; i < count; i++ {
				auth.Attributes[fmt.Sprintf("header:X-Audit-%d", i)] = "synthetic"
			}
			var resolver CodexDeviceResolver
			bound := resolver.Resolve(codexDeviceTestConfig(), auth, false, codexDeviceTestURL)
			auth.Attributes["codex_device_fingerprint"] = "off"
			b.ReportAllocs()
			for b.Loop() {
				if !resolver.CompatibleFrozenAuth(bound, auth, false, codexDeviceTestURL) {
					b.Fatal("lost frozen subject")
				}
			}
		})
	}
}

func TestCodexDeviceFingerprintFrozenAuthEligibility(t *testing.T) {
	cfg := codexDeviceTestConfig()
	original := codexDeviceTestAuth("active.json", "workspace")
	var resolver CodexDeviceResolver
	bound := resolver.Resolve(cfg, original, false, codexDeviceTestURL)
	if !bound.Enabled {
		t.Fatal("device must be active on the original connection")
	}
	next := original.Clone()
	next.Attributes = map[string]string{"codex_device_fingerprint": "off", "header:X-Operator": "preserved"}
	before := maps.Clone(next.Attributes)
	if !resolver.CompatibleFrozenAuth(bound, next, false, codexDeviceTestURL) || !maps.Equal(before, next.Attributes) {
		t.Fatal("active socket lost identity or changed caller attributes")
	}
	if resolver.Resolve(cfg, next, false, codexDeviceTestURL).Enabled {
		t.Fatal("new attempt ignored credential override")
	}
	if resolver.CompatibleFrozenAuth(bound, nil, false, codexDeviceTestURL) || resolver.CompatibleFrozenAuth(bound, next, true, codexDeviceTestURL) || resolver.CompatibleFrozenAuth(bound, next, false, "https://example.invalid/v1/images/generations") {
		t.Fatal("ineligible route or missing credential reused socket")
	}
	next.Provider = "other"
	if resolver.CompatibleFrozenAuth(bound, next, false, codexDeviceTestURL) {
		t.Fatal("foreign provider reused socket")
	}
	next.Provider = "codex"
	next.Attributes["api_key"] = "local-synthetic"
	if resolver.CompatibleFrozenAuth(bound, next, false, codexDeviceTestURL) {
		t.Fatal("API key reused OAuth socket")
	}
}

// A workspace can have several members on one account. When member evidence
// is missing, the account header and a shared public installation override
// cannot prove that a newly selected opaque bearer owns a live socket.
func TestCodexDeviceFingerprintFrozenUnidentifiedWorkspaceMember(t *testing.T) {
	cfg := codexDeviceTestConfig()
	auth := codexDeviceTestAuth("shared-record", "workspace")
	auth.Metadata["plan_type"] = "team"
	auth.Metadata["access_token"] = "first-synthetic-grant"
	auth.Metadata["codex_installation_id"] = codexDeviceTestID
	var resolver CodexDeviceResolver
	bound := resolver.Resolve(cfg, auth, false, codexDeviceTestURL)
	if !resolver.CompatibleFrozenAuth(bound, auth, false, codexDeviceTestURL) {
		t.Fatal("the same selected grant lost its socket")
	}
	next := auth.Clone()
	next.Metadata["access_token"] = "second-synthetic-grant"
	candidate := resolver.Resolve(cfg, next, false, codexDeviceTestURL)
	if candidate.ID != bound.ID || candidate.ID != codexDeviceTestID {
		t.Fatal("shared installation override changed")
	}
	if resolver.CompatibleFrozenAuth(bound, next, false, codexDeviceTestURL) ||
		bound.Identity(nil, nil).CompatibleHandshake(candidate.Identity(nil, nil)) {
		t.Fatal("an unidentified new workspace grant claimed the old socket")
	}
}

func TestCodexDeviceFingerprintFrozenMemberClearWithRepeatedIDToken(t *testing.T) {
	cfg := codexDeviceTestConfig()
	auth := codexDeviceTestAuth("shared-record", "workspace")
	auth.Metadata["chatgpt_user_id"] = "previous-member"
	auth.Metadata["plan_type"] = "team"
	auth.Metadata["id_token"] = codexDeviceTestToken(t, "workspace", "previous-member", "team")
	auth.Metadata["access_token"] = "first-synthetic-grant"
	auth.Metadata["codex_installation_id"] = codexDeviceTestID
	var resolver CodexDeviceResolver
	bound := resolver.Resolve(cfg, auth, false, codexDeviceTestURL)
	next := auth.Clone()
	next.Metadata["chatgpt_user_id"] = ""
	next.Metadata["access_token"] = "second-synthetic-grant"
	candidate := resolver.Resolve(cfg, next, false, codexDeviceTestURL)
	if candidate.ID != bound.ID || candidate.ID != codexDeviceTestID {
		t.Fatal("member clear changed the public installation override")
	}
	if resolver.CompatibleFrozenAuth(bound, next, false, codexDeviceTestURL) ||
		bound.Identity(nil, nil).CompatibleHandshake(candidate.Identity(nil, nil)) {
		t.Fatal("retained ID token restored the revoked socket member")
	}
}

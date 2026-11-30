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

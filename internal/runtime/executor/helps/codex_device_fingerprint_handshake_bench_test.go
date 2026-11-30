package helps

import (
	"net/http"
	"testing"
)

func BenchmarkCodexDeviceFingerprintFinalAuth(b *testing.B) {
	const opaque = "synthetic-selected-bearer"
	jwt := codexDeviceBenchmarkAuth(0).Metadata["access_token"].(string)
	for _, tc := range []struct {
		name     string
		enabled  bool
		selected string
		headers  http.Header
	}{
		{"Off", false, opaque, http.Header{"Authorization": {"Bearer " + opaque}}},
		{"SelectedOpaque", true, opaque, http.Header{"Authorization": {"Bearer " + opaque}, "Chatgpt-Account-Id": {"workspace"}}},
		{"CustomOpaque", true, opaque, http.Header{"Authorization": {"Bearer override"}, "Chatgpt-Account-Id": {"workspace"}}},
		{"SelectedJWT", true, jwt, http.Header{"Authorization": {"Bearer " + jwt}, "Chatgpt-Account-Id": {"workspace"}}},
		{"MixedValues", true, opaque, http.Header{"Authorization": {"Bearer " + jwt, "Bearer custom"}, "authorization": {"Bearer " + opaque}, "Chatgpt-Account-Id": {"workspace", "workspace-2"}}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			p := CodexDevicePolicy{Enabled: tc.enabled, ID: codexDeviceTestID}
			bound := p.IdentityForHandshake(nil, tc.headers, tc.selected)
			b.ReportAllocs()
			for b.Loop() {
				if !bound.CompatibleHandshake(p.IdentityForHandshake(nil, tc.headers, tc.selected)) {
					b.Fatal("unchanged wire authentication required a new socket")
				}
			}
		})
	}
}

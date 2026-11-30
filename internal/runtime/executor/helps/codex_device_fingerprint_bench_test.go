package helps

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Include both ambiguity checks and the final serialization used by the HTTP
// and WS executors. Every iteration starts with the same immutable wire input.
func BenchmarkCodexDeviceFingerprintBody(b *testing.B) {
	short := `[{"role":"user","content":"hello"}]`
	item := `{"role":"user","content":"` + strings.Repeat("history ", 16) + `"}`
	history := "[" + strings.Repeat(item+",", 1023) + item + "]"
	toolResult := `{"type":"function_call_output","call_id":"call-test","output":"{\"text\":\"行一\\n行二\"}"}`
	medium := "[" + strings.Repeat(toolResult+",", 127) + toolResult + "]"
	fields := `, "client_metadata":{"x-codex-installation-id":"old","x-codex-turn-metadata":"{\"installation_id\":\"old\",\"turn_id\":\"t\"}"}`
	escapedKey := strings.Replace(fields, `"client_metadata"`, `"client_\u006detadata"`, 1)
	unchanged := strings.ReplaceAll(fields, "old", codexDeviceTestID)
	largeMetadata := strings.Replace(fields, `{"x-codex-installation-id"`, `{"note":"`+strings.Repeat("a", 8192)+`","x-codex-installation-id"`, 1)
	for _, tc := range []struct {
		name, input, metadata string
		enabled, inject       bool
	}{
		{"Off", short, fields, false, false},
		{"NoMetadata", short, "", true, false},
		{"AlreadyCorrect", short, unchanged, true, false},
		{"Rewrite", short, fields, true, false},
		{"Inject", short, "", true, true},
		{"LargeMetadata", short, largeMetadata, true, false},
		{"MediumHistoryNoMetadata", medium, "", true, false},
		{"MediumHistoryRewrite", medium, fields, true, false},
		{"MediumHistoryEscapedKey", medium, escapedKey, true, false},
		{"LargeHistoryOff", history, fields, false, false},
		{"LargeHistoryNoMetadata", history, "", true, false},
		{"LargeHistoryRewrite", history, fields, true, false},
		{"LargeHistoryInject", history, "", true, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := []byte(`{"model":"gpt-test","input":` + tc.input + tc.metadata + "}")
			p := CodexDevicePolicy{Enabled: tc.enabled, ID: codexDeviceTestID, InjectMissing: tc.inject}
			b.ReportAllocs()
			for b.Loop() {
				doc := ojson.NewDoc(raw)
				if err := p.ValidateInput(raw); err != nil {
					b.Fatal(err)
				}
				if err := p.ApplyDoc(doc, false, raw); err != nil {
					b.Fatal(err)
				}
				if err := p.ValidateInput(doc.Bytes()); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(raw)), "input-B")
		})
	}
}

func codexDeviceBenchmarkAuth(i int) *cliproxyauth.Auth {
	account, member := fmt.Sprintf("workspace-%d", i), fmt.Sprintf("member-%d", i)
	auth := codexDeviceTestAuth(fmt.Sprintf("bench-%d", i), account)
	auth.RegistrationEpoch, auth.CredentialVersion, auth.Generation = 1, 2, 3
	auth.Metadata["chatgpt_user_id"] = member
	auth.Metadata["plan_type"] = "team"
	claims := fmt.Sprintf(`{"iss":"https://issuer.invalid","sub":"%s","aud":"test","https://api.openai.com/auth":{"chatgpt_account_id":"%s","chatgpt_user_id":"%s","chatgpt_plan_type":"team"}}`, member, account, member)
	token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + "."
	auth.Metadata["access_token"] = token + "access"
	auth.Metadata["id_token"] = token + "id"
	return auth
}

func BenchmarkCodexDeviceFingerprintResolve(b *testing.B) {
	for _, tc := range []struct {
		name     string
		records  int
		enabled  bool
		parallel bool
	}{
		{"Off", 1, false, false},
		{"WarmJWT", 1, true, false},
		{"ColdChurn", 1024, true, false},
		{"Parallel64", 64, true, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			cfg := codexDeviceTestConfig()
			if !tc.enabled {
				cfg.Codex.DeviceFingerprintMode = "off"
			}
			records := make([]*cliproxyauth.Auth, tc.records)
			var resolver CodexDeviceResolver
			for i := range records {
				records[i] = codexDeviceBenchmarkAuth(i)
				resolver.Resolve(cfg, records[i], false, codexDeviceTestURL)
			}
			b.ReportAllocs()
			if tc.parallel {
				var worker atomic.Uint32
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					i := int(worker.Add(1))
					for pb.Next() {
						resolver.Resolve(cfg, records[i%len(records)], false, codexDeviceTestURL)
						i++
					}
				})
				return
			}
			i := 0
			for b.Loop() {
				resolver.Resolve(cfg, records[i%len(records)], false, codexDeviceTestURL)
				i++
			}
		})
	}
}

func BenchmarkCodexDeviceFingerprintHandshake(b *testing.B) {
	cfg := codexDeviceTestConfig()
	auth := codexDeviceBenchmarkAuth(0)
	var resolver CodexDeviceResolver
	p := resolver.Resolve(cfg, auth, false, codexDeviceTestURL)
	doc := ojson.NewDocString(`{"client_metadata":{"x-codex-installation-id":"` + p.ID + `"}}`)
	bearer := auth.Metadata["access_token"].(string)
	headers := http.Header{"Authorization": {"Bearer " + bearer}, "Chatgpt-Account-Id": {"workspace-0"}, "X-Codex-Installation-Id": {p.ID}}
	bound := p.IdentityForHandshake(doc, headers, bearer)
	b.ReportAllocs()
	for b.Loop() {
		if !bound.CompatibleHandshake(p.IdentityForHandshake(doc, headers, bearer)) {
			b.Fatal("same handshake required a new connection")
		}
	}
}

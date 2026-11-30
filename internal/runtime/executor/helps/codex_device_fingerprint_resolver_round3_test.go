package helps

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/json"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexDeviceFingerprintSubjectFieldBoundaries(t *testing.T) {
	account := "acct\x00one"
	for _, tc := range []struct {
		name, accountA, memberA, accountB, memberB string
	}{
		{"embedded-boundary", account, "two", "acct", "one\x00two"},
		{"long-fields", strings.Repeat("é", 300), "甲", strings.Repeat("é", 300) + "甲", ""},
		{"control-and-quotes", "one\\two", "\"member\"", "one", "\\two\"member\""},
		{"invalid-bytes", "\xfe", "member", "\xff", "member"},
		{"replacement-rune", "a\xff", "member", "a\uFFFD", "member"},
		{"escape-like-text", "\"\\ufffd\"", "member", "\xff", "member"},
		{"empty-field", "", "member", "member", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Previous socket identities serialized these string dimensions
			// as JSON. Its malformed UTF-8 rules depend on the Go JSON mode.
			first, _ := json.Marshal([2]string{tc.accountA, tc.memberA})
			second, _ := json.Marshal([2]string{tc.accountB, tc.memberB})
			policy := func(account, member string) CodexDevicePolicy {
				a := codexDeviceTestAuth("one-record", account)
				a.Metadata["chatgpt_user_id"] = member
				a.Metadata["codex_installation_id"] = codexDeviceTestID
				a.Metadata["access_token"] = "opaque"
				return new(CodexDeviceResolver).Resolve(codexDeviceTestConfig(), a, false, codexDeviceTestURL)
			}
			p, q := policy(tc.accountA, tc.memberA), policy(tc.accountB, tc.memberB)
			if !p.Enabled || !q.Enabled || p.ID != codexDeviceTestID || q.ID != p.ID {
				t.Fatal("explicit device changed")
			}
			h := http.Header{"Authorization": {"Bearer opaque"}}
			got := p.IdentityForHandshake(nil, h, "opaque").CompatibleHandshake(q.IdentityForHandshake(nil, h, "opaque"))
			if want := string(first) == string(second); got != want {
				t.Fatalf("same opaque handshake compatible = %t, want %t", got, want)
			}
		})
	}
}

// Record observable equivalence, including a mix of optional/conflicting ID
// tokens, selected SIWC, sparse credentials, identical public overrides and
// custom headers. Private in-memory digest bytes are not part of the protocol.
func TestCodexDeviceFingerprintResolverCompatibilityMatrix(t *testing.T) {
	cfg := codexDeviceTestConfig()
	bearer := func(issuer, subject, workspace, member string) string {
		t.Helper()
		claims := map[string]any{"iss": issuer, "sub": subject, "https://api.openai.com/auth": map[string]string{"chatgpt_account_id": workspace, "chatgpt_user_id": member, "chatgpt_plan_type": "team"}}
		b, err := json.Marshal(claims)
		if err != nil {
			t.Fatal(err)
		}
		return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
	}
	full := bearer("issuer", "alice", "workspace", "alice")
	other := bearer("issuer", "bob", "workspace", "bob")
	incomplete := bearer("issuer", "", "workspace", "")
	type entry struct {
		id     string
		socket CodexDeviceIdentity
	}
	var cases []entry
	for _, mode := range []string{"off", "device"} {
		for _, nested := range []bool{false, true} {
			for _, item := range []struct{ account, member, token, idToken string }{
				{"workspace", "alice", full, full}, {"workspace", "alice", full, ""},
				{"workspace", "alice", full, other}, {"workspace", "bob", other, full},
				{"workspace", "", "opaque", full}, {"workspace", "alice", "opaque", ""},
				{"", "", incomplete, ""}, {"", "", "opaque-a", ""}, {"", "", "opaque-b", ""},
				{"workspace", "alice", full + ".bad", ""}, {"workspace", "alice", full, "a.bad.sig"},
			} {
				for _, explicit := range []bool{false, true} {
					a := codexDeviceTestAuth("same-record", item.account)
					a.Metadata["codex_device_fingerprint"] = mode
					a.Metadata["access_token"], a.Metadata["id_token"] = item.token, item.idToken
					a.Metadata["chatgpt_user_id"], a.Metadata["plan_type"] = item.member, "team"
					if explicit {
						a.Metadata["codex_installation_id"] = codexDeviceTestID
					}
					if nested {
						a.Metadata["siwc"] = map[string]any{"access_token": item.token, "id_token": item.idToken}
					}
					p := new(CodexDeviceResolver).Resolve(cfg, a, nested, codexDeviceTestURL)
					for _, header := range []string{item.token, "custom-opaque", other} {
						h := http.Header{"Authorization": {"Bearer " + header}, "ChatGPT-Account-ID": {item.account}}
						cases = append(cases, entry{p.ID, p.IdentityForHandshake(nil, h, item.token)})
					}
				}
			}
		}
	}
	digest := sha256.New()
	for _, first := range cases {
		fmt.Fprintln(digest, first.id)
		for _, second := range cases {
			if first.socket.CompatibleHandshake(second.socket) {
				digest.Write([]byte{1})
			} else {
				digest.Write([]byte{0})
			}
		}
	}
	got := hex.EncodeToString(digest.Sum(nil))
	const baseline = "60f35012bbc78e6e718d2b770041c6780d47bbb0ed11bacb20e81b11285f638a"
	if got != baseline {
		t.Fatalf("%d policies and %d directional handshake decisions: %s", len(cases), len(cases)*len(cases), got)
	}
}

func BenchmarkCodexDeviceFingerprintResolverInputs(b *testing.B) {
	for _, tc := range []struct {
		name, token             string
		sparse, versioned, siwc bool
	}{
		{"Opaque", "opaque", false, false, false},
		{"JWTNoID", "jwt", false, false, false},
		{"DistinctJWT", "distinct", false, false, false},
		{"SparseJWT", "distinct", true, false, false},
		{"NewVersion", "opaque", false, true, false},
		{"SIWC", "distinct", false, false, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			a := codexDeviceBenchmarkAuth(0)
			switch tc.token {
			case "opaque":
				a.Metadata["access_token"] = "synthetic-opaque"
				delete(a.Metadata, "id_token")
			case "jwt":
				delete(a.Metadata, "id_token")
			case "distinct":
				claims := `{"aud":["code"],"iss":"https://issuer.invalid","sub":"member-0","exp":1980000000,"https://api.openai.com/auth":{"chatgpt_account_id":"workspace-0","chatgpt_user_id":"member-0","chatgpt_plan_type":"team"}}`
				a.Metadata["id_token"] = "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".other"
			}
			if tc.sparse {
				delete(a.Metadata, "plan_type")
				delete(a.Metadata, "chatgpt_user_id")
			}
			if tc.siwc {
				a.Metadata["siwc"] = map[string]any{"access_token": a.Metadata["access_token"], "id_token": a.Metadata["id_token"]}
			}
			cfg := codexDeviceTestConfig()
			var resolver CodexDeviceResolver
			resolver.Resolve(cfg, a, tc.siwc, codexDeviceTestURL)
			b.ReportAllocs()
			for b.Loop() {
				if tc.versioned {
					a.CredentialVersion++
				}
				resolver.Resolve(cfg, a, tc.siwc, codexDeviceTestURL)
			}
		})
	}
}

// Each worker rotates through the same immutable Auth records independently.
// Only the shared resolver and its LRU are mutable.
func BenchmarkCodexDeviceFingerprintResolverCapacity(b *testing.B) {
	for _, num := range []int{1, 512, 513, 1024} {
		b.Run(fmt.Sprintf("Records%d", num), func(b *testing.B) {
			var resolver CodexDeviceResolver
			cfg := codexDeviceTestConfig()
			b.SetParallelism(4)
			b.ReportAllocs()
			records := make([]*cliproxyauth.Auth, num)
			for i := range records {
				a := codexDeviceBenchmarkAuth(i)
				a.Metadata["access_token"] = "opaque"
				delete(a.Metadata, "id_token")
				resolver.Resolve(cfg, a, false, codexDeviceTestURL)
				records[i] = a
			}
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := 0
				for pb.Next() {
					resolver.Resolve(cfg, records[i%num], false, codexDeviceTestURL)
					i++
				}
			})
		})
	}
}

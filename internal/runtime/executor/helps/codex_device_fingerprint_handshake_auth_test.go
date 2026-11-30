package helps

import (
	"bufio"
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexDeviceFingerprintFinalHandshakeHeaderSemantics(t *testing.T) {
	policy := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
	original := http.Header{"Authorization": {"Bearer custom-a"}, "ChatGPT-Account-ID": {"workspace"}}
	before := original.Clone()
	first := policy.IdentityForHandshake(nil, original, "selected")
	for _, tc := range []struct {
		name       string
		headers    http.Header
		compatible bool
	}{
		{"case-only", http.Header{"authorization": {"Bearer custom-a"}, "CHATGPT-ACCOUNT-ID": {"workspace"}}, true},
		{"unrelated-header", http.Header{"Authorization": {"Bearer custom-a"}, "ChatGPT-Account-ID": {"workspace"}, "Session-Id": {"different"}}, true},
		{"changed-token", http.Header{"Authorization": {"Bearer custom-b"}, "ChatGPT-Account-ID": {"workspace"}}, false},
		{"changed-account", http.Header{"Authorization": {"Bearer custom-a"}, "ChatGPT-Account-ID": {"other"}}, false},
		{"removed-account", http.Header{"Authorization": {"Bearer custom-a"}}, false},
		{"removed-authorization", http.Header{"ChatGPT-Account-ID": {"workspace"}}, false},
		{"empty-handshake", http.Header{}, false},
		{"control-no-handshake", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := policy.IdentityForHandshake(nil, tc.headers, "selected")
			if first.CompatibleHandshake(next) != tc.compatible {
				t.Fatal("final authentication compatibility did not match the header change")
			}
		})
	}
	if !reflect.DeepEqual(original, before) {
		t.Fatal("read-only handshake identity mutated final headers")
	}
	control := first.Merge(policy.Identity(nil, nil))
	if control != first {
		t.Fatal("control frame discarded the physical handshake identity")
	}
}

func TestCodexDeviceFingerprintHandshakeValueOrder(t *testing.T) {
	policy := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
	jwt := codexDeviceTestToken(t, "workspace", "member", "team")
	for _, tc := range []struct {
		name, header, first, second string
	}{
		{"installation", "X-Codex-Installation-Id", codexDeviceTestID, codexDeviceOtherID},
		{"turn", "X-Codex-Turn-Metadata", `{"installation_id":"a"}`, `{"installation_id":"b"}`},
		{"authorization", "Authorization", "Bearer opaque", "Bearer " + jwt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := func(headers http.Header) CodexDeviceIdentity {
				return policy.IdentityForHandshake(nil, headers, "selected")
			}
			bound := identity(http.Header{tc.header: {tc.first, tc.second}})
			// net/http writes the uppercase spelling first. Splitting one
			// value list across those two keys gives the same wire sequence.
			split := identity(http.Header{strings.ToUpper(tc.header): {tc.first}, strings.ToLower(tc.header): {tc.second}})
			if !bound.CompatibleHandshake(split) {
				t.Fatal("equivalent field-line order required a new handshake")
			}
			reversed := identity(http.Header{tc.header: {tc.second, tc.first}})
			if bound.CompatibleHandshake(reversed) {
				t.Fatal("reversed field-line order reused an authenticated connection")
			}
		})
	}
}

func TestCodexDeviceFingerprintFinalInstallationWireValues(t *testing.T) {
	policy := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
	const installation = "X-Codex-Installation-Id"
	handshake := func(t *testing.T, value string) (CodexDeviceIdentity, string) {
		t.Helper()
		// The WebSocket dialer writes its upgrade with http.Request.Write.
		req := httptest.NewRequest(http.MethodGet, "http://localhost/responses", nil)
		req.Header.Set(installation, value)
		var wire bytes.Buffer
		if err := req.Write(&wire); err != nil {
			t.Fatal(err)
		}
		received, err := http.ReadRequest(bufio.NewReader(&wire))
		if err != nil {
			t.Fatal(err)
		}
		return policy.IdentityForHandshake(nil, req.Header, ""), received.Header.Get(installation)
	}
	t.Run("header-padding", func(t *testing.T) {
		a, wireA := handshake(t, " \tmodel-device\t ")
		b, wireB := handshake(t, "model-device")
		if wireA != "model-device" || wireB != wireA {
			t.Fatal("expected the same value at the HTTP receiver")
		}
		if !a.CompatibleHandshake(b) || !b.CompatibleHandshake(a) {
			t.Fatal("identical transmitted installation headers required a new handshake")
		}
	})
	t.Run("header-content", func(t *testing.T) {
		raw := "\u00a0" + codexDeviceTestID + "\u00a0"
		a, wireA := handshake(t, raw)
		b, wireB := handshake(t, codexDeviceTestID)
		if wireA != raw || wireB != codexDeviceTestID {
			t.Fatal("HTTP did not preserve the expected header contents")
		}
		if _, ok := a.EffectiveID(); ok || a.CompatibleHandshake(b) || b.CompatibleHandshake(a) {
			t.Fatal("non-ASCII header contents were stripped from the final installation ID")
		}
	})
	t.Run("json-strings", func(t *testing.T) {
		// The final payload/header override can also put spaces inside a JSON
		// string. Those bytes are part of its value on either transport.
		for _, carrier := range []string{"body-installation", "body-turn", "header-turn"} {
			t.Run(carrier, func(t *testing.T) {
				identity := func(id string) CodexDeviceIdentity {
					doc := ojson.NewDocString("{}")
					h := make(http.Header)
					turn := `{"installation_id":"` + id + `"}`
					switch carrier {
					case "body-installation":
						if err := doc.Set("client_metadata."+codexDeviceInstallation, id); err != nil {
							t.Fatal(err)
						}
					case "body-turn":
						if err := doc.Set("client_metadata."+codexDeviceTurnMetadata, turn); err != nil {
							t.Fatal(err)
						}
					case "header-turn":
						h.Set("X-Codex-Turn-Metadata", turn)
					}
					return policy.IdentityForHandshake(doc, h, "")
				}
				padded, bare := identity(" "+codexDeviceTestID+" "), identity(codexDeviceTestID)
				if _, ok := padded.EffectiveID(); ok || padded.CompatibleHandshake(bare) || bare.CompatibleHandshake(padded) {
					t.Fatal("whitespace inside a final JSON string was erased")
				}
			})
		}
	})
}

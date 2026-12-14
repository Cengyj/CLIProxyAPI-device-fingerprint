package helps

import (
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestCodexHostedImageDeclaredScope(t *testing.T) {
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{IdentityProfile: CodexFingerprintIdentityProfile, Mode: config.CodexFingerprintSession})
	for _, tc := range []struct {
		name, body string
		allow      bool
	}{
		{"empty additional", `{"input":[{"type":"additional_tools","tools":[]}],"tool_choice":{"type":"image_generation"}}`, false},
		{"escaped tag", `{"input":[{"type":"\u0061dditional_tools","tools":[{"type":"image_generation"}]}],"tool_choice":{"type":"image_generation"}}`, false},
		{"tag in schema", `{"input":[{"type":"message","content":"additional_tools","schema":{"tools":[]}}]}`, true},
		{"choice null", `{"tool_choice":null}`, true},
		{"choice invalid", `{"tool_choice":7}`, false},
		{"choice function", `{"tool_choice":{"type":"function","name":"lookup"}}`, false},
	} {
		if got := CodexAllowsHostedImageDefault(ctx, []byte(tc.body)); got != tc.allow {
			t.Errorf("%s: allow=%v, want %v", tc.name, got, tc.allow)
		}
		if !CodexAllowsHostedImageDefault(t.Context(), []byte(tc.body)) {
			t.Errorf("%s: off changed", tc.name)
		}
	}
}

func TestCodexTriggerOrderAndExtensions(t *testing.T) {
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{IdentityProfile: CodexFingerprintIdentityProfile, Mode: config.CodexFingerprintDevice})
	const (
		a       = `{"type":"message","content":"compaction_trigger","schema":{"type":"compaction_trigger"},"n":9007199254740993}`
		b       = `{"type":"function_call","arguments":"{\"type\":\"compaction_trigger\"}","n":1.50e-11}`
		trigger = `{"type":"compaction_trigger","x":1}`
		last    = `{"type":"\u0063ompaction_trigger","x":{"id":"ext","n":9007199254740999}}`
	)
	for _, tc := range []struct {
		name, before, after string
		v2                  bool
	}{
		{"none", a + "," + b, a + "," + b, false},
		{"terminal", a + "," + last, a + "," + last, true},
		{"single first", last + "," + a, a + "," + last, true},
		{"duplicates", trigger + "," + a + "," + last + "," + b, a + "," + b + "," + last, true},
		{"only triggers", trigger + "," + last, last, true},
	} {
		for _, endpoint := range []CodexEndpoint{CodexResponses, CodexWebsocket} {
			doc := ojson.NewDocString(`{"input":[` + tc.before + "]}")
			if err := PrepareCodexEndpointBody(ctx, doc, endpoint); err != nil {
				t.Fatal(err)
			}
			if got := doc.Get("input").Raw; got != "["+tc.after+"]" {
				t.Errorf("%s: changed item JSON or order: %s", tc.name, got)
			}
			h := http.Header{}
			applyCodexBetaFeatures(h, http.Header{"X-Codex-Beta-Features": {"opt"}}, endpoint, doc)
			want := "opt"
			if tc.v2 {
				want += ",remote_compaction_v2"
			}
			if h.Get("X-Codex-Beta-Features") != want {
				t.Errorf("%s: beta = %v", tc.name, h)
			}
		}
	}
}

func BenchmarkCodexEndpointLargeHistory(b *testing.B) {
	ctx := WithCodexFingerprintSnapshot(b.Context(), &CodexFingerprintSnapshot{IdentityProfile: CodexFingerprintIdentityProfile, Mode: config.CodexFingerprintSession})
	const item = `{"type":"message","role":"user","content":"the next synthetic turn","n":9007199254740993}`
	const trigger = `{"type":"compaction_trigger","ext":1}`
	for name, input := range map[string]string{
		"plain":      strings.Repeat(item+",", 4095) + item,
		"valid":      strings.Repeat(item+",", 4096) + trigger,
		"duplicates": strings.Repeat(strings.Repeat(item+",", 32)+trigger+",", 128) + item,
	} {
		b.Run(name, func(b *testing.B) {
			body := []byte(`{"input":[` + input + "]}")
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				if !CodexAllowsHostedImageDefault(ctx, body) {
					b.Fatal("unexpected declaration")
				}
				doc := ojson.NewDoc(body)
				if err := PrepareCodexEndpointBody(ctx, doc, CodexResponses); err != nil {
					b.Fatal(err)
				}
				if doc.Len() == 0 {
					b.Fatal("empty document")
				}
			}
		})
	}
}

package helps

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
)

func TestCodexDeviceFingerprintCarrierEquivalence(t *testing.T) {
	quote := func(s string) string { return string(ojson.AppendJSONString(nil, s)) }
	meta := func(turn string) string {
		return `{"x-codex-turn-metadata":` + quote(turn) + `,"raw":900719925474099312345,"extra":1,"extra":2}`
	}
	full := `{"installation_id":"` + codexDeviceTestID + `","n":900719925474099312345,"text":"雪"}`
	escaped := ` { "installa\u0074ion_id" : "other" , "future" : [2, 3] } `
	duplicate := `{"installation_id":"one","installa\u0074ion_id":null,"x":1,"x":2}`
	values := []string{`{}`, `null`, `[]`, `false`, meta(full), meta(escaped), meta(duplicate),
		meta(`{broken`), meta(`[2]`), meta(` { "z":1, "z":2 } `),
		`{"x-codex-installation-id":"old","x-codex-installation-id":1,"x-codex-turn-metadata":0}`,
		`{"x-codex-turn-metadata":"broken","x-codex-turn-metadata":` + quote(full) + `}`,
	}
	inputs := []string{`{}`, `null`, `{"client_metadata":{},"client_\u006detadata":{}}`, `{"client_metadata":{"broken"}`}
	for _, v := range values {
		inputs = append(inputs, `{"client_metadata":`+v+`,"input":[{"id":"unchanged"}]}`)
	}
	source := http.Header{"X-CODEX-TURN-METADATA": {escaped, "[1]", duplicate}, "x-codex-turn-metadata": {full, "{bad", "{}"}}
	wireHash := sha256.New()
	for _, id := range []string{codexDeviceTestID, "test\"\\雪<>&\n"} {
		for _, mode := range []string{"off", "device", "siwc", "control"} {
			p := CodexDevicePolicy{Enabled: mode != "off", ID: id, SIWC: mode == "siwc"}
			for _, raw := range inputs {
				doc := ojson.NewDocString(raw)
				original := []byte(raw)
				inputErr := p.ValidateInput(original)
				err := p.ApplyDoc(doc, mode == "control", original)
				out := doc.String()
				finalErr := p.ValidateInput([]byte(out))
				fmt.Fprintf(wireHash, "%q %v %v %v %q\n", mode, inputErr, err, finalErr, out)
				// Controls transmit no handshake headers.
				if mode != "control" {
					h := http.Header{"X-CODEX-INSTALLATION-ID": {"old", "other"}, "X-Codex-Turn-Metadata": {"before"}, "User-Agent": {"client"}}
					p.ApplyHeadersFromSource(h, source)
					if err := h.Write(wireHash); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	// Captured with ordinary OAuth filling enabled and the real SIWC/control
	// restrictions. The same bytes cover escaped keys, large integers and errors.
	if got := fmt.Sprintf("%x", wireHash.Sum(nil)); got != "a6a20c52b1fd71a01117e36d2522a7b79bdc20cbef06b720db1efe12ff085855" {
		t.Errorf("serialized bodies, headers and rejection outcomes: %s", got)
	}

	p := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
	standalone := func(value string) string { return `{"x-codex-installation-id":` + value + `}` }
	finalDocs := []string{`{}`, standalone(quote(codexDeviceTestID)), standalone(quote(codexDeviceOtherID)),
		standalone(`900719925474099312345`), standalone(`"j:900719925474099312345"`), meta(full), meta(escaped), meta(duplicate),
		`{"x-codex-installation-id":"one","x-codex-installation-id":"two"}`,
		`{"x-codex-installation-id":"two","x-codex-installation-id":"one"}`,
	}
	finalHeaders := []http.Header{nil, {}, {"X-Codex-Installation-Id": {codexDeviceTestID}},
		{"X-Codex-Turn-Metadata": {full}}, {"X-Codex-Turn-Metadata": {escaped, full, duplicate}},
		{"X-CODEX-INSTALLATION-ID": {"one"}, "x-codex-installation-id": {"two"}},
		{"X-Codex-Installation-Id": {"two", "one"}}, {"X-Codex-Installation-Id": {"one", "two"}},
		{"X-Codex-Installation-Id": {strings.ToUpper(codexDeviceTestID)}}, {"X-Codex-Installation-Id": {"s:one"}},
	}
	type entry struct{ frame, wire CodexDeviceIdentity }
	var cases []entry
	for _, m := range finalDocs {
		doc := ojson.NewDocString(`{"client_metadata":` + m + `}`)
		for _, h := range finalHeaders {
			frame := p.IdentityForHandshake(doc, h, "selected")
			cases = append(cases, entry{frame, p.HandshakeHeaders(h, frame)})
		}
	}
	decisions := sha256.New()
	for _, a := range cases {
		id, ok := a.frame.EffectiveID()
		fmt.Fprintf(decisions, "%s %t\n", id, ok)
		for _, b := range cases {
			compatible := a.frame.Compatible(b.frame)
			flags := []bool{compatible, a.frame.CompatibleHandshake(b.frame), a.wire.AcceptsFirstFrame(b.frame)}
			if compatible {
				merged := a.frame.Merge(b.frame)
				flags = append(flags, merged.Compatible(b.frame), merged.CompatibleHandshake(a.frame))
				id, ok = merged.EffectiveID()
				fmt.Fprintf(decisions, "%s %t\n", id, ok)
			}
			for _, v := range flags {
				if v {
					decisions.Write([]byte{1})
				} else {
					decisions.Write([]byte{0})
				}
			}
		}
	}
	if got := fmt.Sprintf("%x", decisions.Sum(nil)); got != "195f425710b15248385dd78c786b756e7bed9b4ef4a2ad512d685a5ea9e72694" {
		t.Errorf("%d final snapshots, %d directional pairs: %s", len(cases), len(cases)*len(cases), got)
	}
}

func TestCodexDeviceFingerprintFinalCarrierMalformedUTF8(t *testing.T) {
	p := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
	doc := ojson.NewDocString(`{"client_metadata":{"x-codex-installation-id":"known"}}`)
	for _, pair := range [][2]string{{"\xff", "\xfe"}, {"\xff", "\uFFFD"}, {"\uFFFD", "\\ufffd"}, {"\uFFFDascii", "ascii"}} {
		identity := func(raw string) CodexDeviceIdentity {
			return p.IdentityForHandshake(doc, http.Header{"X-Codex-Installation-Id": {raw}}, "selected")
		}
		// The previous final field vector used the module's JSON mode for
		// malformed bytes. The other carrier makes this an explicit conflict.
		left, _ := json.Marshal([1]string{"s:" + pair[0]})
		right, _ := json.Marshal([1]string{"s:" + pair[1]})
		if got, want := identity(pair[0]).CompatibleHandshake(identity(pair[1])), string(left) == string(right); got != want {
			t.Fatalf("final field %q vs %q: compatible=%v, want %v", pair[0], pair[1], got, want)
		}
	}
}

func TestCodexDeviceFingerprintSourceTurnSliceOwnership(t *testing.T) {
	for _, id := range []string{"", codexDeviceTestID} {
		for _, mixed := range []bool{false, true} {
			src := http.Header{"X-Codex-Turn-Metadata": {"{}", "broken"}}
			if mixed {
				src["x-codex-turn-metadata"] = []string{`{"installation_id":"incoming"}`}
			}
			before := src.Clone()
			dst := make(http.Header)
			(CodexDevicePolicy{Enabled: true, ID: id}).ApplyHeadersFromSource(dst, src)
			dst["X-Codex-Turn-Metadata"][0] = "modified after return"
			for k, v := range before {
				if !slices.Equal(v, src[k]) {
					t.Fatalf("source values changed for id=%q mixed=%t", id, mixed)
				}
			}
		}
	}
}

func BenchmarkCodexDeviceFingerprintCarriers(b *testing.B) {
	const rawTurn = `{"turn_id":"unchanged","n":900719925474099312345,"installation_id":"old"}`
	current := strings.ReplaceAll(rawTurn, "old", codexDeviceTestID)
	for _, shape := range []string{"Absent", "Legacy", "Correct", "Overrides"} {
		b.Run("Handshake/"+shape, func(b *testing.B) {
			p := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
			doc := ojson.NewDocString(`{"input":[{"text":"hello"}]}`)
			h := http.Header{"Authorization": {"Bearer opaque"}, "Chatgpt-Account-Id": {"workspace"}}
			if shape != "Absent" {
				id, turn := codexDeviceTestID, current
				if shape == "Legacy" {
					id, turn = "old", rawTurn
				}
				if err := doc.Set("client_metadata.x-codex-installation-id", id); err != nil {
					b.Fatal(err)
				}
				if err := doc.Set("client_metadata.x-codex-turn-metadata", turn); err != nil {
					b.Fatal(err)
				}
				h["X-Codex-Installation-Id"] = []string{id}
				h["X-Codex-Turn-Metadata"] = []string{turn}
				if shape == "Overrides" {
					h["x-codex-turn-metadata"] = []string{`{"installation_id":"different","installation_id":1}`}
				}
			}
			bound := p.IdentityForHandshake(doc, h, "opaque")
			b.ReportAllocs()
			for b.Loop() {
				if !bound.CompatibleHandshake(p.IdentityForHandshake(doc, h, "opaque")) {
					b.Fatal("same final headers and body requested a new socket")
				}
			}
		})
	}
	for _, tc := range []struct{ name, turn string }{{"Rewrite", rawTurn}, {"Correct", current}, {"Insert", `{"n":900719925474099312345}`}, {"Malformed", `{bad}`}} {
		b.Run("Turn/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, keep := codexDeviceRewriteTurn(tc.turn, codexDeviceTestID, true); !keep {
					b.Fatal("missing body turn")
				}
			}
		})
	}
	b.Run("SourceHeaders", func(b *testing.B) {
		p := CodexDevicePolicy{Enabled: true, ID: codexDeviceTestID}
		src := http.Header{"X-Codex-Turn-Metadata": {rawTurn, "malformed", current}}
		b.ReportAllocs()
		for b.Loop() {
			dst := make(http.Header)
			p.ApplyHeadersFromSource(dst, src)
			if len(dst["X-Codex-Turn-Metadata"]) != 2 {
				b.Fatal("lost a valid header")
			}
		}
	})
}

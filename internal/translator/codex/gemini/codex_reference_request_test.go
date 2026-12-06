package gemini

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const referenceGeminiParallelHistory = `{"contents":[
	{"role":"user","parts":[{"text":"lookup both"}]},
	{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"one"}}},{"functionCall":{"name":"lookup","args":{"q":"two"}}},{"functionCall":{"name":"lookup","id":"call_explicit","args":{"q":"explicit"}}}]},
	{"role":"user","parts":[{"functionResponse":{"name":"lookup","id":"call_explicit","response":{"result":"explicit"}}},{"functionResponse":{"name":"lookup","response":{"result":"one"}}},{"functionResponse":{"name":"lookup","response":{"result":"two"}}}]},
	{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"next"}}}]},
	{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"result":"next"}}}]}
]}`

func TestReferenceGeminiCallIDIndependentVectors(t *testing.T) {
	// crypto/rand.Int masks the top two bits, rejects 62 and 63, then maps
	// each accepted value onto the reference's ordered base-62 alphabet.
	sequence := append([]byte{62, 63}, []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23}...)
	id, err := newReferenceGeminiCallID(bytes.NewReader(sequence))
	if err != nil || id != "call_abcdefghijklmnopqrstuvwx" {
		t.Fatalf("independent lower-case vector: id=%q error=%v", id, err)
	}
	sequence = []byte{24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 52, 53, 54, 55, 60, 61}
	id, err = newReferenceGeminiCallID(bytes.NewReader(sequence))
	if err != nil || id != "call_yzABCDEFGHIJKLMNOP012389" {
		t.Fatalf("independent upper-case/digit vector: id=%q error=%v", id, err)
	}
}

func TestReferenceGeminiCallPairingAndHistoryReplay(t *testing.T) {
	ctx := translatorcommon.WithCodexRequestPath(t.Context(), translatorcommon.CodexReferenceHTTP)
	input := []byte(referenceGeminiParallelHistory)
	before := append([]byte(nil), input...)
	var randomBytes []byte
	for i := byte(0); i < 6; i++ {
		randomBytes = append(randomBytes, bytes.Repeat([]byte{i}, 24)...)
	}
	entropy := bytes.NewReader(randomBytes)
	for attempt := 0; attempt < 2; attempt++ {
		out, err := convertGeminiRequestToCodex(ctx, "gpt-5.4", input, entropy)
		if err != nil {
			t.Fatal(err)
		}
		items := ojson.GetBytes(out, "input").Array()
		for pairIndex, pair := range [][2]int{{1, 5}, {2, 6}, {7, 8}} {
			wantID := "call_" + strings.Repeat(string('a'+byte(attempt*3+pairIndex)), 24)
			for _, index := range pair {
				if got := items[index].Get("call_id").String(); got != wantID {
					t.Fatalf("attempt=%d item=%d ID=%q, want %q; output=%s", attempt, index, got, wantID, out)
				}
			}
		}
		for _, index := range []int{3, 4} {
			if items[index].Get("call_id").String() != "call_explicit" {
				t.Fatalf("explicit ID lost across history replay: %s", out)
			}
		}
		if items[1].Get("arguments").String() != `{"q":"one"}` || items[2].Get("arguments").String() != `{"q":"two"}` || items[5].Get("output").String() != "one" || items[6].Get("output").String() != "two" {
			t.Fatalf("same-name tools changed order or payload: %s", out)
		}
	}
	if !bytes.Equal(input, before) || entropy.Len() != 0 {
		t.Fatal("input was mutated or IDs were generated for explicit/paired results")
	}
}

func TestReferenceGeminiRandomFailuresAndOriginalScope(t *testing.T) {
	ctx := translatorcommon.WithCodexRequestPath(t.Context(), translatorcommon.CodexReferenceHTTP)
	for _, raw := range []string{
		`{"contents":[{"parts":[{"functionCall":{"name":"lookup"}}]}]}`,
		`{"contents":[{"parts":[{"functionResponse":{"name":"lookup","response":{"result":"orphan"}}}]}]}`,
	} {
		out, err := convertGeminiRequestToCodex(ctx, "gpt-5.4", []byte(raw), bytes.NewReader(nil))
		if !errors.Is(err, io.EOF) || out != nil {
			t.Fatalf("entropy error must abort preparation: output=%s error=%v", out, err)
		}
		out, err = convertGeminiRequestToCodex(t.Context(), "gpt-5.4", []byte(raw), bytes.NewReader(nil))
		if err != nil || ojson.GetBytes(out, "input.0.call_id").String() != "call_gemini_0000000000000001" {
			t.Fatalf("off must retain its sequential generator without entropy: output=%s error=%v", out, err)
		}
	}
	for _, field := range []string{"id", "call_id"} {
		raw := `{"contents":[{"parts":[{"functionCall":{"name":"lookup","` + field + `":"call_saved"}}]},{"parts":[{"functionResponse":{"name":"lookup","` + field + `":"call_saved","response":{"result":"ok"}}}]}]}`
		out, err := convertGeminiRequestToCodex(ctx, "gpt-5.4", []byte(raw), bytes.NewReader(nil))
		if err != nil || ojson.GetBytes(out, "input.0.call_id").String() != "call_saved" || ojson.GetBytes(out, "input.1.call_id").String() != "call_saved" {
			t.Fatalf("explicit IDs need no random reads: output=%s error=%v", out, err)
		}
	}
}

func TestReferenceGeminiEnvelopeRegistrationAndUniqueParallelCalls(t *testing.T) {
	for _, path := range []translatorcommon.CodexRequestPath{translatorcommon.CodexOriginalRequest, translatorcommon.CodexReferenceHTTP, translatorcommon.CodexReferenceWebsocketExecute, translatorcommon.CodexReferenceWebsocketStream} {
		ctx := translatorcommon.WithCodexRequestPath(t.Context(), path)
		out := sdktranslator.TranslateRequestEnvelope(ctx, sdktranslator.FormatGemini, sdktranslator.FormatCodex, sdktranslator.RequestEnvelope{Model: "gpt-5.4", Body: []byte(referenceGeminiParallelHistory)})
		if out.Err != nil {
			t.Fatal(out.Err)
		}
		items := ojson.GetBytes(out.Body, "input").Array()
		seen := map[string]bool{}
		for _, pair := range [][2]int{{1, 5}, {2, 6}, {3, 4}, {7, 8}} {
			id := items[pair[0]].Get("call_id").String()
			if seen[id] || items[pair[1]].Get("call_id").String() != id {
				t.Fatalf("parallel pair not unique or mismatched: %s", out.Body)
			}
			seen[id] = true
			if pair[0] == 3 {
				continue
			}
			if path == translatorcommon.CodexOriginalRequest {
				if !strings.HasPrefix(id, "call_gemini_") {
					t.Fatalf("off generator changed: %s", id)
				}
				continue
			}
			if !strings.HasPrefix(id, "call_") || len(id) != 29 || strings.Trim(id[5:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
				t.Fatalf("invalid reference ID: %q", id)
			}
		}
	}
}

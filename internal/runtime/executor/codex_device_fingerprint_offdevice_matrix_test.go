package executor

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// testMatrixDeviceUUID computes a deterministic UUID v4 from a seed string,
// matching codexDeviceUUID in codex_device_fingerprint.go.
func testMatrixDeviceUUID(seed string) string {
	sum := sha256.Sum256([]byte("cli-proxy-api:codex:device-fingerprint:v2:" + seed))
	id := [16]byte(sum[:16])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

// matrixCapture holds one captured HTTP request from the matrix sink.
type matrixCapture struct {
	body    []byte
	headers http.Header
	path    string
}

// matrixServer is a minimal SSE sink that captures exactly one request per call.
func matrixServer(t *testing.T) (*httptest.Server, func() matrixCapture) {
	t.Helper()
	ch := make(chan matrixCapture, 200)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		ch <- matrixCapture{body: body, headers: r.Header.Clone(), path: r.URL.Path}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+
			`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`+
			"\n\n")
	}))
	t.Cleanup(server.Close)
	return server, func() matrixCapture { return <-ch }
}

// matrixAuth builds a synthetic workspace OAuth credential.
func matrixAuth(baseURL string) *cliproxyauth.Auth {
	return &cliproxyauth.Auth{
		ID:       "offdev-matrix.json",
		Provider: "codex",
		Attributes: map[string]string{
			"base_url": baseURL,
		},
		Metadata: map[string]any{
			"type":                "codex",
			"access_token":        "synth-token-m1",
			"account_id":          "acc-synth-ws-1",
			"chatgpt_user_id":     "user-synth-m1",
			"plan_type":           "self_serve_business_prolite",
			"plan_type_defaulted": false,
			"expired":             "2099-01-01T00:00:00Z",
		},
	}
}

// inputType describes the shape of a chat session's input.
type matrixInputType int

const (
	matrixTypeA matrixInputType = iota // full fields + alt spellings
	matrixTypeB                        // no device metadata
	matrixTypeC                        // only independent install header, body has session but no install
	matrixTypeD                        // turn objects present but no install key
)

// chatType maps chat number 1-20 (1-indexed) to its input type.
func chatInputType(chat int) matrixInputType {
	switch chat {
	case 1, 5, 9, 13, 17:
		return matrixTypeA
	case 2, 6, 10, 14, 18:
		return matrixTypeB
	case 3, 7, 11, 15, 19:
		return matrixTypeC
	default:
		return matrixTypeD
	}
}

// buildMatrixPayload constructs the request body for a given input type and turn.
func buildMatrixPayload(inputType matrixInputType, chat, turn int) []byte {
	sessionID := fmt.Sprintf("sess-%d", chat)
	turnID := fmt.Sprintf("turn-%d-%d", chat, turn)
	prevID := ""
	if turn > 1 {
		prevID = fmt.Sprintf(`,"previous_response_id":"prev-turn-%d"`, turn-1)
	}
	switch inputType {
	case matrixTypeA:
		// Full fields: body install, turn metadata with install, alt spellings
		turnJSON := fmt.Sprintf(
			`{"installation_id":"client-turn-device","x-codex-installation-id":"alt-turn-install","session_id":%q,"window_id":"w1","sandbox":"browser","turn_id":%q}`,
			sessionID, turnID,
		)
		return []byte(fmt.Sprintf(
			`{"model":"gpt-5.4","input":"hello","prompt_cache_key":"cache-a-%d","store":true,"stream":true%s,"client_metadata":{"x-codex-installation-id":"client-device","installation_id":"alt-flat-install","x-codex-turn-metadata":%q,"session_id":%q}}`,
			chat, prevID, turnJSON, sessionID,
		))
	case matrixTypeB:
		// No device metadata
		return []byte(fmt.Sprintf(
			`{"model":"gpt-5.4","input":"hello","prompt_cache_key":"cache-b-%d","store":true,"stream":true%s}`,
			chat, prevID,
		))
	case matrixTypeC:
		// Body has session but no install; header has install
		return []byte(fmt.Sprintf(
			`{"model":"gpt-5.4","input":"hello","prompt_cache_key":"cache-c-%d","store":true,"stream":true%s,"client_metadata":{"session_id":%q,"thread_id":"thr-1"}}`,
			chat, prevID, sessionID,
		))
	default: // matrixTypeD
		// Turn objects present but no install key
		turnJSON := fmt.Sprintf(`{"session_id":%q,"window_id":"w1","sandbox":"browser","turn_id":%q}`, sessionID, turnID)
		return []byte(fmt.Sprintf(
			`{"model":"gpt-5.4","input":"hello","prompt_cache_key":"cache-d-%d","store":true,"stream":true%s,"client_metadata":{"session_id":%q,"x-codex-turn-metadata":%q}}`,
			chat, prevID, sessionID, turnJSON,
		))
	}
}

// buildMatrixHeaders constructs client headers with traceable per-turn values.
func buildMatrixHeaders(inputType matrixInputType, chat, turn int) http.Header {
	sessionID := fmt.Sprintf("sess-%d", chat)
	turnID := fmt.Sprintf("turn-%d-%d", chat, turn)
	h := http.Header{
		"Session-Id":            {sessionID},
		"X-Codex-Beta-Features": {"{}"},
		"X-Client-Request-Id":   {turnID},
	}
	switch inputType {
	case matrixTypeA:
		h["X-Codex-Installation-Id"] = []string{"client-install-h"}
		turnJSON := fmt.Sprintf(`{"installation_id":"client-turn-h","x-codex-installation-id":"alt-turn-h","session_id":%q,"turn_id":%q}`, sessionID, turnID)
		h["X-Codex-Turn-Metadata"] = []string{turnJSON}
	case matrixTypeC:
		h["X-Codex-Installation-Id"] = []string{"client-install-h"}
	case matrixTypeD:
		turnJSON := fmt.Sprintf(`{"session_id":%q,"window_id":"w1","turn_id":%q}`, sessionID, turnID)
		h["X-Codex-Turn-Metadata"] = []string{turnJSON}
	}
	return h
}

func runMatrixTurn(t *testing.T, exec *CodexExecutor, auth *cliproxyauth.Auth,
	payload []byte, headers http.Header, next func() matrixCapture) matrixCapture {
	t.Helper()
	opts := core.Options{
		SourceFormat: sdktranslator.FormatOpenAIResponse,
		Headers:      headers,
	}
	req := core.Request{Model: "gpt-5.4", Payload: payload}
	response, err := exec.Execute(t.Context(), auth, req, opts)
	if err != nil {
		t.Fatalf("execute error: %v", err)
	}
	if got := ojson.GetBytes(response.Payload, "id"); got.Type != ojson.String || got.Str != "r1" {
		t.Fatalf("missing synthetic response ID: %s", response.Payload)
	}
	if got := ojson.GetBytes(response.Payload, "status"); got.Type != ojson.String || got.Str != "completed" {
		t.Fatalf("missing business terminal response: %s", response.Payload)
	}
	captured := next()
	if captured.path != "/responses" {
		t.Fatalf("route = %q, want /responses", captured.path)
	}
	matrixAssertHeader(t, captured.headers, "Authorization", []string{"Bearer synth-token-m1"})
	matrixAssertHeader(t, captured.headers, "Chatgpt-Account-Id", []string{"acc-synth-ws-1"})
	return captured
}

// matrixAssertJSON compares types, exact scalar values and object member counts.
// An empty expected raw value denotes absence, distinct from null or an empty string.
func matrixAssertJSON(t *testing.T, location string, got ojson.Result, wantRaw string) {
	t.Helper()
	if wantRaw == "" {
		if got.Exists() {
			t.Errorf("%s = %s, want absent", location, got.Raw)
		}
		return
	}
	want := ojson.Parse(wantRaw)
	if !got.Exists() || got.Type != want.Type || got.IsObject() != want.IsObject() || got.IsArray() != want.IsArray() {
		t.Errorf("%s = %s (type %v), want %s (type %v)", location, got.Raw, got.Type, wantRaw, want.Type)
		return
	}
	if want.IsObject() {
		gotMembers := make(map[string][]ojson.Result)
		got.ForEach(func(key, value ojson.Result) bool {
			gotMembers[key.Str] = append(gotMembers[key.Str], value)
			return true
		})
		wantMembers := make(map[string][]ojson.Result)
		want.ForEach(func(key, value ojson.Result) bool {
			wantMembers[key.Str] = append(wantMembers[key.Str], value)
			return true
		})
		for key, wantValues := range wantMembers {
			gotValues := gotMembers[key]
			if len(gotValues) != len(wantValues) {
				t.Errorf("%s.%s count = %d, want %d", location, key, len(gotValues), len(wantValues))
				continue
			}
			for i := range wantValues {
				matrixAssertJSON(t, fmt.Sprintf("%s.%s[%d]", location, key, i), gotValues[i], wantValues[i].Raw)
			}
		}
		for key := range gotMembers {
			if _, ok := wantMembers[key]; !ok {
				t.Errorf("%s has unexpected member %q", location, key)
			}
		}
		return
	}
	if want.IsArray() {
		gotItems, wantItems := got.Array(), want.Array()
		if len(gotItems) != len(wantItems) {
			t.Errorf("%s array length = %d, want %d", location, len(gotItems), len(wantItems))
			return
		}
		for i := range wantItems {
			matrixAssertJSON(t, fmt.Sprintf("%s[%d]", location, i), gotItems[i], wantItems[i].Raw)
		}
		return
	}
	if want.Type == ojson.String {
		if got.Str != want.Str {
			t.Errorf("%s = %q, want %q", location, got.Str, want.Str)
		}
	} else if got.Raw != want.Raw {
		t.Errorf("%s = %s, want %s", location, got.Raw, want.Raw)
	}
}

// HTTP header keys are case insensitive; count every value before comparing.
func matrixHeaderValues(headers http.Header, name string) []string {
	var keys []string
	for key := range headers {
		if strings.EqualFold(key, name) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var values []string
	for _, key := range keys {
		values = append(values, headers[key]...)
	}
	return values
}

func matrixAssertHeader(t *testing.T, headers http.Header, name string, want []string) {
	t.Helper()
	got := matrixHeaderValues(headers, name)
	if len(got) != len(want) {
		t.Errorf("%s value count = %d (%q), want %d (%q)", name, len(got), got, len(want), want)
		return
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s[%d] = %q, want %q", name, i, got[i], want[i])
		}
	}
}

func matrixAssertTurnHeaders(t *testing.T, headers http.Header, want []string) {
	t.Helper()
	got := matrixHeaderValues(headers, "X-Codex-Turn-Metadata")
	if len(got) != len(want) {
		t.Errorf("turn header value count = %d (%q), want %d (%q)", len(got), got, len(want), want)
		return
	}
	for i := range want {
		if !ojson.Valid(got[i]) {
			t.Errorf("turn header[%d] is invalid JSON: %q", i, got[i])
			continue
		}
		matrixAssertJSON(t, fmt.Sprintf("turn header[%d]", i), ojson.Parse(got[i]), want[i])
	}
}

// matrixAssertMetadata checks the outer occurrence count before separately
// decoding the one permitted body turn string and comparing all other members.
func matrixAssertMetadata(t *testing.T, body ojson.Result, wantMetadata, wantTurn string) {
	t.Helper()
	count := 0
	body.ForEach(func(key, value ojson.Result) bool {
		if key.Str == "client_metadata" {
			count++
		}
		return true
	})
	wantCount := 0
	if wantMetadata != "" {
		wantCount = 1
	}
	if count != wantCount {
		t.Errorf("client_metadata count = %d, want %d", count, wantCount)
	}
	metadata := body.Get("client_metadata")
	if !metadata.IsObject() {
		matrixAssertJSON(t, "client_metadata", metadata, wantMetadata)
		return
	}
	turnCount := 0
	metadata.ForEach(func(key, value ojson.Result) bool {
		if key.Str == "x-codex-turn-metadata" {
			turnCount++
			if value.Type != ojson.String || !ojson.Valid(value.Str) {
				t.Errorf("body turn must be a JSON string containing an object, got %s", value.Raw)
			} else {
				matrixAssertJSON(t, "body turn", ojson.Parse(value.Str), wantTurn)
			}
		}
		return true
	})
	wantTurnCount := 0
	if wantTurn != "" {
		wantTurnCount = 1
	}
	if turnCount != wantTurnCount {
		t.Errorf("body turn count = %d, want %d", turnCount, wantTurnCount)
	}
	withoutTurn := ojson.NewDocString(metadata.Raw)
	if errDelete := withoutTurn.Delete("x-codex-turn-metadata"); errDelete != nil {
		t.Fatal(errDelete)
	}
	matrixAssertJSON(t, "client_metadata except turn", ojson.Parse(withoutTurn.String()), wantMetadata)
}

// Expected objects are independent of production rewrites and specify every member.
func matrixExpectedObjects(inputType matrixInputType, chat, turn int, device bool, id string) (string, string, []string) {
	sessionID := fmt.Sprintf("sess-%d", chat)
	turnID := fmt.Sprintf("turn-%d-%d", chat, turn)
	flat := ""
	if device {
		flat = fmt.Sprintf(`"x-codex-installation-id":%q,`, id)
	}
	switch inputType {
	case matrixTypeA:
		bodyID, headerID := "client-turn-device", "client-turn-h"
		if device {
			bodyID, headerID = id, id
		} else {
			flat = `"x-codex-installation-id":"client-device",`
		}
		bodyTurn := fmt.Sprintf(`{"installation_id":%q,"x-codex-installation-id":"alt-turn-install","session_id":%q,"window_id":"w1","sandbox":"browser","turn_id":%q}`, bodyID, sessionID, turnID)
		headerTurn := fmt.Sprintf(`{"installation_id":%q,"x-codex-installation-id":"alt-turn-h","session_id":%q,"turn_id":%q}`, headerID, sessionID, turnID)
		return fmt.Sprintf(`{%s"installation_id":"alt-flat-install","session_id":%q}`, flat, sessionID), bodyTurn, []string{headerTurn}
	case matrixTypeB:
		if device {
			return fmt.Sprintf(`{"x-codex-installation-id":%q}`, id), "", nil
		}
		return "", "", nil
	case matrixTypeC:
		return fmt.Sprintf(`{%s"session_id":%q,"thread_id":"thr-1"}`, flat, sessionID), "", nil
	default:
		turnInstall := ""
		if device {
			turnInstall = fmt.Sprintf(`"installation_id":%q,`, id)
		}
		bodyTurn := fmt.Sprintf(`{%s"session_id":%q,"window_id":"w1","sandbox":"browser","turn_id":%q}`, turnInstall, sessionID, turnID)
		headerTurn := fmt.Sprintf(`{%s"session_id":%q,"window_id":"w1","turn_id":%q}`, turnInstall, sessionID, turnID)
		return fmt.Sprintf(`{%s"session_id":%q}`, flat, sessionID), bodyTurn, []string{headerTurn}
	}
}

// TestCodexDeviceFingerprintOffVsDeviceMatrix retains 20 chats × 5 executor
// inputs in both modes. Its fixed response ID and synthetic previous_response_id
// do not validate gateway conversation continuity; that needs a separate replay.
func TestCodexDeviceFingerprintOffVsDeviceMatrix(t *testing.T) {
	server, next := matrixServer(t)
	inject := true
	execOff := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "off"}})
	execDevice := NewCodexExecutor(&config.Config{Codex: config.CodexConfig{
		DeviceFingerprintMode:          "device",
		DeviceFingerprintInjectMissing: &inject,
	}})
	auth := matrixAuth(server.URL)
	wantUUID := testMatrixDeviceUUID("account-user\x00acc-synth-ws-1\x00user-synth-m1")

	for chat := 1; chat <= 20; chat++ {
		inputType := chatInputType(chat)
		for turn := 1; turn <= 5; turn++ {
			t.Run(fmt.Sprintf("chat%02d/turn%d", chat, turn), func(t *testing.T) {
				payload := buildMatrixPayload(inputType, chat, turn)
				headers := buildMatrixHeaders(inputType, chat, turn)
				for _, mode := range []struct {
					name   string
					exec   *CodexExecutor
					device bool
				}{{"off", execOff, false}, {"device", execDevice, true}} {
					t.Run(mode.name, func(t *testing.T) {
						beforePayload := string(payload)
						beforeHeaders := headers.Clone()
						got := runMatrixTurn(t, mode.exec, auth.Clone(), payload, headers, next)
						if string(payload) != beforePayload || !reflect.DeepEqual(headers, beforeHeaders) {
							t.Fatal("request construction mutated caller input")
						}
						// The ordinary off path does not forward the standalone client
						// installation header, including inputs A and C that supply it.
						var wantInstallHeaders []string
						if mode.device {
							wantInstallHeaders = []string{wantUUID}
						}
						matrixAssertHeader(t, got.headers, "X-Codex-Installation-Id", wantInstallHeaders)
						matrixAssertHeader(t, got.headers, "Session-Id", []string{fmt.Sprintf("sess-%d", chat)})
						matrixAssertHeader(t, got.headers, "X-Client-Request-Id", []string{fmt.Sprintf("turn-%d-%d", chat, turn)})
						matrixAssertHeader(t, got.headers, "X-Codex-Beta-Features", []string{"{}"})

						body := ojson.ParseBytes(got.body)
						wantMetadata, wantBodyTurn, wantTurnHeaders := matrixExpectedObjects(inputType, chat, turn, mode.device, wantUUID)
						matrixAssertMetadata(t, body, wantMetadata, wantBodyTurn)
						matrixAssertTurnHeaders(t, got.headers, wantTurnHeaders)
						matrixAssertJSON(t, "prompt_cache_key", body.Get("prompt_cache_key"), fmt.Sprintf(`"cache-%c-%d"`, 'a'+inputType, chat))
						matrixAssertJSON(t, "model", body.Get("model"), `"gpt-5.4"`)
						matrixAssertJSON(t, "store", body.Get("store"), `false`)
						matrixAssertJSON(t, "stream", body.Get("stream"), `true`)
					})
				}
			})
		}
	}

	// Cross-turn stability: same UUID in all 5 turns of each chat
	t.Run("cross_turn_uuid_stability", func(t *testing.T) {
		inject2 := true
		cfgDev2 := &config.Config{Codex: config.CodexConfig{
			DeviceFingerprintMode:          "device",
			DeviceFingerprintInjectMissing: &inject2,
		}}
		exec2 := NewCodexExecutor(cfgDev2)
		auth2 := matrixAuth(server.URL)

		// Run one Type B chat (guaranteed injection) for 5 turns
		var uuids []string
		for turn := 1; turn <= 5; turn++ {
			payload := buildMatrixPayload(matrixTypeB, 99, turn)
			headers := buildMatrixHeaders(matrixTypeB, 99, turn)
			result := runMatrixTurn(t, exec2, auth2.Clone(), payload, headers.Clone(), next)
			matrixAssertHeader(t, result.headers, "X-Codex-Installation-Id", []string{wantUUID})
			matrixAssertMetadata(t, ojson.ParseBytes(result.body), fmt.Sprintf(`{"x-codex-installation-id":%q}`, wantUUID), "")
			matrixAssertTurnHeaders(t, result.headers, nil)
			uuid := result.headers.Get("X-Codex-Installation-Id")
			uuids = append(uuids, uuid)
		}
		for i, u := range uuids {
			if u != uuids[0] {
				t.Errorf("turn%d UUID %s != turn1 UUID %s (cross-turn instability)", i+1, u, uuids[0])
			}
		}
		if uuids[0] != wantUUID {
			t.Errorf("stability: UUID %s != expected %s", uuids[0], wantUUID)
		}
	})
}

// These wire cases distinguish an absent turn from empty, null and non-string
// values. Header JSON and body JSON strings intentionally have different rules.
func TestCodexDeviceFingerprintTurnShapeMatrix(t *testing.T) {
	server, next := matrixServer(t)
	auth := matrixAuth(server.URL)
	wantUUID := testMatrixDeviceUUID("account-user\x00acc-synth-ws-1\x00user-synth-m1")
	minimalTurn := fmt.Sprintf(`{"installation_id":%q}`, wantUUID)
	const preserved = `"ordinary":"keep","big":900719925474099312345,"escaped":"snow \\ tail \"quoted\""`
	tests := []struct {
		name          string
		bodyTurn      string
		headerValues  []string
		wantNoInject  string
		wantInject    string
		wantHeaderOff []string
		wantHeaderNo  []string
		wantHeaderYes []string
	}{
		{name: "absent"},
		{name: "empty-string", bodyTurn: `""`, headerValues: []string{""}, wantInject: minimalTurn},
		{name: "invalid-json-string", bodyTurn: `"broken"`, headerValues: []string{"broken"}, wantInject: minimalTurn, wantHeaderOff: []string{"broken"}},
		{name: "encoded-array", bodyTurn: `"[1]"`, headerValues: []string{`[1]`}, wantInject: minimalTurn, wantHeaderOff: []string{`[1]`}},
		{name: "encoded-null", bodyTurn: `"null"`, headerValues: []string{`null`}, wantInject: minimalTurn, wantHeaderOff: []string{`null`}},
		{name: "literal-null", bodyTurn: `null`},
		{name: "literal-array", bodyTurn: `[1]`},
		{name: "literal-number", bodyTurn: `900719925474099312345`},
		{name: "literal-boolean", bodyTurn: `false`},
		{
			name: "empty-object", bodyTurn: `"{}"`, headerValues: []string{`{}`},
			wantNoInject: `{}`, wantInject: minimalTurn, wantHeaderOff: []string{`{}`},
			wantHeaderNo: []string{`{}`}, wantHeaderYes: []string{minimalTurn},
		},
		{
			name: "null-installation-member", bodyTurn: `"{\"installation_id\":null}"`,
			headerValues: []string{`{"installation_id":null}`}, wantNoInject: minimalTurn, wantInject: minimalTurn,
			wantHeaderOff: []string{`{"installation_id":null}`}, wantHeaderNo: []string{minimalTurn}, wantHeaderYes: []string{minimalTurn},
		},
		{
			name: "empty-installation-member", bodyTurn: `"{\"installation_id\":\"\"}"`,
			headerValues: []string{`{"installation_id":""}`}, wantNoInject: minimalTurn, wantInject: minimalTurn,
			wantHeaderOff: []string{`{"installation_id":""}`}, wantHeaderNo: []string{minimalTurn}, wantHeaderYes: []string{minimalTurn},
		},
		{
			name: "numeric-installation-member", bodyTurn: `"{\"installation_id\":123}"`,
			headerValues: []string{`{"installation_id":123}`}, wantNoInject: minimalTurn, wantInject: minimalTurn,
			wantHeaderOff: []string{`{"installation_id":123}`}, wantHeaderNo: []string{minimalTurn}, wantHeaderYes: []string{minimalTurn},
		},
		{
			name: "mixed-header-values", bodyTurn: `"{}"`,
			headerValues: []string{`{"installation_id":"old","ordinal":1,"big":900719925474099312345,"escaped":"snow \\ tail"}`, "broken", "", `null`, `[1]`, `{"ordinal":2}`, `{"installation_id":null,"ordinal":3}`},
			wantNoInject: `{}`, wantInject: minimalTurn,
			// Off retains the existing EnsureHeader first-value behavior.
			wantHeaderOff: []string{`{"installation_id":"old","ordinal":1,"big":900719925474099312345,"escaped":"snow \\ tail"}`},
			wantHeaderNo: []string{
				fmt.Sprintf(`{"installation_id":%q,"ordinal":1,"big":900719925474099312345,"escaped":"snow \\ tail"}`, wantUUID),
				`{"ordinal":2}`,
				fmt.Sprintf(`{"installation_id":%q,"ordinal":3}`, wantUUID),
			},
			wantHeaderYes: []string{
				fmt.Sprintf(`{"installation_id":%q,"ordinal":1,"big":900719925474099312345,"escaped":"snow \\ tail"}`, wantUUID),
				fmt.Sprintf(`{"installation_id":%q,"ordinal":2}`, wantUUID),
				fmt.Sprintf(`{"installation_id":%q,"ordinal":3}`, wantUUID),
			},
		},
	}
	for _, tt := range tests {
		for _, mode := range []string{"off", "no-inject", "inject"} {
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				inject := mode == "inject"
				cfg := &config.Config{Codex: config.CodexConfig{DeviceFingerprintMode: "device", DeviceFingerprintInjectMissing: &inject}}
				if mode == "off" {
					cfg.Codex.DeviceFingerprintMode = "off"
				}
				metadata := `{` + preserved
				if tt.bodyTurn != "" {
					metadata += `,"x-codex-turn-metadata":` + tt.bodyTurn
				}
				metadata += `}`
				payload := []byte(`{"model":"gpt-5.4","input":"hello","client_metadata":` + metadata + `}`)
				headers := http.Header{"X-Codex-Installation-Id": {"client"}}
				if tt.headerValues != nil {
					headers["X-Codex-Turn-Metadata"] = tt.headerValues
				}
				got := runMatrixTurn(t, NewCodexExecutor(cfg), auth.Clone(), payload, headers, next)
				body := ojson.ParseBytes(got.body)
				if mode == "off" {
					matrixAssertJSON(t, "off metadata", body.Get("client_metadata"), metadata)
					matrixAssertHeader(t, got.headers, "X-Codex-Turn-Metadata", tt.wantHeaderOff)
				} else {
					wantMetadata, wantTurn, wantHeaders := `{`+preserved+`}`, tt.wantNoInject, tt.wantHeaderNo
					if inject {
						wantMetadata = fmt.Sprintf(`{%s,"x-codex-installation-id":%q}`, preserved, wantUUID)
						wantTurn, wantHeaders = tt.wantInject, tt.wantHeaderYes
					}
					matrixAssertMetadata(t, body, wantMetadata, wantTurn)
					matrixAssertTurnHeaders(t, got.headers, wantHeaders)
				}
				var wantStandalone []string
				if inject {
					wantStandalone = []string{wantUUID}
				}
				matrixAssertHeader(t, got.headers, "X-Codex-Installation-Id", wantStandalone)
			})
		}
	}
}

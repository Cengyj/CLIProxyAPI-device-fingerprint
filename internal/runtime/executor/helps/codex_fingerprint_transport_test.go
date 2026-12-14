package helps

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
)

func TestCodexFingerprintOriginalTransport(t *testing.T) {
	auth := &cliproxyauth.Auth{Provider: "codex", ID: "fixture", ProxyURL: "direct", Metadata: map[string]any{"account_id": "a", "type": "codex", "access_token": "fixture"}}
	for _, utls := range []bool{false, true} {
		var baseline reflect.Type
		for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintOff, config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
			var decorated http.RoundTripper
			ctx := httptransport.WithDecorator(t.Context(), func(next http.RoundTripper) http.RoundTripper {
				decorated = next
				return next
			})
			if mode != config.CodexFingerprintOff {
				ctx = WithCodexFingerprintSnapshot(ctx, &CodexFingerprintSnapshot{Mode: mode, CredentialID: auth.ID})
			}
			client, err := NewCodexHTTPClient(ctx, &config.Config{}, auth, utls)
			if err != nil || decorated == nil || client.Timeout != 0 {
				t.Fatalf("%v transport construction: %v", mode, err)
			}
			if mode == config.CodexFingerprintOff {
				baseline = reflect.TypeOf(decorated)
				continue
			}
			wrapper, ok := client.Transport.(*codexTurnStateTransport)
			if !ok || wrapper.next != decorated || reflect.TypeOf(decorated) != baseline {
				t.Fatalf("%v changed transport %T / %T, want %v plus turn observer", mode, client.Transport, decorated, baseline)
			}
		}
	}
}

func TestCodexFingerprintRepeatedSources(t *testing.T) {
	const parent = `{"session_id":"P","thread_id":"T"}`
	const body = `{"client_metadata":{"session_id":"C1"}}`
	h := http.Header{"Session-Id": {" ", "P", "P"}, "Thread-Id": {"", "T", "U"}, "X-Codex-Turn-Metadata": {"", parent, parent}}
	ctx := WithCodexFingerprintSnapshot(t.Context(), &CodexFingerprintSnapshot{Mode: config.CodexFingerprintSession, IdentityProfile: CodexFingerprintIdentityProfile})
	if CodexTurnMetadataDefault(ctx, h) != parent || CodexTurnMetadataDefault(t.Context(), h) != "" {
		t.Fatal("unexpected turn metadata fallback")
	}
	auth := &cliproxyauth.Auth{Provider: "codex", ID: "fixture", Metadata: map[string]any{"type": "codex", "account_id": "a", "access_token": "fixture"}}
	client, errClient := NewCodexHTTPClient(ctx, nil, auth, false)
	if errClient != nil || client.Transport.(*codexTurnStateTransport).next != http.DefaultTransport {
		t.Fatalf("missing net/http default transport: %v", errClient)
	}
	in, err := CaptureCodexFingerprintInput(h, []byte(body), "", true)
	if err != nil || in.Session != "P" || in.Thread != "T" || !in.ThreadConflict || in.SessionConflict || in.ChildSession != "C1" {
		t.Fatalf("repeated values: %+v, %v", in, err)
	}
	legacy, err := CaptureCodexFingerprintInput(h, []byte(body), "", false)
	if err != nil || legacy.Session != "C1" || legacy.Thread != "" {
		t.Fatalf("legacy changed: %+v, %v", legacy, err)
	}
	h.Add("X-Codex-Turn-Metadata", `{"session_id":"Q"}`)
	in, err = CaptureCodexFingerprintInput(h, []byte(body), "", true)
	if err != nil || !in.SessionConflict || in.ChildSession != "" || in.Session != "P" {
		t.Fatalf("conflicting envelopes: %+v, %v", in, err)
	}
}

package helps

import (
	"context"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// These constants were independently calculated with Python hashlib/uuid from
// CliRelay's account subject and scoped-identifier algorithms, not this package.
const referenceInstallation = "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"
const referenceClientSession = "019ad750-1234-7abc-8def-0123456789ab"
const referenceSession = "019ad750-1234-7ae6-970d-5775e25e78e6"

func TestCodexIdentityReferenceDeviceHeaderPresence(t *testing.T) {
	headers := make(http.Header)
	headers.Set("X-Codex-Installation-Id", "client-device")
	headers.Set("Session-Id", referenceClientSession)
	headers.Set("Session_id", "conflicting-alias")
	headers.Set("Conversation_id", "client-conversation")
	headers.Set("Thread-Id", referenceClientSession)
	headers.Set("X-Codex-Window-Id", referenceClientSession+":0004")
	headers.Set("X-Client-Request-Id", referenceClientSession)
	snapshot, doc := identityTestPrepare(t, `{}`, headers)
	request := (&http.Request{Header: make(http.Header)}).WithContext(WithCodexIdentity(context.Background(), snapshot))
	ApplyCodexIdentityHeaders(request, identityTestAuth(), headers, "", doc.Bytes())
	for field, want := range map[string]string{
		"X-Codex-Installation-Id": referenceInstallation,
		"Session-Id":              referenceSession, "Session_id": referenceSession,
		"Conversation_id": referenceSession, "Thread-Id": referenceSession,
		"X-Codex-Window-Id": referenceSession + ":0004", "X-Client-Request-Id": referenceSession,
	} {
		if len(request.Header.Values(field)) == 0 {
			t.Errorf("required reference header %s is absent", field)
		} else if got := request.Header.Get(field); got != want {
			t.Errorf("%s = %q, independent reference value %q", field, got, want)
		}
	}
}

func TestCodexIdentityReferenceDeviceHeaderOverridesBodyConflict(t *testing.T) {
	headers := make(http.Header)
	headers.Set("Session-Id", referenceClientSession)
	raw := `{"client_metadata":{"x-codex-installation-id":null,"session_id":"different-body-session","thread_id":"body-only-thread","x-client-request-id":"body-request","conversation_id":"body-conversation","x-codex-turn-metadata":"{\"installation_id\":false,\"session_id\":\"different-turn-session\",\"turn_id\":\"keep-turn\"}"}}`
	snapshot, doc := identityTestPrepare(t, raw, headers)
	if snapshot == nil {
		t.Fatal("ordinary OAuth device request must be prepared")
	}
	for path, want := range map[string]string{
		"client_metadata.x-codex-installation-id": referenceInstallation,
		"client_metadata.session_id":              referenceSession,
		"client_metadata.thread_id":               "body-only-thread-816dbb0e49a12d69",
		"client_metadata.x-client-request-id":     "body-request",
		"client_metadata.conversation_id":         "body-conversation",
	} {
		if got := doc.Get(path); !got.Exists() || got.Type != ojson.String || got.String() != want {
			t.Errorf("%s = %s, want string %q", path, got.Raw, want)
		}
	}
	turn := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").String())
	if turn.Get("installation_id").String() != referenceInstallation || turn.Get("session_id").String() != referenceSession || turn.Get("turn_id").String() != "keep-turn" {
		t.Errorf("unexpected embedded turn: %s", turn.Raw)
	}
}

func TestCodexIdentityReferenceDeviceBodyOnlyAndInvalidTurn(t *testing.T) {
	for _, raw := range []string{
		`{"client_metadata":{"x-codex-installation-id":"","session_id":"body-only-session","thread_id":123,"x-codex-turn-metadata":"not-json"}}`,
		`{"client_metadata":null}`, `{"client_metadata":[]}`, `{"client_metadata":{}}`, `{}`,
	} {
		t.Run(raw, func(t *testing.T) {
			_, doc := identityTestPrepare(t, raw, nil)
			before := ojson.Parse(raw)
			if before.Get("client_metadata.x-codex-installation-id").Exists() {
				if doc.Get("client_metadata.x-codex-installation-id").String() != referenceInstallation || doc.Get("client_metadata.session_id").String() != "body-only-session-bb27c7c522ffe018" || doc.Get("client_metadata.thread_id").String() != "123-6005ce5debc396b1" || doc.Get("client_metadata.x-codex-turn-metadata").String() != "not-json" {
					t.Errorf("body-only reference behavior differs: %s", doc.String())
				}
			} else if doc.String() != raw {
				t.Errorf("absent/non-object metadata was changed: %s", doc.String())
			}
		})
	}
}

func TestCodexIdentityDeviceWebsocketProjectsFrameWithoutChangingHandshake(t *testing.T) {
	raw := `{"client_metadata":{"x-codex-installation-id":"client","session_id":"019ad750-1234-7abc-8def-0123456789ab","thread_id":"019ad750-1234-7abc-8def-0123456789ab","x-client-request-id":"019ad750-1234-7abc-8def-0123456789ab","x-codex-window-id":"019ad750-1234-7abc-8def-0123456789ab:0004"}}`
	doc := ojson.NewDocString(raw)
	snapshot, err := PrepareCodexWebsocketIdentity(context.Background(), identityTestConfig(), identityTestAuth(), false, nil, []byte(raw), doc)
	if err != nil || snapshot == nil {
		t.Fatalf("WS preparation: %v", err)
	}
	for key, want := range map[string]string{
		"x-codex-installation-id": referenceInstallation, "session_id": referenceSession,
		"thread_id": referenceSession, "x-codex-window-id": referenceSession + ":0004",
		"x-client-request-id": referenceClientSession,
	} {
		if got := doc.Get("client_metadata." + key).String(); got != want {
			t.Errorf("native frame %s = %q, want %q", key, got, want)
		}
	}
	for _, kind := range []string{"session", "thread", "window", "request"} {
		if snapshot.values[kind] != "" {
			t.Fatalf("frame-only %s contaminated the handshake", kind)
		}
	}
	if snapshot.ScopeExplicitCacheID("explicit-cache") != "explicit-cache-d5b292b021598170" {
		t.Fatal("cache identity differs from independently computed reference vector")
	}
}

func TestCodexIdentityReferenceDevicePinnedInstallation(t *testing.T) {
	raw := `{"client_metadata":{"x-codex-installation-id":null,"x-codex-turn-metadata":"{\"installation_id\":false}"}}`
	headers := make(http.Header)
	headers.Set("X-Codex-Installation-Id", "client-installation")
	cfg := identityTestConfig()
	cfg.Codex.IdentityConvergence.InstallationID = "  operator-device  "
	doc := ojson.NewDocString(raw)
	snapshot, err := PrepareCodexIdentity(context.Background(), cfg, identityTestAuth(), false, headers, []byte(raw), doc)
	if err != nil || snapshot == nil {
		t.Fatalf("pinned preparation: %v", err)
	}
	request := (&http.Request{}).WithContext(WithCodexIdentity(context.Background(), snapshot))
	ApplyCodexIdentityHeaders(request, identityTestAuth(), headers, "", doc.Bytes())
	if request.Header.Get("X-Codex-Installation-Id") != "operator-device" || doc.Get("client_metadata.x-codex-installation-id").String() != "operator-device" || ojson.Get(doc.Get("client_metadata.x-codex-turn-metadata").String(), "installation_id").String() != "operator-device" {
		t.Fatal("pinned installation did not reach all present copies")
	}
	other := *snapshot
	other.values = map[string]string{"installation": "different-device"}
	if snapshot.Binding() == other.Binding() || snapshot.ConnectionBinding(nil) == other.ConnectionBinding(nil) {
		t.Fatal("pinned installation change must invalidate a bound connection")
	}
	cfg.Codex.IdentityConvergence.Mode = config.CodexConvergenceOff
	doc = ojson.NewDocString(raw)
	if disabled, err := PrepareCodexIdentity(context.Background(), cfg, identityTestAuth(), false, headers, []byte(raw), doc); err != nil || disabled != nil || doc.String() != raw {
		t.Fatal("installation pin enabled an off request")
	}
}

func TestCodexIdentityReferenceDeviceFrameDoesNotReplaceCacheAliases(t *testing.T) {
	for _, conversation := range []string{``, `,"conversation_id":"different-conversation"`} {
		raw := `{"client_metadata":{"session_id":"019ad750-1234-7abc-8def-0123456789ab"` + conversation + `}}`
		doc := ojson.NewDocString(raw)
		snapshot, err := PrepareCodexWebsocketIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, []byte(raw), doc)
		if err != nil {
			t.Fatal(err)
		}
		req := (&http.Request{Header: http.Header{"Session_id": {"cache"}, "Conversation_id": {"cache"}}}).WithContext(WithCodexIdentity(t.Context(), snapshot))
		ApplyCodexIdentityHeaders(req, identityTestAuth(), nil, "", doc.Bytes())
		if req.Header.Get("Session_id") != "cache" || req.Header.Get("Conversation_id") != "cache" {
			t.Fatalf("frame-derived session replaced an independent cache alias: %v", req.Header)
		}
		if conversation == "" && doc.Get("client_metadata.conversation_id").Exists() {
			t.Fatal("missing optional body alias must not be injected")
		}
		if conversation != "" && doc.Get("client_metadata.conversation_id").String() != "different-conversation" {
			t.Fatal("native frame alias must retain its original value")
		}
	}
}

func TestCodexIdentityWebsocketPreservesNonStringTurnCarrier(t *testing.T) {
	for _, raw := range []string{`null`, `true`, `123`, `[]`, `{"installation_id":"client","session_id":"session"}`} {
		t.Run(raw, func(t *testing.T) {
			doc := ojson.NewDocString(`{"client_metadata":{"x-codex-installation-id":"client"}}`)
			if err := doc.SetRaw("client_metadata.x-codex-turn-metadata", raw); err != nil {
				t.Fatal(err)
			}
			original := doc.Bytes()
			_, err := PrepareCodexWebsocketIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, original, doc)
			if err != nil {
				t.Fatal(err)
			}
			if got := doc.Get("client_metadata.x-codex-turn-metadata").Raw; got != raw {
				t.Fatalf("non-protocol carrier coerced: got %s want %s", got, raw)
			}
			if got := doc.Get("client_metadata.x-codex-installation-id").String(); got != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
				t.Fatal("valid adjacent identity carrier was not projected")
			}
		})
	}
}

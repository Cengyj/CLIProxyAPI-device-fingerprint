package helps

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func TestCodexIdentityPartialDiagnostics(t *testing.T) {
	logger := log.StandardLogger()
	oldLevel, oldHooks := logger.GetLevel(), logger.ReplaceHooks(make(log.LevelHooks))
	hook := logtest.NewGlobal()
	logger.SetLevel(log.DebugLevel)
	defer func() { logger.SetLevel(oldLevel); logger.ReplaceHooks(oldHooks) }()
	for _, source := range []string{"http_body_only", "header_source", "websocket_body_only", "websocket_header_conflict"} {
		t.Run(source, func(t *testing.T) {
			for _, adapter := range []string{"headers", "frame"} {
				t.Run(adapter, func(t *testing.T) {
					for _, action := range []string{"unchanged", "delete_metadata", "delete_identity", "override_identity", "override_turn", "unknown_turn_field", "add_identity"} {
						t.Run(action, func(t *testing.T) {
							raw := `{"client_metadata":{"session_id":"client-session","x-codex-turn-metadata":"{\"session_id\":\"client-session\",\"turn_id\":\"unchanged\"}"}}`
							var headers http.Header
							if source == "header_source" {
								headers = http.Header{"Session-Id": {"client-session"}}
							} else if source == "websocket_header_conflict" {
								headers = http.Header{"Session-Id": {"different-connection-session"}}
							}
							var snapshot *CodexIdentitySnapshot
							var doc *ojson.Doc
							if strings.HasPrefix(source, "websocket_") {
								doc = ojson.NewDocString(raw)
								var errPrepare error
								snapshot, errPrepare = PrepareCodexWebsocketIdentity(context.Background(), identityTestConfig(), identityTestAuth(), false, headers, []byte(raw), doc)
								if errPrepare != nil || snapshot == nil {
									t.Fatalf("prepare native frame identity: %v", errPrepare)
								}
							} else {
								snapshot, doc = identityTestPrepare(t, raw, headers)
							}
							wantSession := "client-session-74ed1d76e301f75d"
							if doc.Get("client_metadata.session_id").String() != wantSession || ojson.Get(doc.Get("client_metadata.x-codex-turn-metadata").String(), "session_id").String() != wantSession {
								t.Fatalf("projection precondition differs for %s: %s", source, doc.String())
							}
							switch action {
							case "delete_metadata":
								_ = doc.Delete("client_metadata")
							case "delete_identity":
								_ = doc.Delete("client_metadata.session_id")
							case "override_identity":
								_ = doc.Set("client_metadata.session_id", "configured")
							case "add_identity":
								_ = doc.Set("client_metadata.thread_id", "configured")
							case "override_turn", "unknown_turn_field":
								turn := ojson.NewDocString(doc.Get("client_metadata.x-codex-turn-metadata").String())
								key := "session_id"
								if action == "unknown_turn_field" {
									key = "unknown"
								}
								_ = turn.Set(key, "configured")
								_ = doc.Set("client_metadata.x-codex-turn-metadata", turn.String())
							}
							before := doc.String()
							request, _ := http.NewRequestWithContext(WithCodexIdentity(context.Background(), snapshot), http.MethodPost, "https://example.invalid", nil)
							hook.Reset()
							if adapter == "headers" {
								ApplyCodexIdentityHeaders(request, identityTestAuth(), headers, "", []byte(before))
							} else {
								ObserveCodexIdentityFinal(request.Context(), snapshot, []byte(before))
							}
							partial := false
							for _, entry := range hook.AllEntries() {
								if entry.Message != "codex identity partially applied" {
									continue
								}
								partial = true
								if entry.Data["identity_reason"] != "explicit_override_or_filter" {
									t.Errorf("unexpected diagnostic: %v", entry.Data)
								}
								fields, ok := entry.Data["identity_fields"].([]string)
								if !ok || len(fields) == 0 {
									t.Errorf("missing finite field categories: %v", entry.Data)
								}
								var wantFields []string
								switch action {
								case "delete_metadata":
									wantFields = []string{"session_id", "x-codex-turn-metadata"}
								case "delete_identity", "override_identity":
									wantFields = []string{"session_id"}
								case "override_turn":
									wantFields = []string{"session"}
								}
								if !reflect.DeepEqual(fields, wantFields) {
									t.Errorf("wrong changed field categories: got=%v want=%v", fields, wantFields)
								}
								message, errString := entry.String()
								if errString != nil {
									t.Fatal(errString)
								}
								if strings.Contains(message, "client-session") || strings.Contains(message, "configured") {
									t.Error("diagnostic leaked identity values")
								}
							}
							// Only changes to fields actually projected in this preparation
							// are partial application. A newly added, unsourced thread is not.
							want := action == "delete_metadata" || action == "delete_identity" || action == "override_identity" || action == "override_turn"
							if partial != want {
								t.Errorf("partial=%t want=%t", partial, want)
							}
							if doc.String() != before {
								t.Fatal("final observer changed business payload")
							}
						})
					}
				})
			}
		})
	}
}

func TestCodexIdentityLiveSkippedSubject(t *testing.T) {
	captured := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{"access_token": "opaque"}}
	for _, which := range []string{"unchanged_missing", "resolved", "different_mode", "removed"} {
		t.Run(which, func(t *testing.T) {
			current := captured.Clone()
			switch which {
			case "resolved":
				current.Metadata["account_id"] = "resolved-account"
			case "different_mode":
				current.Metadata[config.CodexConvergenceMetadataKey] = "off"
			}
			before := current.Clone()
			ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(string) (*coreauth.Auth, bool) { return current, which != "removed" })
			if got := MatchesLiveCodexIdentity(ctx, identityTestConfig(), captured, nil, nil); got != (which == "unchanged_missing") {
				t.Errorf("skip binding=%t for %s", got, which)
			}
			if !reflect.DeepEqual(before, current) {
				t.Fatal("mutated live credential")
			}
		})
	}
}

func TestCodexIdentityLiveWireSubjectRetainsTrustedOwnerBinding(t *testing.T) {
	captured := identityTestAuth()
	captured.Metadata["access_token"] = identityTestJWT("conflicting-account", "user-A")
	snapshot, errPrepare := PrepareCodexIdentity(context.Background(), identityTestConfig(), captured, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
	if errPrepare != nil || snapshot == nil {
		t.Fatalf("metadata wire subject must prepare independently of trusted-owner conflict: %v", errPrepare)
	}
	if snapshot.values["installation"] != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
		t.Fatal("metadata wire subject changed with conflicting claims")
	}
	for _, which := range []string{"unchanged_conflict", "resolved", "different_mode", "removed"} {
		t.Run(which, func(t *testing.T) {
			current := captured.Clone()
			switch which {
			case "resolved":
				current.Metadata["access_token"] = "opaque"
			case "different_mode":
				current.Metadata[config.CodexConvergenceMetadataKey] = "off"
			}
			before := current.Clone()
			ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(string) (*coreauth.Auth, bool) { return current, which != "removed" })
			if got := MatchesLiveCodexIdentity(ctx, identityTestConfig(), captured, nil, snapshot); got != (which == "unchanged_conflict") {
				t.Errorf("wire subject retained a stale owner or policy binding: match=%t for %s", got, which)
			}
			if !reflect.DeepEqual(before, current) {
				t.Fatal("mutated live credential")
			}
		})
	}
}

func TestCodexIdentityDeviceConflictedOwnerGrantContinuity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		before  map[string]string
		after   map[string]string
		matches bool
	}{
		{"unchanged_conflict", map[string]string{"access_token": identityTestJWT("account-B", "user-B")}, nil, true},
		{"conflicting_account_changes", map[string]string{"access_token": identityTestJWT("account-B", "user-B")}, map[string]string{"access_token": identityTestJWT("account-C", "user-C")}, false},
		{"conflicting_user_changes", map[string]string{"access_token": identityTestJWT("account-B", "user-B")}, map[string]string{"access_token": identityTestJWT("account-B", "user-C")}, false},
		{"conflicting_id_token_changes", map[string]string{"id_token": identityTestJWT("account-B", "user-B")}, map[string]string{"id_token": identityTestJWT("account-C", "user-C")}, false},
		{"conflicting_id_user_changes", map[string]string{"id_token": identityTestJWT("account-B", "user-B")}, map[string]string{"id_token": identityTestJWT("account-B", "user-C")}, false},
		{"conflict_refresh_token_changes", map[string]string{"access_token": identityTestJWT("account-B", "user-B"), "refresh_token": "grant-1"}, map[string]string{"refresh_token": "grant-2"}, false},
		{"conflict_same_claims_new_grant", map[string]string{"access_token": identityTestJWT("account-B", "user-B")}, map[string]string{"access_token": identityTestJWT("account-B", "user-B") + "-rotated"}, false},
		{"trusted_same_claims_new_grant", map[string]string{"access_token": identityTestJWT("account-A", "user-A")}, map[string]string{"access_token": identityTestJWT("account-A", "user-A") + "-rotated", "refresh_token": "grant-2", "id_token": identityTestJWT("account-A", "user-A")}, true},
		{"trusted_opaque_token_rotation", nil, map[string]string{"access_token": "rotated-opaque"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := identityTestAuth()
			for key, value := range tc.before {
				captured.Metadata[key] = value
			}
			current := captured.Clone()
			for key, value := range tc.after {
				current.Metadata[key] = value
			}
			prepare := func(auth *coreauth.Auth) *CodexIdentitySnapshot {
				t.Helper()
				snapshot, errPrepare := PrepareCodexWebsocketIdentity(context.Background(), identityTestConfig(), auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
				if errPrepare != nil || snapshot == nil {
					t.Fatalf("prepare device snapshot: %v", errPrepare)
				}
				return snapshot
			}
			before, after := prepare(captured), prepare(current)
			if !reflect.DeepEqual(before.subject, after.subject) || !reflect.DeepEqual(before.values, after.values) {
				t.Fatal("token version must not change the metadata-based outbound identity")
			}
			ctx := coreauth.WithWebsocketAuthSnapshot(context.Background(), func(string) (*coreauth.Auth, bool) { return current.Clone(), true })
			if got := MatchesLiveCodexIdentity(ctx, identityTestConfig(), captured, nil, before); got != tc.matches {
				t.Errorf("live credential matches=%t, want=%t", got, tc.matches)
			}
			if got := before.ConnectionBinding(nil) == after.ConnectionBinding(nil); got != tc.matches {
				t.Errorf("connection binding matches=%t, want=%t", got, tc.matches)
			}
		})
	}
}

func TestCodexIdentityClientTurnIsOutsideProjectionDiagnostics(t *testing.T) {
	logger := log.StandardLogger()
	oldLevel, oldHooks := logger.GetLevel(), logger.ReplaceHooks(make(log.LevelHooks))
	hook := logtest.NewGlobal()
	logger.SetLevel(log.DebugLevel)
	defer func() { logger.SetLevel(oldLevel); logger.ReplaceHooks(oldHooks) }()
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceOff, config.CodexConvergenceDevice} {
		for _, location := range []string{"outer", "embedded"} {
			for _, tc := range []struct {
				name, field string
				value       any
				partial     bool
			}{
				{"new_id", "turn_id", "operator-turn", true},
				{"new_time", "turn_started_at_unix_ms", int64(42), true},
				{"null_id", "turn_id", nil, false},
				{"blank_id", "turn_id", " ", false},
				{"null_time", "turn_started_at_unix_ms", nil, false},
				{"invalid_final_time", "turn_started_at_unix_ms", true, true},
			} {
				t.Run(string(mode)+"/"+location+"/"+tc.name, func(t *testing.T) {
					raw := `{"client_metadata":{}}`
					if location == "embedded" {
						raw = `{"client_metadata":{"x-codex-turn-metadata":"{}"}}`
					}
					cfg := identityTestConfig()
					cfg.Codex.IdentityConvergence.Mode = mode
					doc := ojson.NewDocString(raw)
					snapshot, err := PrepareCodexIdentity(context.Background(), cfg, identityTestAuth(), false, nil, []byte(raw), doc)
					if err != nil {
						t.Fatal(err)
					}
					if location == "outer" {
						_ = doc.Set("client_metadata."+tc.field, tc.value)
					} else {
						turn := ojson.NewDocString(doc.Get("client_metadata.x-codex-turn-metadata").String())
						_ = turn.Set(tc.field, tc.value)
						_ = doc.Set("client_metadata.x-codex-turn-metadata", turn.String())
					}
					before := doc.String()
					hook.Reset()
					ObserveCodexIdentityFinal(context.Background(), snapshot, []byte(before))
					partial := false
					for _, entry := range hook.AllEntries() {
						if entry.Message == "codex identity partially applied" {
							partial = true
							if !reflect.DeepEqual(entry.Data["identity_fields"], []string{"turn"}) {
								t.Errorf("diagnostic has unexpected field categories: %v", entry.Data)
							}
						}
					}
					if partial || doc.String() != before {
						t.Fatalf("partial=%t mode=%s expected=%t; read-only observer payload=%s", partial, mode, tc.partial, doc.String())
					}
				})
			}
		}
	}
}

func TestCodexIdentityFinalDeletionOfAlreadyAlignedTurn(t *testing.T) {
	// This independent device vector is already equal before projection. A
	// later user deletion still changes a targeted field and must be observed.
	raw := `{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"f2cbc092-9090-4f84-97f1-2e1b9b2f6184\"}"}}`
	headers := http.Header{"Session-Id": {"12345678-1234-4234-8234-123456789abc"}}
	snapshot, doc := identityTestPrepare(t, raw, headers)
	if doc.String() != raw {
		t.Fatal("already aligned vector changed")
	}
	_ = doc.Set("client_metadata.x-codex-turn-metadata", "{}")
	before := doc.String()
	fields := make(map[string]bool)
	codexIdentityBodyPartialFields(snapshot, doc.Bytes(), fields)
	if !fields["session"] || doc.String() != before {
		t.Fatalf("final deletion diagnostic=%v, payload=%s", fields, doc.String())
	}
}

func TestCodexIdentityHeaderOnlyDoesNotDiagnoseUntouchedBody(t *testing.T) {
	for _, mode := range []config.CodexConvergenceMode{config.CodexConvergenceDevice} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := identityTestConfig()
			cfg.Codex.IdentityConvergence.Mode = mode
			raw := []byte(`{"client_metadata":{"session_id":"body-original","turn_id":"body-turn","x-codex-turn-metadata":"{\"turn_id\":\"embedded-original\",\"turn_started_at_unix_ms\":42}"}}`)
			snapshot, err := PrepareCodexIdentity(context.Background(), cfg, identityTestAuth(), false, http.Header{"Session-Id": {"header-session"}}, raw, nil)
			if err != nil || snapshot == nil {
				t.Fatalf("prepare header-only identity: %v", err)
			}
			fields := make(map[string]bool)
			codexIdentityBodyPartialFields(snapshot, raw, fields)
			if len(fields) != 0 {
				t.Fatalf("untouched image body was incorrectly diagnosed: %v", fields)
			}
		})
	}
}

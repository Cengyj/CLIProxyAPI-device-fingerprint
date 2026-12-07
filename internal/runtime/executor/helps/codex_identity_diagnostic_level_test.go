package helps

import (
	"io"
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

func codexDiagnosticLevelHook(t *testing.T) *logtest.Hook {
	t.Helper()
	logger := log.StandardLogger()
	oldLevel, oldOutput := logger.GetLevel(), logger.Out
	oldHooks := logger.ReplaceHooks(make(log.LevelHooks))
	hook := logtest.NewGlobal()
	logger.SetOutput(io.Discard)
	t.Cleanup(func() {
		logger.SetLevel(oldLevel)
		logger.SetOutput(oldOutput)
		logger.ReplaceHooks(oldHooks)
	})
	return hook
}

func TestCodexDiagnosticLevelDoesNotChangePreparation(t *testing.T) {
	hook := codexDiagnosticLevelHook(t)
	for _, websocket := range []bool{false, true} {
		name := "http"
		if websocket {
			name = "websocket"
		}
		t.Run(name, func(t *testing.T) {
			type result struct {
				body, binding, connection string
				headers                   http.Header
			}
			var first result
			for _, level := range []log.Level{log.InfoLevel, log.DebugLevel} {
				log.SetLevel(level)
				hook.Reset()
				auth := identityTestAuth()
				raw := `{"client_metadata":{"session_id":"client-session","thread_id":"client-thread","x-codex-turn-metadata":"{\"session_id\":\"client-session\",\"turn_id\":\"private-turn\"}"}}`
				doc := ojson.NewDocString(raw)
				original := http.Header{
					"Session-Id": {"client-session"}, "Thread-Id": {"client-thread"},
					"X-Codex-Installation-Id": {"client-installation"},
				}
				beforeHeaders := original.Clone()
				prepare := PrepareCodexIdentity
				if websocket {
					prepare = PrepareCodexWebsocketIdentity
				}
				snapshot, err := prepare(t.Context(), identityTestConfig(), auth, false, original, []byte(raw), doc)
				if err != nil || snapshot == nil {
					t.Fatalf("prepare identity: %v", err)
				}
				if doc.Get("client_metadata.session_id").String() != "client-session-74ed1d76e301f75d" {
					t.Fatal("independent session vector changed")
				}
				if errDelete := doc.Delete("client_metadata.thread_id"); errDelete != nil {
					t.Fatal(errDelete)
				}
				body := doc.String()
				ctx := WithCodexIdentity(t.Context(), snapshot)
				ctx, err = WithCodexClientProfile(ctx, config.CodexHeaderDefaults{}, CodexClientVersionSnapshot{
					minimums: map[string]string{"log-fixture-model": "0.777.0"},
				})
				if err != nil {
					t.Fatal(err)
				}
				request := (&http.Request{Header: http.Header{"Session_id": {"synthetic-cache"}}}).WithContext(ctx)
				ApplyCodexIdentityHeaders(request, auth, original, "log-fixture-model", []byte(body))
				if errProfile := ApplyCodexClientProfileHeaders(request.Context(), request.Header, "log-fixture-model", websocket); errProfile != nil {
					t.Fatal(errProfile)
				}
				if request.Header.Get("Session-Id") != "client-session-74ed1d76e301f75d" || request.Header.Get("X-Codex-Installation-Id") != "6b185ee7-0e21-4b70-b3d2-24d11d9e5137" {
					t.Fatal("identity headers lost independent vectors")
				}
				if doc.String() != body || !reflect.DeepEqual(original, beforeHeaders) {
					t.Fatal("diagnostics or headers changed the final body or original headers")
				}
				got := result{body: body, binding: snapshot.Binding(), connection: snapshot.ConnectionBinding(request.Header), headers: request.Header}
				if level == log.InfoLevel {
					first = got
					if len(hook.AllEntries()) != 0 {
						t.Fatal("Info emitted Debug-only diagnostic events")
					}
					continue
				}
				if !reflect.DeepEqual(got, first) {
					t.Fatal("log level changed business output or connection binding")
				}
				entries := hook.AllEntries()
				if len(entries) != 3 {
					t.Fatalf("expected preparation, partial and product diagnostics, got %d", len(entries))
				}
				if entries[0].Message != "codex identity prepared" ||
					entries[0].Data["identity_algorithm"] != "account-scoped-client-identifiers-v1" ||
					entries[0].Data["identity_subject_kind"] != "account_user" ||
					entries[0].Data["identity_source"] != "global" {
					t.Fatalf("preparation diagnostic lost safe categories: %v", entries[0])
				}
				if entries[1].Message != "codex identity partially applied" || !reflect.DeepEqual(entries[1].Data["identity_fields"], []string{"thread_id"}) {
					t.Fatalf("final deletion was not diagnosed: %v", entries[1])
				}
				if entries[2].Message != "codex convergence client product headers prepared" || entries[2].Data["client_profile"] != "static" || entries[2].Data["client_profile_websocket"] != websocket {
					t.Fatalf("product diagnostic lost safe categories: %v", entries[2])
				}
				for _, entry := range entries {
					message, errString := entry.String()
					if errString != nil {
						t.Fatal(errString)
					}
					for _, secret := range []string{"client-session", "client-thread", "private-turn", "account-A", "user-A", "opaque-local-token", "synthetic-cache"} {
						if strings.Contains(message, secret) {
							t.Fatalf("diagnostic leaked an identity or credential value: %s", secret)
						}
					}
				}
			}
		})
	}
}

func TestCodexInfoLevelRetainsRetryAndValidationGuards(t *testing.T) {
	codexDiagnosticLevelHook(t)
	log.SetLevel(log.InfoLevel)
	raw := []byte(`{"client_metadata":{"session_id":"client-session"}}`)
	headers := http.Header{"Session-Id": {"client-session"}}
	auth := identityTestAuth()
	doc := ojson.NewDoc(raw)
	snapshot, err := PrepareCodexIdentity(t.Context(), identityTestConfig(), auth, false, headers, raw, doc)
	if err != nil || snapshot == nil {
		t.Fatalf("prepare identity: %v", err)
	}
	request := (&http.Request{Header: make(http.Header)}).WithContext(WithCodexIdentity(t.Context(), snapshot))
	final := doc.Bytes()
	ApplyCodexIdentityHeaders(request, auth, headers, "", final)
	want := request.Header.Clone()
	if _, ok := request.Context().Value(codexIdentityHeadersKey{}).(http.Header); !ok {
		t.Fatal("Info skipped the encoding retry snapshot")
	}
	request.Header["Session-Id"][0] = "retry-modified"
	request.Header["session-id"] = []string{"retry-case-alias"}
	request.Header.Set("X-Client-Request-Id", "retry-added")
	log.SetLevel(log.DebugLevel)
	ApplyCodexIdentityHeaders(request, auth, headers, "", final)
	if !reflect.DeepEqual(request.Header, want) {
		t.Fatal("encoding retry did not restore the Info snapshot including absence")
	}
	log.SetLevel(log.InfoLevel)
	badOriginal := []byte(`{"model":"first","mo\u0064el":"second"}`)
	_, errOriginal := PrepareCodexIdentity(t.Context(), identityTestConfig(), auth, false, nil, badOriginal, ojson.NewDoc(badOriginal))
	assertIdentityValidationRejection(t, errOriginal, "duplicate JSON key")
	badFinal := []byte(`{"tools":[{"name":"first","na\u006de":"second"}]}`)
	assertIdentityValidationRejection(t, CheckCodexIdentityFinal(snapshot, badFinal), "duplicate JSON key")
	badHeaders := http.Header{"X-Codex-Turn-Metadata": {`{"turn_id":"first","turn_\u0069d":"second"}`}}
	assertIdentityValidationRejection(t, CheckCodexIdentityFinalHeaders(request.Context(), badHeaders), "duplicate JSON key in turn metadata")
	missing := &coreauth.Auth{Provider: "codex", Metadata: map[string]any{}}
	validationOnly, errMissing := PrepareCodexIdentity(t.Context(), identityTestConfig(), missing, false, nil, raw, ojson.NewDoc(raw))
	if errMissing != nil || validationOnly == nil || validationOnly.Mode() != config.CodexConvergenceDevice {
		t.Fatalf("missing subject lost the device validation boundary: %v", errMissing)
	}
	assertIdentityValidationRejection(t, CheckCodexIdentityFinal(validationOnly, badFinal), "duplicate JSON key")
}

func TestCodexIdentityObservationTracksCurrentLogLevel(t *testing.T) {
	hook := codexDiagnosticLevelHook(t)
	for _, levels := range [][2]log.Level{{log.InfoLevel, log.DebugLevel}, {log.DebugLevel, log.InfoLevel}} {
		t.Run(levels[0].String()+"_to_"+levels[1].String(), func(t *testing.T) {
			log.SetLevel(levels[0])
			raw := `{"client_metadata":{"session_id":"client-session"}}`
			doc := ojson.NewDocString(raw)
			snapshot, err := PrepareCodexWebsocketIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, []byte(raw), doc)
			if err != nil || snapshot == nil {
				t.Fatalf("prepare frame: %v", err)
			}
			if errDelete := doc.Delete("client_metadata.session_id"); errDelete != nil {
				t.Fatal(errDelete)
			}
			body := doc.String()
			hook.Reset()
			log.SetLevel(levels[1])
			ObserveCodexIdentityFinal(t.Context(), snapshot, []byte(body))
			entries := hook.AllEntries()
			if levels[1] == log.DebugLevel {
				if len(entries) != 1 || entries[0].Message != "codex identity partially applied" || !reflect.DeepEqual(entries[0].Data["identity_fields"], []string{"session_id"}) {
					t.Fatalf("Info preparation lost the evidence needed by later Debug observation: %v", entries)
				}
			} else if len(entries) != 0 {
				t.Fatal("Info observation retained Debug-only work")
			}
			if doc.String() != body {
				t.Fatal("observation restored the deleted final field")
			}
		})
	}
}

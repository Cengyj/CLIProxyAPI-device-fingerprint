package helps

import (
	"bytes"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFingerprintRound2EmbeddedAliasesConvergeWithoutBusinessMutation(t *testing.T) {
	t.Parallel()
	const embedded = `{"installation_id":"old-installation","x-codex-installation-id":"old-installation-alias","session_id":"old-session","session-id":"old-session-alias","thread_id":"old-thread","thread-id":"old-thread-alias","window_id":"old-window","x-codex-window-id":"old-window-alias","turn_id":"old-turn","turn-id":"old-turn-alias","turn_started_at_unix_ms":1,"x-client-request-id":"old-request","client_request_id":"old-request-alias","sandbox":{"session-id":"business-session"},"unknown":"保留🙂"}`
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintOff, config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		t.Run(string(mode), func(t *testing.T) {
			snapshot := fingerprintFixtureSnapshot(t, mode)
			ctx := WithCodexFingerprintSnapshot(t.Context(), snapshot)
			headers := http.Header{"X-Codex-Turn-Metadata": {embedded}}
			beforeHeaders := headers.Clone()
			doc := ojson.NewDocString(`{"input":[{"arguments":{"session-id":"business-session","thread-id":"business-thread","client_request_id":"business-request"}}]}`)
			if errSet := doc.Set("client_metadata.x-codex-turn-metadata", embedded); errSet != nil {
				t.Fatal(errSet)
			}
			beforeBody := bytes.Clone(doc.Bytes())
			business := strings.Clone(doc.Get("input").Raw)
			if errHeaders := ApplyCodexFingerprintHeaders(ctx, headers); errHeaders != nil {
				t.Fatal(errHeaders)
			}
			if errBody := ApplyCodexFingerprintBody(ctx, doc, true, false); errBody != nil {
				t.Fatal(errBody)
			}
			if mode == config.CodexFingerprintOff {
				if !reflect.DeepEqual(headers, beforeHeaders) || !bytes.Equal(doc.Bytes(), beforeBody) {
					t.Fatal("off changed an embedded alias or business payload")
				}
				return
			}
			for carrier, raw := range map[string]string{"header": headers.Get("X-Codex-Turn-Metadata"), "body": doc.Get("client_metadata.x-codex-turn-metadata").String()} {
				expected := map[string]string{"installation_id": snapshot.Installation, "x-codex-installation-id": snapshot.Installation}
				if mode != config.CodexFingerprintDevice {
					for key, value := range map[string]string{"session_id": snapshot.Session, "session-id": snapshot.Session, "thread_id": snapshot.Thread, "thread-id": snapshot.Thread, "window_id": snapshot.Window, "x-codex-window-id": snapshot.Window, "turn_id": snapshot.Turn, "turn-id": snapshot.Turn, "x-client-request-id": snapshot.Thread, "client_request_id": snapshot.Thread} {
						expected[key] = value
					}
				}
				for key, want := range expected {
					if got := ojson.Get(raw, key).String(); got != want {
						t.Errorf("%s %s=%q, want %q", carrier, key, got, want)
					}
				}
				if mode == config.CodexFingerprintDevice {
					for _, key := range []string{"session_id", "session-id", "thread_id", "thread-id", "window_id", "x-codex-window-id", "turn_id", "turn-id", "turn_started_at_unix_ms", "x-client-request-id", "client_request_id"} {
						if ojson.Get(raw, key).Raw != ojson.Get(embedded, key).Raw {
							t.Errorf("device changed %s %s", carrier, key)
						}
					}
				} else if got := ojson.Get(raw, "turn_started_at_unix_ms").Int(); got != snapshot.StartedAtUnixMS {
					t.Errorf("%s timestamp=%d, want %d", carrier, got, snapshot.StartedAtUnixMS)
				}
				if ojson.Get(raw, "sandbox.session-id").String() != "business-session" || ojson.Get(raw, "unknown").String() != "保留🙂" {
					t.Errorf("%s changed unknown or nested business content", carrier)
				}
			}
			if doc.Get("input").Raw != business {
				t.Fatal("embedded alias convergence recursively changed tool arguments")
			}
		})
	}
}

func TestCodexFingerprintRound2EmbeddedRequestAliasesAreExistingOnly(t *testing.T) {
	t.Parallel()
	for _, mode := range []config.CodexFingerprintMode{config.CodexFingerprintDevice, config.CodexFingerprintSession, config.CodexFingerprintFull} {
		ctx := WithCodexFingerprintSnapshot(t.Context(), fingerprintFixtureSnapshot(t, mode))
		for _, existing := range []string{`{}`, `{"unknown":"preserve"}`} {
			headers := http.Header{"X-Codex-Turn-Metadata": {existing}}
			doc := ojson.NewDocString(`{}`)
			if errSet := doc.Set("client_metadata.x-codex-turn-metadata", existing); errSet != nil {
				t.Fatal(errSet)
			}
			if errHeaders := ApplyCodexFingerprintHeaders(ctx, headers); errHeaders != nil {
				t.Fatal(errHeaders)
			}
			if errBody := ApplyCodexFingerprintBody(ctx, doc, false, false); errBody != nil {
				t.Fatal(errBody)
			}
			for _, raw := range []string{headers.Get("X-Codex-Turn-Metadata"), doc.Get("client_metadata.x-codex-turn-metadata").String()} {
				if ojson.Get(raw, "x-client-request-id").Exists() || ojson.Get(raw, "client_request_id").Exists() {
					t.Fatal("synthesized an absent embedded request correlation carrier")
				}
			}
		}
	}
}

func TestCodexFingerprintRound2EmbeddedThreadAliasUsesOriginalPriority(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"thread_id", "thread-id"} {
		for _, carrier := range []string{"header", "body"} {
			t.Run(carrier+"/"+spelling, func(t *testing.T) {
				embedded := ojson.NewDocString(`{}`)
				if errSet := embedded.Set(spelling, "thread-b"); errSet != nil {
					t.Fatal(errSet)
				}
				headers := http.Header{"Session-Id": {"session-a"}}
				doc := ojson.NewDocString(`{}`)
				if carrier == "header" {
					headers.Set("X-Codex-Turn-Metadata", embedded.String())
				} else if errSet := doc.Set("client_metadata.x-codex-turn-metadata", embedded.String()); errSet != nil {
					t.Fatal(errSet)
				}
				input, errInput := CaptureCodexFingerprintInput(headers, doc.Bytes(), "")
				wantSource := carrier + ":embedded." + spelling
				if errInput != nil || input.Thread != "thread-b" || input.ThreadSource != wantSource {
					t.Fatalf("captured=%+v error=%v, want %s", input, errInput, wantSource)
				}
				snapshot, errSnapshot := NewCodexFingerprintSnapshot(fingerprintFixtureSettings(t, config.CodexFingerprintSession), "credential", input, nil, bytes.NewReader(make([]byte, 10)))
				if errSnapshot != nil || snapshot.Thread != "baaedf2a-42e6-4d7d-af96-7722c247820a" {
					t.Fatalf("alias spelling changed identity salt: %+v error=%v", snapshot, errSnapshot)
				}
			})
		}
	}
	headers := http.Header{"X-Codex-Turn-Metadata": {`{"thread-id":"header-alias"}`}}
	doc := ojson.NewDocString(`{}`)
	if errSet := doc.Set("client_metadata.x-codex-turn-metadata", `{"thread_id":"body-canonical"}`); errSet != nil {
		t.Fatal(errSet)
	}
	input, errInput := CaptureCodexFingerprintInput(headers, doc.Bytes(), "")
	if errInput != nil || input.Thread != "header-alias" || input.ThreadSource != "header:embedded.thread-id" {
		t.Fatalf("body canonical overrode earlier header alias: %+v error=%v", input, errInput)
	}
}

func TestCodexFingerprintRound2EmbeddedDuplicateAliasesRejectOnlyEnabled(t *testing.T) {
	t.Parallel()
	for _, alias := range []string{"x-codex-installation-id", "session-id", "thread-id", "x-codex-window-id", "x-client-request-id", "client_request_id"} {
		raw := `{"` + alias + `":"first","` + alias + `":"second"}`
		headers := http.Header{"X-Codex-Turn-Metadata": {raw}}
		doc := ojson.NewDocString(`{}`)
		if errSet := doc.Set("client_metadata.x-codex-turn-metadata", raw); errSet != nil {
			t.Fatal(errSet)
		}
		for _, carrier := range []string{"header", "body"} {
			opts := cliproxyexecutor.Options{Headers: headers}
			req := cliproxyexecutor.Request{Payload: []byte(`{}`)}
			if carrier == "body" {
				opts.Headers = nil
				req.Payload = doc.Bytes()
			}
			if _, errEnabled := PrepareCodexFingerprint(t.Context(), &config.Config{}, fingerprintFixtureAuth("session"), req, opts); errEnabled == nil || !strings.Contains(errEnabled.Error(), "duplicate managed") {
				t.Fatalf("%s duplicate %s was not explicitly rejected: %v", carrier, alias, errEnabled)
			}
			if ctx, errOff := PrepareCodexFingerprint(t.Context(), &config.Config{}, fingerprintFixtureAuth("off"), req, opts); errOff != nil || CodexFingerprintFromContext(ctx) != nil {
				t.Fatalf("off interpreted %s duplicate %s: %v", carrier, alias, errOff)
			}
		}
	}
}

func TestCodexFingerprintRound2EmbeddedConflictsDoNotChangeSessionSource(t *testing.T) {
	t.Parallel()
	const embedded = `{"session_id":"session-a","session-id":"other-session","thread_id":"thread-b","thread-id":"other-thread"}`
	for _, direct := range []bool{false, true} {
		headers := http.Header{"X-Codex-Turn-Metadata": {embedded}}
		if direct {
			headers.Set("Session-Id", "session-a")
			headers.Set("Thread-Id", "thread-b")
		}
		input, errInput := CaptureCodexFingerprintInput(headers, []byte(`{}`), "")
		if errInput != nil || !input.SessionConflict || !input.ThreadConflict || input.Thread != "thread-b" {
			t.Fatalf("direct=%t conflicts not recorded: %+v error=%v", direct, input, errInput)
		}
		if direct {
			if input.Session != "session-a" || input.SessionSource != "header:session-id" || input.ThreadSource != "header:thread-id" {
				t.Fatal("embedded conflict overrode a higher-priority direct source")
			}
		} else if input.Session != "" || input.SessionSource != "" || input.ThreadSource != "header:embedded.thread_id" {
			t.Fatal("embedded session became a new identity salt or canonical thread lost priority")
		}
	}
	for raw, state := range map[string]string{`{"thread-id":"incomplete"`: "invalid-json", `[{"thread-id":"array"}]`: "non-object-json"} {
		input, errInput := CaptureCodexFingerprintInput(http.Header{"X-Codex-Turn-Metadata": {raw}}, []byte(`{}`), "")
		if errInput != nil || input.HeaderEmbeddedState != state || input.Thread != "" || input.Session != "" || input.ThreadConflict || input.SessionConflict {
			t.Fatalf("malformed carrier changed source/conflict semantics: %+v error=%v", input, errInput)
		}
	}
}

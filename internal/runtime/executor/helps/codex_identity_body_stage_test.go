package helps

import (
	"bytes"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

// Expected values come from independent SHA-256 vectors for account-A/user-A,
// not production identity helpers.
func TestCodexBodyProjectionReadsCurrentDocStage(t *testing.T) {
	const original = `{"model":"before","client_metadata":{"session_id":"stale-input","x-codex-turn-metadata":"{\"session_id\":\"stale-turn\"}"}}`
	const metadata = `{"x-codex-installation-id":null,"session_id":"current-body","thread_id":123,"x-client-request-id":"unprojected-request","conversation_id":"unprojected-conversation","x-codex-turn-metadata":"{\"session_id\":\"current-turn\",\"thread_id\":\"a\",\"turn_id\":\"keep\",\"turn_started_at_unix_ms\":9007199254740993,\"extension\":{\"value\":1e1000,\"value\":9007199254740993}}"}`
	for _, state := range []string{"fresh", "pending", "tree"} {
		for _, websocket := range []bool{false, true} {
			name := state + "/http"
			if websocket {
				name = state + "/ws"
			}
			t.Run(name, func(t *testing.T) {
				input := []byte(original)
				immutable := bytes.Clone(input)
				doc := ojson.NewDoc(input)
				if state == "fresh" {
					doc = ojson.NewDocString(`{"model":"current","client_metadata":` + metadata + `}`)
				} else {
					if state == "tree" {
						if err := doc.Set("model", "current"); err != nil {
							t.Fatal(err)
						}
					}
					if err := doc.SetRaw("client_metadata", metadata); err != nil {
						t.Fatal(err)
					}
				}
				prepare := PrepareCodexIdentity
				if websocket {
					prepare = PrepareCodexWebsocketIdentity
				}
				snapshot, err := prepare(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, input, doc)
				if err != nil || snapshot == nil {
					t.Fatalf("prepare current document: %v", err)
				}
				for key, want := range map[string]string{
					"x-codex-installation-id": "6b185ee7-0e21-4b70-b3d2-24d11d9e5137",
					"session_id":              "current-body-30ec7c124e5605ef",
					"thread_id":               "123-6005ce5debc396b1",
					"x-client-request-id":     "unprojected-request",
					"conversation_id":         "unprojected-conversation",
				} {
					if got := doc.Get("client_metadata." + key); got.Type != ojson.String || got.String() != want {
						t.Fatalf("current metadata %s=%s, want %q", key, got.Raw, want)
					}
				}
				turn := doc.Get("client_metadata.x-codex-turn-metadata").String()
				if ojson.Get(turn, "session_id").String() != "current-turn-77cdd41397deb50d" || ojson.Get(turn, "thread_id").String() != "a-2fa3998b9ba17566" {
					t.Fatalf("turn used stale or already projected source: %s", turn)
				}
				if ojson.Get(turn, "turn_id").String() != "keep" || ojson.Get(turn, "turn_started_at_unix_ms").Raw != "9007199254740993" || !strings.Contains(turn, `"extension":{"value":1e1000,"value":9007199254740993}`) {
					t.Fatalf("opaque or precise turn data changed: %s", turn)
				}
				if errFinal := CheckCodexIdentityFinal(snapshot, doc.Bytes()); errFinal != nil {
					t.Fatal(errFinal)
				}
				if !bytes.Equal(input, immutable) {
					t.Fatal("projection mutated shared original bytes")
				}
			})
		}
	}
}

func TestCodexTurnProjectionPreservesCarrierTypesByTransport(t *testing.T) {
	for _, test := range []struct {
		name, token, wantHTTPRaw string
	}{
		{"object", `{"session_id":"a","turn_id":"keep"}`, ""},
		{"boolean", `true`, `"true"`},
		{"number", `123`, `"123"`},
		{"null", `null`, `null`},
		{"invalid_string", `"not-json"`, `"not-json"`},
		{"whitespace_string", `"   "`, `"   "`},
	} {
		for _, websocket := range []bool{false, true} {
			name := test.name + "/http"
			if websocket {
				name = test.name + "/ws"
			}
			t.Run(name, func(t *testing.T) {
				raw := []byte(`{"client_metadata":{"x-codex-turn-metadata":` + test.token + `}}`)
				doc := ojson.NewDoc(raw)
				prepare := PrepareCodexIdentity
				if websocket {
					prepare = PrepareCodexWebsocketIdentity
				}
				if _, err := prepare(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, raw, doc); err != nil {
					t.Fatal(err)
				}
				got := doc.Get("client_metadata.x-codex-turn-metadata")
				if websocket {
					if got.Raw != test.token {
						t.Fatalf("WS changed a non-string or opaque carrier: %s", got.Raw)
					}
				} else if test.name == "object" {
					if got.Type != ojson.String || ojson.Get(got.String(), "session_id").String() != "a-2fa3998b9ba17566" || ojson.Get(got.String(), "turn_id").String() != "keep" {
						t.Fatalf("HTTP existing object compatibility changed: %s", got.Raw)
					}
				} else if got.Raw != test.wantHTTPRaw {
					t.Fatalf("HTTP carrier=%s, want %s", got.Raw, test.wantHTTPRaw)
				}
			})
		}
	}
}

func TestCodexTurnStageKeepsFirstSemanticMemberAndOpaqueOrder(t *testing.T) {
	const rawTurn = `{"unknown":9007199254740993,"session_\u0069d":"a","turn_id":"first","unknown":1e1000,"session_id":"later","turn_id":"later-turn","extension":{"thread_id":"opaque-first","thread_id":"opaque-last"}}`
	doc := ojson.NewDocString(`{"client_metadata":{}}`)
	if err := doc.Set("client_metadata.x-codex-turn-metadata", rawTurn); err != nil {
		t.Fatal(err)
	}
	_, err := PrepareCodexIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, []byte(`{}`), doc)
	if err != nil {
		t.Fatal(err)
	}
	turn := doc.Get("client_metadata.x-codex-turn-metadata").String()
	var sessions, turns int
	ojson.Parse(turn).ForEach(func(key, value ojson.Result) bool {
		switch key.Str {
		case "session_id":
			sessions++
			if value.String() != "a-2fa3998b9ba17566" {
				t.Fatalf("wrong first session: %s", value.Raw)
			}
		case "turn_id":
			turns++
			if value.String() != "first" {
				t.Fatalf("wrong first turn: %s", value.Raw)
			}
		}
		return true
	})
	if sessions != 1 || turns != 1 || !strings.Contains(turn, `"unknown":9007199254740993`) || !strings.Contains(turn, `"unknown":1e1000`) || !strings.Contains(turn, `"extension":{"thread_id":"opaque-first","thread_id":"opaque-last"}`) {
		t.Fatalf("semantic uniqueness or opaque lexical content changed: %s", turn)
	}
}

func TestCodexBodyProjectionLargePrefixKeepsFirstDecodedMember(t *testing.T) {
	// This isolates the projector's first-member contract. Public request
	// preparation still rejects duplicate protocol keys before projection.
	opaque := strings.Repeat("opaque-prefix ", 2048)
	raw := []byte(`{"model":"original","client_metadata":{"opaque":"` + opaque +
		`","session_\u0069d":null,"session_id":"later-session",` +
		`"thread_id":"","thread_id":"later-thread",` +
		`"x-codex-turn-metadata":"","x-codex-turn-metadata":"{\"session_id\":\"later-turn\"}",` +
		`"x-codex-window-id":"a","x-codex-window-id":"later-window",` +
		`"x-codex-installation-id":null,"extension":{"precise":9007199254740993}}}`)
	immutable := bytes.Clone(raw)
	publicDoc := ojson.NewDoc(raw)
	if _, err := PrepareCodexIdentity(t.Context(), identityTestConfig(), identityTestAuth(), false, nil, raw, publicDoc); err == nil {
		t.Fatal("public input accepted duplicate protocol fields")
	}
	if !bytes.Equal(publicDoc.Bytes(), immutable) {
		t.Fatal("public duplicate rejection modified the input")
	}
	for _, state := range []string{"fresh", "tree"} {
		for _, websocket := range []bool{false, true} {
			name := state + "/http"
			if websocket {
				name = state + "/ws"
			}
			t.Run(name, func(t *testing.T) {
				doc := ojson.NewDoc(raw)
				if state == "tree" {
					if err := doc.Set("model", "prepared"); err != nil {
						t.Fatal(err)
					}
					if err := doc.Set("client_metadata.stage", "prepared"); err != nil {
						t.Fatal(err)
					}
				}
				snapshot := &CodexIdentitySnapshot{
					values:         map[string]string{"installation": "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
					referenceScope: "account:authsub_2e559ab984021015:authsub_2e559ab984021015",
					websocket:      websocket,
				}
				if err := snapshot.projectClientMetadata(doc); err != nil {
					t.Fatal(err)
				}
				if got := doc.Get("client_metadata.session_id"); got.Raw != "null" {
					t.Fatalf("first decoded null session was replaced: %s", got.Raw)
				}
				for _, key := range []string{"thread_id", "x-codex-turn-metadata"} {
					if got := doc.Get("client_metadata." + key); got.Type != ojson.String || got.String() != "" {
						t.Fatalf("first empty %s was replaced: %s", key, got.Raw)
					}
				}
				for key, want := range map[string]string{
					"x-codex-installation-id": "6b185ee7-0e21-4b70-b3d2-24d11d9e5137",
					"x-codex-window-id":       "a-2fa3998b9ba17566",
				} {
					if got := doc.Get("client_metadata." + key).String(); got != want {
						t.Fatalf("wrong first %s projection: %q", key, got)
					}
					if got := snapshot.projectedBody[key]; got != want {
						t.Fatalf("wrong first %s diagnostic fact: %q", key, got)
					}
				}
				if len(snapshot.projectedBody) != 2 {
					t.Fatalf("later duplicate became a projected fact: %#v", snapshot.projectedBody)
				}
				if doc.Get("client_metadata.opaque").String() != opaque || doc.Get("client_metadata.extension").Raw != `{"precise":9007199254740993}` {
					t.Fatal("projection modified an opaque field or precise number")
				}
				if !bytes.Equal(raw, immutable) {
					t.Fatal("projection modified shared input bytes")
				}
			})
		}
	}
}

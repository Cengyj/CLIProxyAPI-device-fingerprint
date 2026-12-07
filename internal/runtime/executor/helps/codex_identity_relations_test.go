package helps

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

// Literal values were computed independently with Python hashlib/uuid from the
// published reference algorithm. The fixed 20261207 seed selects inputs only.
// No expected value is obtained from a production projection function.
var codexRelationSubjects = []struct{ account, user, installation string }{
	{"account-A", "user-A", "6b185ee7-0e21-4b70-b3d2-24d11d9e5137"},
	{"account-B", "user-A", "57348c0e-1b2e-4a63-9b0a-c8d7367fe80e"},
	{"account-A", "user-B", "4a66ec6a-3001-46c7-a023-5ea9d42d8b37"},
}

var codexRelationVectors = []struct {
	raw       string
	projected [3]string
}{
	{raw: "header-source", projected: [3]string{"header-source-1dba61379f224d8b", "header-source-541797d6583169bf", "header-source-5c8937158334bd77"}},
	{raw: "other-source", projected: [3]string{"other-source-33816c81c75227af", "other-source-43c59e4981182b02", "other-source-bb63171d2895dbf0"}},
	{raw: "third-source", projected: [3]string{"third-source-103727c3c5bb283f", "third-source-69d033e92e0b90ef", "third-source-0a12ea47e540a4f6"}},
	{raw: "fourth-source", projected: [3]string{"fourth-source-d33e0e92234a499d", "fourth-source-3befc93e03417250", "fourth-source-183077d86e8933fc"}},
	{raw: "fifth-source", projected: [3]string{"fifth-source-e009e7b3e9c806e5", "fifth-source-fcfe578fcfb9cbc4", "fifth-source-eb42e1f46657379b"}},
	{raw: "sixth-source", projected: [3]string{"sixth-source-b3a6ce6198dbfaed", "sixth-source-e846e99fd1055234", "sixth-source-8c7a5d5815f17722"}},
	{raw: "019b2000-1234-7abc-8def-0123456789ab", projected: [3]string{"019b2000-1234-71b7-9728-916009143667", "019b2000-1234-73ef-b9ae-25f25049a6c4", "019b2000-1234-7b88-8f4f-c854b908c97c"}},
	{raw: "019B2000-1234-7ABC-8DEF-0123456789AB", projected: [3]string{"019b2000-1234-7b7c-91a2-7b75f1c3e376", "019b2000-1234-7788-8f50-c7d10ee1e9c0", "019b2000-1234-7542-b18d-02673150ba36"}},
	{raw: "{019b2000-1234-7abc-8def-0123456789ab}", projected: [3]string{"019b2000-1234-743f-aa94-0d88de26a5bb", "019b2000-1234-7225-af45-1d0b249b2487", "019b2000-1234-7274-96b1-dc7b69022731"}},
	{raw: "urn:uuid:019b2000-1234-7abc-8def-0123456789ab", projected: [3]string{"019b2000-1234-755e-a665-3d3b21eda422", "019b2000-1234-7516-b6ee-0ced72bdda03", "019b2000-1234-772d-9755-9a9df5f68e53"}},
	{raw: "019b2000-1234-7abc-8def-0123456789ab:0007", projected: [3]string{"019b2000-1234-71b7-9728-916009143667:0007", "019b2000-1234-73ef-b9ae-25f25049a6c4:0007", "019b2000-1234-7b88-8f4f-c854b908c97c:0007"}},
	{raw: "019b200012347abc8def0123456789ab", projected: [3]string{"019b2000-1234-7dec-9253-1d79d37c20eb", "019b2000-1234-7359-8e88-8152aeb0e1bf", "019b2000-1234-733f-a13f-e2701b369b76"}},
	{raw: "会话/α/🙂", projected: [3]string{"会话/α/🙂-2d7fb2273e806110", "会话/α/🙂-1524088b619142ca", "会话/α/🙂-a77fda5d0e7d3185"}},
	{raw: "opaque:0007", projected: [3]string{"opaque:0007-c371754ef3aeb352", "opaque:0007-0a0317391c91227f", "opaque:0007-6cad818bf3cef925"}},
	{raw: "a\tb", projected: [3]string{"a\tb-093ffa3df2d2a00a", "a\tb-6e4d131622df9be3", "a\tb-4c2685b7780899e6"}},
	{raw: "a\u0000b", projected: [3]string{"codex-opaque-7d0fc7eb6b8b885c8226c0c4631c38c3bea721059f71072c56457fab998e3ffe", "codex-opaque-178c8f240c7e20bfe398a424fe6fa36fa081da1ff8108366f9c591fe8a17b5de", "codex-opaque-2e90bb8e62c34f8570a86b9bf7dbbfb6c6aeb107276782f59b8d13da1a908f50"}},
	{raw: "a\r\nb", projected: [3]string{"codex-opaque-de55225bcdaed78ee0d6373d4a46e74dd3422469da61f386a0ac9970d2a9bf24", "codex-opaque-5eb6b7fa1719db7fbf0ac99461c98f22fb4174853b5952441498cb20918a7fe5", "codex-opaque-9c5b2b300ce4f7191c59e353a42da95465edced99f893c1ee322f481b3dec8cc"}},
	{raw: "\u001cid\u001c", projected: [3]string{"codex-opaque-e9934ba1712f454039f095f16118b54307f533256034d78292246152d64ae0bc", "codex-opaque-3c49f634eadfded5d2d4947142220e8c1c36e18d775cb8bd885ebc5727f6db0f", "codex-opaque-2a5644ffe077cf960cce36dba6bd4db8d34ea974cd8e9e7b2671efe714379bf8"}},
	{raw: "\u001did\u001d", projected: [3]string{"codex-opaque-cfc94d0810c4c6b5e8b42c35f6f880cb9b2dc115084e1cde8bf55121ad393d2f", "codex-opaque-968faf3c113558470ed051d60594951fc0dd5d8e0807127d377466824210ac41", "codex-opaque-76459d5b518a5de4b382c7db60e5ac8d8622f48ddd7c93c054aeeea16f182edb"}},
	{raw: "\u001eid\u001e", projected: [3]string{"codex-opaque-f38f10fdecc660ceb569b522a05669a590945436cfae0a79e15a681f71f71d00", "codex-opaque-4e82fc795ac00d41c1fb0fc49b168f3b1507935d9a285b54e80697261b4948d0", "codex-opaque-e50224c0b4dbb83b396939162670874865a4eddd162fb4992b6ccf6fb159294b"}},
	{raw: "\u001fid\u001f", projected: [3]string{"codex-opaque-7a10bb927b66b9588b4332545c2753a02b06114cb6c7045ee32af627a3b30047", "codex-opaque-e55f05517e00df6df97a116596edf2ae3517bf1abb3d5fb9ed76e134eaa8e1b4", "codex-opaque-eb5482acc992563004c15fb53b770f43f2811c006fae2be43cba83e8c162b977"}},
	{raw: " padded 　", projected: [3]string{"padded-4e6a9e6d6dc6b548", "padded-ca3ae6de436de178", "padded-e80f14d9e2b80da7"}},
	{raw: "id", projected: [3]string{"id-fc1fbc779b88749c", "id-dfece26e399dd7ac", "id-f4c9c0e65c029d0c"}},
	{raw: "id-0000000000000000", projected: [3]string{"id-0000000000000000-e9126710649d16ff", "id-0000000000000000-2893062079479cb1", "id-0000000000000000-33932f027b5b37ec"}},
	{raw: "rel-edee433cac4e1a067e00", projected: [3]string{"rel-edee433cac4e1a067e00-3063e92f3030b0c1", "rel-edee433cac4e1a067e00-37eacb97b14890fa", "rel-edee433cac4e1a067e00-fc248cb8e7385f75"}},
	{raw: "rel-169926e232bddfda15da", projected: [3]string{"rel-169926e232bddfda15da-5e834ad592991c18", "rel-169926e232bddfda15da-b583f7a44b5318ac", "rel-169926e232bddfda15da-f92a6ece3522bd3e"}},
	{raw: "rel-66cfc9fa4946ecb214ce", projected: [3]string{"rel-66cfc9fa4946ecb214ce-72c948d0ac363845", "rel-66cfc9fa4946ecb214ce-a7000a3ce2ca9389", "rel-66cfc9fa4946ecb214ce-710aff98370849c2"}},
	{raw: "rel-3c63ee6d9b8f4ebfeb6e", projected: [3]string{"rel-3c63ee6d9b8f4ebfeb6e-95874f632fb3a381", "rel-3c63ee6d9b8f4ebfeb6e-2f6997f645f45574", "rel-3c63ee6d9b8f4ebfeb6e-a47d5e6c56dfc6cc"}},
	{raw: "rel-f0245a257e68bb4fbd13", projected: [3]string{"rel-f0245a257e68bb4fbd13-22c155179953905d", "rel-f0245a257e68bb4fbd13-7eccedb4c45b6464", "rel-f0245a257e68bb4fbd13-dc13a08440254407"}},
	{raw: "rel-29696f6b91ac0ea75154", projected: [3]string{"rel-29696f6b91ac0ea75154-a36b8a7837b1ab50", "rel-29696f6b91ac0ea75154-135cdcbcb3982c15", "rel-29696f6b91ac0ea75154-ea33f8b9ba748c08"}},
	{raw: "rel-fd4b5224424c36bbce4d", projected: [3]string{"rel-fd4b5224424c36bbce4d-4843016e0d805818", "rel-fd4b5224424c36bbce4d-31ed063c199e370d", "rel-fd4b5224424c36bbce4d-eedc76703d7bb372"}},
	{raw: "rel-c8d7c674839ddd53c55f", projected: [3]string{"rel-c8d7c674839ddd53c55f-c51865378436fdda", "rel-c8d7c674839ddd53c55f-12b8106dff6501ad", "rel-c8d7c674839ddd53c55f-7523c188ee4ad7be"}},
	{raw: "rel-e3b749d916b8caa01d41", projected: [3]string{"rel-e3b749d916b8caa01d41-91357c8f04010f81", "rel-e3b749d916b8caa01d41-d20c82c2fbe5efd4", "rel-e3b749d916b8caa01d41-1de6e2314ead6052"}},
	{raw: "rel-48a872521702b97475d7", projected: [3]string{"rel-48a872521702b97475d7-63252c69871175cc", "rel-48a872521702b97475d7-048ce14f9513395b", "rel-48a872521702b97475d7-9a1470262177e3cc"}},
	{raw: "rel-b6cd1bbf642cfc7a1e4d", projected: [3]string{"rel-b6cd1bbf642cfc7a1e4d-676161ebc92fe6d4", "rel-b6cd1bbf642cfc7a1e4d-cf57dfd324f41672", "rel-b6cd1bbf642cfc7a1e4d-247e95b9ca5d2f85"}},
	{raw: "rel-d10aa9b109b06b58fb73", projected: [3]string{"rel-d10aa9b109b06b58fb73-69790ae67c10d867", "rel-d10aa9b109b06b58fb73-d980fc1ef29dffe7", "rel-d10aa9b109b06b58fb73-e457d9e26260074a"}},
	{raw: "rel-c2c0500eb9e6e6d46ba6", projected: [3]string{"rel-c2c0500eb9e6e6d46ba6-efda43cc67121677", "rel-c2c0500eb9e6e6d46ba6-cae738fcdf17af9d", "rel-c2c0500eb9e6e6d46ba6-0647c429e06cbffa"}},
	{raw: "rel-8e335844960f31350cc1", projected: [3]string{"rel-8e335844960f31350cc1-a4d59538e89f7896", "rel-8e335844960f31350cc1-67742264497cba21", "rel-8e335844960f31350cc1-c6240b88ef577e93"}},
	{raw: "rel-431cff6c319167fcf63e", projected: [3]string{"rel-431cff6c319167fcf63e-b16fa4a1906f7cf8", "rel-431cff6c319167fcf63e-b3fed1e1f57102d4", "rel-431cff6c319167fcf63e-cfc25136dd5154b2"}},
	{raw: "rel-35e629042c62cc5d708a", projected: [3]string{"rel-35e629042c62cc5d708a-de651e3e39bda7c6", "rel-35e629042c62cc5d708a-7dae234a0510d9b1", "rel-35e629042c62cc5d708a-972b5a32df160aaf"}},
	{raw: "rel-b58d412f2ab1fef60c9d", projected: [3]string{"rel-b58d412f2ab1fef60c9d-9fa6a39f36532de2", "rel-b58d412f2ab1fef60c9d-4a7248ceb33331e3", "rel-b58d412f2ab1fef60c9d-c4af71357b1ad6a6"}},
	{raw: "rel-7f6ba466fa5737ea0d3e", projected: [3]string{"rel-7f6ba466fa5737ea0d3e-4e0604cbe5771530", "rel-7f6ba466fa5737ea0d3e-e01e3fed8f489485", "rel-7f6ba466fa5737ea0d3e-c51d951d1a1e660d"}},
	{raw: "rel-57f01a9756372121de75", projected: [3]string{"rel-57f01a9756372121de75-33bce2d7f3ef4e68", "rel-57f01a9756372121de75-9813df47cea5d40c", "rel-57f01a9756372121de75-bd1a66b6e4200e40"}},
	{raw: "rel-b4500077d0eddbe97e01", projected: [3]string{"rel-b4500077d0eddbe97e01-a293e2f78a3042f8", "rel-b4500077d0eddbe97e01-b16c5187a45d04b2", "rel-b4500077d0eddbe97e01-9cb984a2ff1a4834"}},
	{raw: "rel-685b51f68834f49fe4e1", projected: [3]string{"rel-685b51f68834f49fe4e1-1e3eb0e5c5be642d", "rel-685b51f68834f49fe4e1-2c1f35ebfd6cd244", "rel-685b51f68834f49fe4e1-bf18f78fa6137d72"}},
	{raw: "rel-ce8481980280146359b2", projected: [3]string{"rel-ce8481980280146359b2-8e436e4d8a35d648", "rel-ce8481980280146359b2-c88bdfb8db589dfc", "rel-ce8481980280146359b2-4588139fc3d357fa"}},
	{raw: "rel-786a96cab8ed97158f01", projected: [3]string{"rel-786a96cab8ed97158f01-6c17ea3f21074e27", "rel-786a96cab8ed97158f01-bd70fba9c5cf91aa", "rel-786a96cab8ed97158f01-921e1d7ef1f16df9"}},
	{raw: "rel-cac9301f8596334f2e63", projected: [3]string{"rel-cac9301f8596334f2e63-f863c97d52214436", "rel-cac9301f8596334f2e63-10c99a51e0b1f926", "rel-cac9301f8596334f2e63-dc2d03a814b93543"}},
}

func TestCodexIdentityRelationsFixedSeedCarriers(t *testing.T) {
	for subjectIndex, subject := range codexRelationSubjects {
		for index, vector := range codexRelationVectors {
			for _, websocket := range []bool{false, true} {
				for _, layout := range []string{"same_source", "different_sources", "header_priority", "escaped_root"} {
					t.Run(fmt.Sprintf("subject_%d/vector_%02d/ws_%t/%s", subjectIndex, index, websocket, layout), func(t *testing.T) {
						auth := identityTestAuth()
						auth.ID = fmt.Sprintf("credential-%d", index)
						auth.Metadata["account_id"] = subject.account
						auth.Metadata["chatgpt_user_id"] = subject.user
						auth.Metadata["access_token"] = fmt.Sprintf("synthetic-grant-%d", index)
						headers := http.Header{}
						sources := [6]int{index, index, index, index, index, index}
						if layout == "different_sources" || layout == "header_priority" {
							for i := range sources {
								sources[i] = (index + i) % len(codexRelationVectors)
							}
						}
						if layout == "header_priority" {
							headers.Set("Session-Id", codexRelationVectors[0].raw)
							headers.Set("Thread-Id", codexRelationVectors[1].raw)
							headers.Set("X-Codex-Window-Id", codexRelationVectors[2].raw)
							headers.Set("X-Codex-Installation-Id", "caller-installation")
						}
						const opaque = `{"value":9007199254740993,"large":1e1000,"session_id":"business-session","arguments":"{\"thread_id\":\"literal\"}"}`
						turn := ojson.NewDocString(`{"turn_id":"business-turn","turn_started_at_unix_ms":9007199254740993,"extension":{"session_id":"ordinary-text","same":1e1000,"same":9007199254740993}}`)
						for i, name := range []string{"session_id", "thread_id", "window_id"} {
							if err := turn.Set(name, codexRelationVectors[sources[i+3]].raw); err != nil {
								t.Fatal(err)
							}
						}
						if err := turn.Set("installation_id", "arbitrary-client-install"); err != nil {
							t.Fatal(err)
						}
						input := ojson.NewDocString(`{"model":"gpt-6.2-sol","client_metadata":{"x-codex-installation-id":null,"x-client-request-id":"business-request","conversation_id":"business-conversation","extension":` + opaque + `}}`)
						for i, name := range []string{"session_id", "thread_id", "x-codex-window-id"} {
							if err := input.Set("client_metadata."+name, codexRelationVectors[sources[i]].raw); err != nil {
								t.Fatal(err)
							}
						}
						if err := input.Set("client_metadata.x-codex-turn-metadata", turn.String()); err != nil {
							t.Fatal(err)
						}
						raw := input.Bytes()
						if layout == "escaped_root" {
							raw = []byte(strings.Replace(string(raw), `"client_metadata"`, `"client_\u006detadata"`, 1))
						}
						immutable := bytes.Clone(raw)
						originalHeaders := headers.Clone()
						doc := ojson.NewDoc(raw)
						prepare := PrepareCodexIdentity
						if websocket {
							prepare = PrepareCodexWebsocketIdentity
						}
						snapshot, err := prepare(t.Context(), identityTestConfig(), auth, false, headers, raw, doc)
						if err != nil {
							t.Fatal(err)
						}
						for i, name := range []string{"session_id", "thread_id", "x-codex-window-id"} {
							expected := codexRelationVectors[sources[i]].projected[subjectIndex]
							if layout == "header_priority" && !websocket {
								expected = codexRelationVectors[i].projected[subjectIndex]
							}
							if got := doc.Get("client_metadata." + name).String(); got != expected {
								t.Fatalf("%s: got %q, want %q", name, got, expected)
							}
						}
						mappedTurn := ojson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").String())
						for i, name := range []string{"session_id", "thread_id", "window_id"} {
							expected := codexRelationVectors[sources[i+3]].projected[subjectIndex]
							if layout == "header_priority" && !websocket {
								expected = codexRelationVectors[i].projected[subjectIndex]
							}
							if got := mappedTurn.Get(name).String(); got != expected {
								t.Fatalf("turn %s: got %q, want %q", name, got, expected)
							}
						}
						if doc.Get("client_metadata.x-codex-installation-id").String() != subject.installation || mappedTurn.Get("installation_id").String() != subject.installation {
							t.Fatal("installation changed with client, grant, or carrier")
						}
						if doc.Get("client_metadata.extension").Raw != opaque || doc.Get("client_metadata.x-client-request-id").String() != "business-request" || doc.Get("client_metadata.conversation_id").String() != "business-conversation" {
							t.Fatal("identity-named business extension was changed")
						}
						if mappedTurn.Get("turn_id").String() != "business-turn" || mappedTurn.Get("turn_started_at_unix_ms").Raw != "9007199254740993" || mappedTurn.Get("extension").Raw != `{"session_id":"ordinary-text","same":1e1000,"same":9007199254740993}` {
							t.Fatal("turn/time or opaque duplicate content was changed")
						}
						if layout == "same_source" || layout == "escaped_root" {
							for _, name := range []string{"session_id", "thread_id", "x-codex-window-id"} {
								if doc.Get("client_metadata."+name).String() != vector.projected[subjectIndex] {
									t.Fatal("same-source carriers diverged")
								}
							}
						}
						if errFinal := CheckCodexIdentityFinal(snapshot, doc.Bytes()); errFinal != nil {
							t.Fatal(errFinal)
						}
						request := (&http.Request{Header: make(http.Header)}).WithContext(WithCodexIdentity(t.Context(), snapshot))
						ApplyCodexIdentityHeaders(request, auth, headers, "", doc.Bytes())
						beforeRetry := request.Header.Clone()
						ApplyCodexIdentityHeaders(request, auth, headers, "", doc.Bytes())
						if !reflect.DeepEqual(request.Header, beforeRetry) {
							t.Fatal("retry header application derived identity twice")
						}
						if !bytes.Equal(raw, immutable) || !reflect.DeepEqual(headers, originalHeaders) {
							t.Fatal("preparation mutated caller-owned input")
						}
					})
				}
			}
		}
	}
}

func TestCodexIdentityRelationsFrameOmissionDoesNotInherit(t *testing.T) {
	headers := http.Header{"Session-Id": {"handshake-session"}, "Thread-Id": {"handshake-thread"}}
	ctx := t.Context()
	for _, raw := range []string{
		`{"client_metadata":{"session_id":"first-frame","thread_id":"first-thread","x-codex-turn-metadata":"{\"session_id\":\"first-frame\"}"}}`,
		`{"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"second\"}"}}`,
		`{"client_metadata":{"session_id":null,"thread_id":""}}`,
		`{}`,
	} {
		doc := ojson.NewDocString(raw)
		snapshot, err := PrepareCodexWebsocketIdentity(ctx, identityTestConfig(), identityTestAuth(), false, headers, []byte(raw), doc)
		if err != nil {
			t.Fatal(err)
		}
		ctx = WithCodexIdentity(ctx, snapshot)
		original := ojson.Parse(raw)
		for _, path := range []string{"client_metadata.session_id", "client_metadata.thread_id", "client_metadata.x-codex-window-id", "client_metadata.x-codex-installation-id"} {
			value := original.Get(path)
			if !value.Exists() || value.Type == ojson.Null || value.String() == "" {
				if got := doc.Get(path).Raw; got != value.Raw {
					t.Fatalf("frame inherited %s: got %s, want %s", path, got, value.Raw)
				}
			}
		}
		if original.Get("client_metadata.x-codex-turn-metadata").String() == `{"turn_id":"second"}` && doc.Get("client_metadata.x-codex-turn-metadata").String() != `{"turn_id":"second"}` {
			t.Fatal("second turn inherited prior identity")
		}
	}
}

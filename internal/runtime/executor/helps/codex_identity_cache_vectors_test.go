package helps

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexIdentityCacheIndependentChatVectors(t *testing.T) {
	// Constants were calculated by the standalone Python hashlib/UUID script
	// in revalidation-20261203 and checked against the reference implementation.
	const plainPayload = `{"messages":[{"role":"user","content":"hello"}]}`
	for _, tc := range []struct {
		name, account, user, model, caller, payload, execution, tenant string
		headers                                                        http.Header
		want                                                           string
	}{
		{name: "plain_hello", want: "2eeebb4c-afe6-48be-bdfe-ba520cb3f6a5"},
		{name: "other_caller", caller: "caller-b", want: "373a5f1f-2185-4467-aa56-290fd78ded1e"},
		{name: "missing_caller", want: "dd68b64c-82e8-4e71-b806-021d5d2ad644"},
		{name: "other_account", account: "account-B", want: "d8728761-6667-46ce-b54c-d889495d3325"},
		{name: "other_user", user: "user-B", want: "155735ca-ed50-4763-bc9b-0cfc485fb94e"},
		{name: "other_model", model: "gpt-5.2-codex", want: "ccc62746-faf2-4e6e-8b45-174e8a27c5ac"},
		// The main application has no tenant input. The reference-only tenant
		// vector must not be reachable through arbitrary request metadata.
		{name: "reference_other_tenant", tenant: "11111111-1111-1111-1111-111111111111", want: "2eeebb4c-afe6-48be-bdfe-ba520cb3f6a5"},
		{name: "explicit_cache", payload: `{"prompt_cache_key":"cache-a","messages":[{"role":"user","content":"hello"}]}`, want: "7696e8e1-9147-43ae-870f-6d8590f8d5a5"},
		{name: "metadata_session_wins_cache", payload: `{"prompt_cache_key":"cache-a","metadata":{"session_id":"session-a"},"messages":[{"role":"user","content":"hello"}]}`, want: "8e616f64-8a76-4248-820c-6013d6438c38"},
		{name: "hyphen_header", headers: http.Header{"Session-Id": {"session-a"}}, want: "0511f81a-c4e5-4eac-b8b2-f38df94efd5b"},
		{name: "underscore_header", headers: http.Header{"Session_id": {"session-a"}}, want: "01cbd84f-3ec5-4ced-a972-aacf1727718b"},
		{name: "execution", execution: "socket-a", want: "2898fef3-81c6-4b91-9bd9-e6ca6e995837"},
		{name: "chinese", payload: `{"messages":[{"role":"user","content":"你好"}]}`, want: "36dee5ae-467e-4bfa-8099-ea4b023cb30a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := identityTestAuth()
			if tc.account != "" {
				auth.Metadata["account_id"] = tc.account
			}
			if tc.user != "" {
				auth.Metadata["chatgpt_user_id"] = tc.user
			}
			caller := tc.caller
			if caller == "" && tc.name != "missing_caller" {
				caller = "caller-a"
			}
			model := tc.model
			if model == "" {
				model = "gpt-5.2"
			}
			payload := tc.payload
			if payload == "" {
				payload = plainPayload
			}
			metadata := map[string]any{}
			if tc.execution != "" {
				metadata[coreexecutor.ExecutionSessionMetadataKey] = tc.execution
			}
			if tc.tenant != "" {
				metadata["tenant_id"] = tc.tenant
			}
			metadataBefore := make(map[string]any, len(metadata))
			for key, value := range metadata {
				metadataBefore[key] = value
			}
			headersBefore := tc.headers.Clone()
			authBefore := auth.Clone()
			snapshot, errPrepare := PrepareCodexIdentity(context.Background(), identityTestConfig(), auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
			if errPrepare != nil || snapshot == nil {
				t.Fatalf("prepare snapshot: %v", errPrepare)
			}
			ctx := coreusage.WithAPIKey(context.Background(), caller)
			req := coreexecutor.Request{Model: model, Payload: []byte(payload)}
			got, errCache := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAI, req, tc.headers, metadata, false)
			if errCache != nil || got != tc.want {
				t.Fatalf("cache=%q error=%v, independent expected=%q", got, errCache, tc.want)
			}
			if tc.name == "reference_other_tenant" && got == "2ba5175b-3d6c-458a-aaf3-38098651cf68" {
				t.Fatal("untrusted metadata activated a reference-only tenant namespace")
			}
			if tc.name == "plain_hello" {
				req.Model += "(high)"
				req.Payload = []byte(`{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`)
				next, errNext := snapshot.ReferenceCacheID(ctx, sdktranslator.FormatOpenAI, req, tc.headers, metadata, false)
				if errNext != nil || next != tc.want {
					t.Fatalf("later turn/reasoning suffix changed the independent vector: %q / %v", next, errNext)
				}
			}
			if !reflect.DeepEqual(metadata, metadataBefore) || !reflect.DeepEqual(tc.headers, headersBefore) || !reflect.DeepEqual(auth, authBefore) {
				t.Fatal("wire cache derivation mutated caller metadata, source headers or auth")
			}
		})
	}
}

func TestCodexIdentityCacheSeparatesReferenceModelSeedCollision(t *testing.T) {
	auth := identityTestAuth()
	auth.Metadata["account_id"] = t.Name()
	snapshot, errPrepare := PrepareCodexIdentity(context.Background(), identityTestConfig(), auth, false, nil, []byte(`{}`), ojson.NewDocString(`{}`))
	if errPrepare != nil || snapshot == nil {
		t.Fatalf("prepare snapshot: %v", errPrepare)
	}
	t.Cleanup(func() {
		codexCacheMu.Lock()
		defer codexCacheMu.Unlock()
		for key := range codexCacheMap {
			if strings.HasPrefix(key, "identity-reference:") && strings.Contains(key, snapshot.referenceScope) {
				delete(codexCacheMap, key)
			}
		}
	})
	// Both models are in the reference Codex model list. Its real cache helper
	// merges these user IDs because model + "-" + user_id is the same string.
	requests := []coreexecutor.Request{
		{Model: "gpt-5.2", Payload: []byte(`{"metadata":{"user_id":"codex-cache-review-user"}}`)},
		{Model: "gpt-5.2-codex", Payload: []byte(`{"metadata":{"user_id":"cache-review-user"}}`)},
	}
	var ids [2]string
	for pass := 0; pass < 2; pass++ {
		for index, req := range requests {
			got, errCache := snapshot.ReferenceCacheID(context.Background(), sdktranslator.FormatClaude, req, nil, nil, false)
			if errCache != nil {
				t.Fatal(errCache)
			}
			parsed, errUUID := uuid.Parse(got)
			if errUUID != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 {
				t.Fatalf("Claude cold-cache UUID shape = %q / %v", got, errUUID)
			}
			if pass == 0 {
				ids[index] = got
			} else if got != ids[index] {
				t.Fatalf("same tuple did not retain its cache identity: request=%d got=%q want=%q", index, got, ids[index])
			}
		}
	}
	if ids[0] == ids[1] {
		t.Fatalf("distinct model/user tuples retained the reference delimiter collision: %q", ids[0])
	}
}

package helps

import (
	"context"
	"fmt"
	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"net/http"
	"testing"
	"time"
)

type executionCacheVector struct{ name, account, user, model, execution, header, token, seed, key, fixedID string }

func TestCodexIdentityExecutionCacheKnownSeeds(t *testing.T) {
	vectors := []executionCacheVector{
		{"same_seed", "account-A", "user-A", "execution-proof-model", "socket-A", "", "opaque-A", "execution:socket-A", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101521:execution-proof-model18:execution:socket-A", "019ad750-1234-7000-8000-000000000001"},
		{"rotated_token", "account-A", "user-A", "execution-proof-model", "socket-A", "", "opaque-rotated", "execution:socket-A", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101521:execution-proof-model18:execution:socket-A", "019ad750-1234-7000-8000-000000000001"},
		{"reconnected_session", "account-A", "user-A", "execution-proof-model", "socket-B", "", "opaque-A", "execution:socket-B", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101521:execution-proof-model18:execution:socket-B", "019ad750-1234-7000-8000-000000000002"},
		{"other_account", "account-B", "user-A", "execution-proof-model", "socket-A", "", "opaque-A", "execution:socket-A", "identity-reference:57:account:authsub_f2ca998274834360:authsub_f2ca99827483436021:execution-proof-model18:execution:socket-A", "019ad750-1234-7000-8000-000000000003"},
		{"other_user", "account-A", "user-B", "execution-proof-model", "socket-A", "", "opaque-A", "execution:socket-A", "identity-reference:57:account:authsub_a2464fa16e6dfffa:authsub_a2464fa16e6dfffa21:execution-proof-model18:execution:socket-A", "019ad750-1234-7000-8000-000000000004"},
		{"other_model", "account-A", "user-A", "execution-proof-other-model", "socket-A", "", "opaque-A", "execution:socket-A", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101527:execution-proof-other-model18:execution:socket-A", "019ad750-1234-7000-8000-000000000005"},
		{"header_priority", "account-A", "user-A", "execution-proof-model", "socket-A", "header-A", "opaque-A", "header:session-id:header-A", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101521:execution-proof-model26:header:session-id:header-A", "019ad750-1234-7000-8000-000000000006"},
		{"header_priority_other_execution", "account-A", "user-A", "execution-proof-model", "socket-B", "header-A", "opaque-A", "header:session-id:header-A", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101521:execution-proof-model26:header:session-id:header-A", "019ad750-1234-7000-8000-000000000006"},
		{"trimmed_execution", "account-A", "user-A", "execution-proof-model", " socket-A ", "", "opaque-A", "execution:socket-A", "identity-reference:57:account:authsub_2e559ab984021015:authsub_2e559ab98402101521:execution-proof-model18:execution:socket-A", "019ad750-1234-7000-8000-000000000001"},
	}
	cleanup := func() {
		codexCacheMu.Lock()
		defer codexCacheMu.Unlock()
		for _, v := range vectors {
			delete(codexCacheMap, v.key)
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	lookup := func(v executionCacheVector, body string) (string, error) {

		auth := identityTestAuth()
		auth.Metadata["account_id"] = v.account
		auth.Metadata["chatgpt_user_id"] = v.user
		auth.Metadata["access_token"] = v.token
		snapshot, err := PrepareCodexIdentity(context.Background(), identityTestConfig(), auth, false, nil, []byte(body), ojson.NewDocString(body))
		if err != nil || snapshot == nil {
			return "", fmt.Errorf("prepare snapshot: %v", err)
		}
		headers := http.Header{}
		if v.header != "" {
			headers.Set("Session-Id", v.header)
		}
		metadata := map[string]any{coreexecutor.ExecutionSessionMetadataKey: v.execution}
		if seed := codexReferenceCacheSeed(headers, metadata, ojson.Parse(body)); seed != v.seed {
			return "", fmt.Errorf("execution seed = %q want %q", seed, v.seed)
		}
		return snapshot.ReferenceCacheID(context.Background(), sdktranslator.FormatOpenAIResponse, coreexecutor.Request{Model: v.model, Payload: []byte(body)}, headers, metadata, true)

	}
	expiry := time.Now().Add(time.Hour)
	codexCacheMu.Lock()
	for _, v := range vectors {
		codexCacheMap[v.key] = CodexCache{ID: v.fixedID, Expire: expiry}
	}
	codexCacheMu.Unlock()
	for _, v := range vectors {
		t.Run(v.name, func(t *testing.T) {
			for _, body := range []string{"{\"input\":\"first\",\"session_id\":\"body-must-not-win\"}", "{\"input\":\"different later input\",\"session_id\":\"different-body\"}"} {
				id, err := lookup(v, body)
				if err != nil || id != v.fixedID {
					t.Fatalf("known independent cache key missed: id=%s want=%s err=%v", id, v.fixedID, err)
				}
			}
			codexCacheMu.RLock()
			after := codexCacheMap[v.key]
			codexCacheMu.RUnlock()
			if !after.Expire.Equal(expiry) {
				t.Fatal("cache hit renewed the absolute TTL")
			}
		})
	}
	cleanup()
	ids := map[string]string{}
	seen := map[string]string{}
	for _, v := range vectors {
		before := time.Now()
		id, err := lookup(v, "{\"input\":\"cold-cache\"}")
		after := time.Now()
		if err != nil {
			t.Fatal(err)
		}
		parsed, errParse := uuid.Parse(id)
		if errParse != nil || parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 {
			t.Fatalf("cold cache UUIDv7 = %s %v", id, errParse)
		}
		codexCacheMu.RLock()
		entry, found := codexCacheMap[v.key]
		codexCacheMu.RUnlock()
		if !found || entry.ID != id {
			t.Fatal("cold mint was stored under the wrong independent key")
		}
		if original, ok := ids[v.key]; ok {
			if original != id {
				t.Fatal("equivalent execution tuple did not reuse cache")
			}
		} else {
			if other, ok := seen[id]; ok && other != v.key {
				t.Fatal("different account/model/execution tuple shared cache")
			}
			if entry.Expire.Before(before.Add(time.Hour)) || entry.Expire.After(after.Add(time.Hour)) {
				t.Fatal("new entry TTL differs from one hour")
			}
		}
		ids[v.key] = id
		seen[id] = v.key
	}
	first := vectors[0]
	codexCacheMu.Lock()
	old := codexCacheMap[first.key]
	old.Expire = time.Unix(1, 0)
	codexCacheMap[first.key] = old
	codexCacheMu.Unlock()
	replacement, err := lookup(first, "{\"input\":\"after-expiry\"}")
	if err != nil || replacement == ids[first.key] {
		t.Fatalf("expired execution tuple did not remint: %s %v", replacement, err)
	}
}

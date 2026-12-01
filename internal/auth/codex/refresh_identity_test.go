package codex

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
)

func refreshIdentityTestMetadata(member string) map[string]any {
	raw := fmt.Sprintf(`{"iss":"issuer","sub":%q,"https://api.openai.com/auth":{"chatgpt_account_id":"workspace","chatgpt_user_id":%q}}`, member, member)
	return map[string]any{"id_token": "e30." + base64.RawURLEncoding.EncodeToString([]byte(raw)) + ".x", "account_id": "workspace", "chatgpt_user_id": member}
}

func TestRefreshReceiptBindsOriginalIdentity(t *testing.T) {
	for _, kind := range []string{"outer", "siwc"} {
		t.Run(kind, func(t *testing.T) {
			journal := &memoryRefreshJournal{}
			client := ClientID
			if kind == "siwc" {
				client = "dynamic-client"
			}
			first := refreshIdentityTestMetadata("before")
			next := refreshIdentityTestMetadata("after")
			a := WithRefreshIdentity(t.Context(), first)
			calls := 0
			run := func() (map[string]any, error) {
				calls++
				return map[string]any{"access_token": "rotated", "refresh_token": "next", "id_token": next["id_token"], "account_id": "workspace", "expired": "2099-01-01T00:00:00Z"}, nil
			}
			decode := func(v ojson.Result) (map[string]any, error) { return DecodeFileMetadata([]byte(v.Raw)) }
			if _, err := journalRefresh(a, journal, client, "original", run, decode); err != nil {
				t.Fatal(err)
			}
			// A real refresh may change identity; replay still belongs to the
			// request that started it, not to its returned identity.
			if _, err := journalRefresh(a, journal, client, "original", run, decode); err != nil {
				t.Fatal(err)
			}
			for _, member := range []string{"after", "unrelated"} {
				_, err := journalRefresh(WithRefreshIdentity(t.Context(), refreshIdentityTestMetadata(member)), journal, client, "original", run, decode)
				if err == nil || !strings.Contains(err.Error(), "receipt-identity-mismatch") {
					t.Fatalf("foreign receipt accepted: %v", err)
				}
			}
			if calls != 1 {
				t.Fatalf("consumed grant resent: calls=%d", calls)
			}
			raw, _ := journal.RefreshRead(t.Context(), refreshGrantKey(client, "original"))
			if strings.Contains(string(raw), `"request_identity":{"chatgpt_user_id":"before"`) {
				t.Fatal("receipt leaked unhashed source identity")
			}
			if refreshIdentityFlightKey(a) == refreshIdentityFlightKey(WithRefreshIdentity(t.Context(), next)) {
				t.Fatal("foreign callers share in-flight result")
			}
			// A new receipt in the chain binds its own returned predecessor.
			_, err := journalRefresh(WithRefreshIdentity(t.Context(), next), journal, client, "next", func() (map[string]any, error) {
				return map[string]any{"access_token": "final", "refresh_token": "final-grant", "id_token": next["id_token"], "expired": "2099-01-01T00:00:00Z"}, nil
			}, decode)
			if err != nil {
				t.Fatal(err)
			}
			got, err := journalRefresh(a, journal, client, "original", run, decode)
			if err != nil || got["access_token"] != "final" {
				t.Fatalf("valid receipt chain rejected: %v", err)
			}
		})
	}
}

func TestRefreshIdentityKeepsLegacyAndSparseRecovery(t *testing.T) {
	known := WithRefreshIdentity(context.Background(), refreshIdentityTestMetadata("member"))
	for _, recorded := range []map[string]string{nil, {}, refreshIdentity(map[string]any{"account_id": "workspace"})} {
		if !refreshIdentityCompatible(refreshIdentityFromContext(known), recorded) {
			t.Fatal("legacy/sparse compatible recovery rejected")
		}
	}
	conflict := refreshIdentity(map[string]any{"account_id": "another"})
	if refreshIdentityCompatible(refreshIdentityFromContext(known), conflict) {
		t.Fatal("known account conflict accepted")
	}
}

func TestRefreshIdentitySparseChainAndExplicitClear(t *testing.T) {
	before := refreshIdentity(refreshIdentityTestMetadata("member"))
	sparse := advanceRefreshIdentity(before, map[string]any{"access_token": "opaque", "refresh_token": "next"})
	if !refreshIdentityCompatible(before, sparse) || refreshIdentityCompatible(sparse, refreshIdentity(refreshIdentityTestMetadata("foreign"))) {
		t.Fatal("sparse receipt lost predecessor subject")
	}
	changed := advanceRefreshIdentity(before, refreshIdentityTestMetadata("new-member"))
	if !refreshIdentityCompatible(changed, refreshIdentity(refreshIdentityTestMetadata("new-member"))) {
		t.Fatal("real returned subject change not adopted")
	}
	for _, field := range []string{"chatgpt_user_id", "account_id", "id_token"} {
		metadata := refreshIdentityTestMetadata("member")
		metadata[field] = ""
		if refreshIdentityCompatible(refreshIdentity(metadata), before) {
			t.Fatalf("explicit %s clear recovered old identity", field)
		}
		delete(metadata, field)
		if !refreshIdentityCompatible(refreshIdentity(metadata), before) {
			t.Fatalf("missing %s broke sparse recovery", field)
		}
	}
}

func TestRefreshReceiptSparseChainRejectsForeignSuccessor(t *testing.T) {
	journal := &memoryRefreshJournal{}
	ctx := WithRefreshIdentity(t.Context(), refreshIdentityTestMetadata("member"))
	decode := func(v ojson.Result) (map[string]any, error) { return DecodeFileMetadata([]byte(v.Raw)) }
	_, err := journalRefresh(ctx, journal, ClientID, "first", func() (map[string]any, error) {
		return map[string]any{"access_token": "opaque", "refresh_token": "second", "expired": "2099-01-01T00:00:00Z"}, nil
	}, decode)
	if err != nil {
		t.Fatal(err)
	}
	foreign := WithRefreshIdentity(t.Context(), refreshIdentityTestMetadata("foreign"))
	_, err = journalRefresh(foreign, journal, ClientID, "second", func() (map[string]any, error) {
		return map[string]any{"access_token": "foreign", "refresh_token": "third", "expired": "2099-01-01T00:00:00Z"}, nil
	}, decode)
	if err != nil {
		t.Fatal(err)
	}
	_, err = journalRefresh(ctx, journal, ClientID, "first", func() (map[string]any, error) { t.Fatal("consumed grant resent"); return nil, nil }, decode)
	if err == nil || !strings.Contains(err.Error(), "receipt-identity-mismatch") {
		t.Fatalf("sparse predecessor lost identity: %v", err)
	}
}

func TestRefreshReceiptTypedTokenChains(t *testing.T) {
	for _, siwc := range []bool{false, true} {
		t.Run(fmt.Sprintf("siwc=%t", siwc), func(t *testing.T) {
			journal := &memoryRefreshJournal{}
			before := WithRefreshIdentity(t.Context(), refreshIdentityTestMetadata("member"))
			if siwc {
				first := &CodexSIWCTokenData{AccessToken: "opaque", RefreshToken: "second", ClientID: "client", Expire: "2099-01-01T00:00:00Z"}
				_, err := journalRefresh(before, journal, "client", "first", func() (*CodexSIWCTokenData, error) { return first, nil }, decodeSIWCRefreshReceipt)
				if err != nil {
					t.Fatal(err)
				}
				after := refreshIdentityTestMetadata("member")
				after["access_token"] = "opaque"
				_, err = journalRefresh(WithRefreshIdentity(t.Context(), after), journal, "client", "second", func() (*CodexSIWCTokenData, error) {
					return &CodexSIWCTokenData{AccessToken: "final", RefreshToken: "third", ClientID: "client", Expire: "2099-01-01T00:00:00Z"}, nil
				}, decodeSIWCRefreshReceipt)
				if err != nil {
					t.Fatal(err)
				}
				got, err := journalRefresh(before, journal, "client", "first", func() (*CodexSIWCTokenData, error) { t.Fatal("grant resent"); return nil, nil }, decodeSIWCRefreshReceipt)
				if err != nil || got.AccessToken != "final" {
					t.Fatalf("typed SIWC chain: %v", err)
				}
			} else {
				first := &CodexTokenData{AccessToken: "opaque", RefreshToken: "second", Expire: "2099-01-01T00:00:00Z"}
				_, err := journalRefresh(before, journal, ClientID, "first", func() (*CodexTokenData, error) { return first, nil }, decodeRefreshReceipt)
				if err != nil {
					t.Fatal(err)
				}
				// Outer adoption writes empty id/account fields and removes the old
				// member hint when the response supplies no identity claims.
				after := map[string]any{"access_token": "opaque", "id_token": "", "account_id": ""}
				_, err = journalRefresh(WithRefreshIdentity(t.Context(), after), journal, ClientID, "second", func() (*CodexTokenData, error) {
					return &CodexTokenData{AccessToken: "final", RefreshToken: "third", Expire: "2099-01-01T00:00:00Z"}, nil
				}, decodeRefreshReceipt)
				if err != nil {
					t.Fatal(err)
				}
				got, err := journalRefresh(before, journal, ClientID, "first", func() (*CodexTokenData, error) { t.Fatal("grant resent"); return nil, nil }, decodeRefreshReceipt)
				if err != nil || got.AccessToken != "final" {
					t.Fatalf("typed OAuth chain: %v", err)
				}
			}
		})
	}
}

func TestRefreshIdentityInvalidTypeCannotAliasLiteral(t *testing.T) {
	for _, key := range []string{"account_id", "chatgpt_user_id"} {
		invalid := refreshIdentity(map[string]any{key: true})
		for _, literal := range []string{"<invalid>", "invalid-type", ""} {
			if refreshIdentityCompatible(invalid, refreshIdentity(map[string]any{key: literal})) {
				t.Fatalf("%s invalid type aliases literal %q", key, literal)
			}
		}
	}
}

func TestRefreshIdentityCannotShareForeignInFlightResult(t *testing.T) {
	for _, siwc := range []bool{false, true} {
		t.Run(fmt.Sprintf("siwc=%t", siwc), func(t *testing.T) {
			journal := &memoryRefreshJournal{}
			started, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			svc := &CodexAuth{httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if calls.Add(1) != 1 {
					t.Error("consumed grant sent twice")
				} else {
					close(started)
				}
				<-release
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`{"access_token":"new-access","refresh_token":"new-grant","expires_in":3600}`))}, nil
			})}}
			ctxA := WithRefreshIdentity(WithRefreshJournal(t.Context(), journal), refreshIdentityTestMetadata("member-A"))
			ctxB := WithRefreshIdentity(WithRefreshJournal(t.Context(), journal), refreshIdentityTestMetadata("member-B"))
			grant := "inflight-" + t.Name()
			run := func(ctx context.Context) error {
				if siwc {
					_, err := svc.RefreshSIWCTokens(ctx, grant, "test-client", "")
					return err
				}
				_, err := svc.RefreshTokens(ctx, grant)
				return err
			}
			doneA, doneB := make(chan error, 1), make(chan error, 1)
			go func() { doneA <- run(ctxA) }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("refresh did not reach transport")
			}
			go func() { doneB <- run(ctxB) }()
			var foreignErr error
			select {
			case foreignErr = <-doneB:
				if !IsRefreshOutcomeUnknown(foreignErr) {
					close(release)
					<-doneA
					t.Fatalf("foreign pending result: %v", foreignErr)
				}
			case <-time.After(3 * time.Second):
				close(release)
				<-doneA
				<-doneB
				t.Fatal("foreign identity joined old in-flight result")
			}
			close(release)
			if err := <-doneA; err != nil {
				t.Fatal(err)
			}
			if err := run(ctxB); !IsRefreshOutcomeUnknown(err) || !strings.Contains(err.Error(), "receipt-identity-mismatch") {
				t.Fatalf("foreign completed receipt: %v", err)
			}
			if err := run(ctxA); err != nil {
				t.Fatalf("original receipt recovery: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("network calls=%d", calls.Load())
			}
		})
	}
}

func TestRefreshSIWCIdentityAccessAlias(t *testing.T) {
	metadata := func(member string) map[string]any {
		return map[string]any{"access": refreshIdentityTestMetadata(member)["id_token"], "refresh_token": "grant", "client_id": "issued"}
	}
	first, other := metadata("first"), metadata("other")
	journal := &memoryRefreshJournal{}
	decode := func(v ojson.Result) (map[string]any, error) { return DecodeFileMetadata([]byte(v.Raw)) }
	run := func() (map[string]any, error) {
		return map[string]any{"access_token": "rotated", "refresh_token": "next", "expired": "2099-01-01T00:00:00Z"}, nil
	}
	ctx := WithSIWCRefreshIdentity(t.Context(), first)
	if _, err := journalRefresh(ctx, journal, "issued", "grant", run, decode); err != nil {
		t.Fatal(err)
	}
	_, err := journalRefresh(WithSIWCRefreshIdentity(t.Context(), other), journal, "issued", "grant", func() (map[string]any, error) { t.Fatal("consumed grant resent"); return nil, nil }, decode)
	if err == nil || !strings.Contains(err.Error(), "receipt-identity-mismatch") {
		t.Fatalf("foreign alias receipt recovered: %v", err)
	}
	if _, changed := first["access_token"]; changed {
		t.Fatal("binding mutated caller metadata")
	}
	canonical := map[string]any{"access_token": first["access"]}
	if !reflect.DeepEqual(refreshIdentityFromContext(ctx), refreshIdentityFromContext(WithSIWCRefreshIdentity(t.Context(), canonical))) {
		t.Fatal("alias and canonical differ")
	}
	for _, fallback := range []any{"", "  ", true, nil} {
		mixed := metadata("first")
		mixed["access_token"] = fallback
		if !reflect.DeepEqual(refreshIdentityFromContext(ctx), refreshIdentityFromContext(WithSIWCRefreshIdentity(t.Context(), mixed))) {
			t.Fatalf("alias fallback differs for %T", fallback)
		}
	}
	canonical["access"] = other["access"]
	if !reflect.DeepEqual(refreshIdentityFromContext(ctx), refreshIdentityFromContext(WithSIWCRefreshIdentity(t.Context(), canonical))) {
		t.Fatal("unselected alias affected binding")
	}
	if len(refreshIdentityFromContext(WithRefreshIdentity(t.Context(), first))) != 0 {
		t.Fatal("outer identity consumed SIWC alias")
	}
}

func TestRefreshReceiptRejectsMalformedIdentityBinding(t *testing.T) {
	digest := refreshIdentity(refreshIdentityTestMetadata("member"))["subject"]
	value := `"value":{"access_token":"rotated","refresh_token":"grant","expired":"2099-01-01T00:00:00Z"}`
	for name, binding := range map[string]string{
		"null": `null`, "array": `[]`, "boolean": `true`, "string": `"invalid"`, "empty": `{}`,
		"null-dimension": `{"subject":null}`, "boolean-dimension": `{"subject":true}`, "array-dimension": `{"subject":[]}`,
		"empty-dimension": `{"subject":""}`, "short-digest": `{"subject":"1234"}`,
		"non-hex-digest":              fmt.Sprintf(`{"subject":%q}`, strings.Repeat("z", 64)),
		"duplicate-dimension":         fmt.Sprintf(`{"subject":%q,"subject":%q}`, digest, digest),
		"escaped-duplicate-dimension": fmt.Sprintf(`{"subject":%q,"sub\u006aect":%q}`, digest, digest),
		"unknown-dimension":           fmt.Sprintf(`{"subjet":%q}`, digest),
	} {
		t.Run(name, func(t *testing.T) {
			assertMalformedReceiptBinding(t, `{"request_identity":`+binding+`,`+value+`}`)
		})
	}
	for _, name := range []string{`request_identity`, `request_\u0069dentity`} {
		t.Run("duplicate-root-"+name, func(t *testing.T) {
			binding := fmt.Sprintf(`{"subject":%q}`, digest)
			assertMalformedReceiptBinding(t, `{"request_identity":`+binding+`,"`+name+`":`+binding+`,`+value+`}`)
		})
	}
}

func assertMalformedReceiptBinding(t *testing.T, receipt string) {
	t.Helper()
	journal := &memoryRefreshJournal{receipts: map[string][]byte{refreshGrantKey(ClientID, "grant"): []byte(receipt)}}
	_, err := journalRefresh(WithRefreshIdentity(t.Context(), refreshIdentityTestMetadata("member")), journal, ClientID, "grant", func() (*CodexTokenData, error) { t.Fatal("consumed grant resent"); return nil, nil }, decodeRefreshReceipt)
	var outcome *RefreshOutcomeUnknownError
	if !errors.As(err, &outcome) || outcome.Stage != "receipt-identity-invalid" {
		t.Fatalf("malformed binding accepted or misclassified: %v", err)
	}
	if string(journal.receipts[refreshGrantKey(ClientID, "grant")]) != receipt {
		t.Fatal("malformed receipt removed or overwritten")
	}
}

func TestRefreshReceiptIdentityEnvelopeCompatibility(t *testing.T) {
	digest := refreshIdentity(refreshIdentityTestMetadata("member"))["subject"]
	for _, tc := range []struct{ name, receipt, want string }{
		{"legacy-success", `{"value":{"access_token":"rotated","expired":"2099-01-01T00:00:00Z"}}`, ""},
		{"legacy-pending", PendingRefreshReceipt, "pending"},
		{"legacy-rejected", `{"rejected":"invalid_grant"}`, "invalid_grant"},
		{"bound-pending", fmt.Sprintf(`{"request_identity":{"subject":%q},"stage":"pending"}`, digest), "pending"},
		{"bound-rejected", fmt.Sprintf(`{"request_identity":{"subject":%q},"rejected":"invalid_grant"}`, digest), "invalid_grant"},
		{"bound-sparse", fmt.Sprintf(`{"request_identity":{"subject":%q},"value":{"access_token":"rotated","expired":"2099-01-01T00:00:00Z"}}`, digest), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal := &memoryRefreshJournal{receipts: map[string][]byte{refreshGrantKey(ClientID, "grant"): []byte(tc.receipt)}}
			_, err := journalRefresh(WithRefreshIdentity(context.Background(), refreshIdentityTestMetadata("member")), journal, ClientID, "grant", func() (*CodexTokenData, error) { t.Fatal("consumed grant resent"); return nil, nil }, decodeRefreshReceipt)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("receipt envelope contract: %v", err)
			}
		})
	}
}

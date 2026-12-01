package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
)

type flightTestJournal struct {
	RefreshJournal
	claim        chan struct{}
	read         chan struct{}
	release      chan struct{}
	once         sync.Once
	writeErr     bool
	writeEntered chan struct{}
	writeRelease chan struct{}
}

func (j *flightTestJournal) RefreshClaim(ctx context.Context, key string) (bool, error) {
	v, err := j.RefreshJournal.RefreshClaim(ctx, key)
	if j.claim != nil {
		j.once.Do(func() { close(j.claim) })
	}
	return v, err
}
func (j *flightTestJournal) RefreshRead(ctx context.Context, key string) ([]byte, error) {
	if j.read != nil {
		j.once.Do(func() { close(j.read); <-j.release })
	}
	return j.RefreshJournal.RefreshRead(ctx, key)
}
func (j *flightTestJournal) RefreshComplete(ctx context.Context, key string, raw []byte) error {
	if j.writeEntered != nil {
		close(j.writeEntered)
		<-j.writeRelease
	}
	if j.writeErr {
		return errors.New("controlled store failure")
	}
	return j.RefreshJournal.RefreshComplete(ctx, key, raw)
}

func TestRefreshGrantFlightWaitsForFollowerStore(t *testing.T) {
	a := &memoryRefreshJournal{}
	bBase := &memoryRefreshJournal{}
	b := &flightTestJournal{RefreshJournal: bBase, claim: make(chan struct{}), writeEntered: make(chan struct{}), writeRelease: make(chan struct{})}
	c := &flightTestJournal{RefreshJournal: bBase, claim: make(chan struct{})}
	ctx := flightTestIdentity(t.Context(), "member")
	entered, release := make(chan struct{}), make(chan struct{})
	doneA, doneB, doneC := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	grant := t.Name()
	go func() {
		_, err := journalRefresh(ctx, a, "client", grant, func() (map[string]any, error) { close(entered); <-release; return flightTestValue(), nil }, flightTestDecode)
		doneA <- err
	}()
	<-entered
	runFollower := func(j RefreshJournal, done chan<- error) {
		_, err := journalRefresh(ctx, j, "client", grant, func() (map[string]any, error) { t.Error("follower sent grant"); return nil, nil }, flightTestDecode)
		done <- err
	}
	go runFollower(b, doneB)
	<-b.claim
	go runFollower(c, doneC)
	<-c.claim
	close(release)
	<-b.writeEntered
	if err := <-doneA; err != nil {
		t.Fatal(err)
	}
	// A reader of the leader's already completed journal must not wait for
	// the slow independent follower's store.
	leaderReader := make(chan error, 1)
	go runFollower(a, leaderReader)
	select {
	case err := <-leaderReader:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("completed local receipt blocked on unrelated store")
	}
	select {
	case err := <-doneC:
		t.Fatalf("reader overtook unfinished follower write: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(b.writeRelease)
	for _, done := range []chan error{doneB, doneC} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefreshGrantFlightRetainsExpiredFollowerForSuccessfulSave(t *testing.T) {
	a := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{}, writeEntered: make(chan struct{}), writeRelease: make(chan struct{})}
	b := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{}, claim: make(chan struct{})}
	ctx := flightTestIdentity(t.Context(), "member")
	entered, release := make(chan struct{}), make(chan struct{})
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := journalRefresh(ctx, a, "client", t.Name(), func() (map[string]any, error) { close(entered); <-release; return flightTestValue(), nil }, flightTestDecode)
		doneA <- err
	}()
	<-entered
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	go func() {
		_, err := journalRefresh(short, b, "client", t.Name(), func() (map[string]any, error) { t.Error("follower sent grant"); return nil, nil }, flightTestDecode)
		doneB <- err
	}()
	<-b.claim
	close(release)
	<-a.writeEntered
	<-short.Done()
	close(a.writeRelease)
	for _, done := range []chan error{doneA, doneB} {
		if err := <-done; err != nil {
			t.Fatalf("successful receipt lost on elapsed exchange deadline: %v", err)
		}
	}
	raw, _ := b.RefreshRead(ctx, refreshGrantKey("client", t.Name()))
	if !strings.Contains(string(raw), "secret-result") {
		t.Fatal("follower success not persisted")
	}
}

func TestRefreshGrantFlightProductionCancellationPreservesBothStores(t *testing.T) {
	a := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{}, writeEntered: make(chan struct{}), writeRelease: make(chan struct{})}
	b := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{}, claim: make(chan struct{})}
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	svc := &CodexAuth{httpClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		close(entered)
		<-release
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(`{"access_token":"saved-secret","refresh_token":"next","expires_in":3600}`))}, nil
	})}}
	ctx, cancel := context.WithCancel(flightTestIdentity(t.Context(), "member"))
	defer cancel()
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	go func() { _, err := svc.RefreshTokens(WithRefreshJournal(ctx, a), t.Name()); doneA <- err }()
	<-entered
	go func() { _, err := svc.RefreshTokens(WithRefreshJournal(ctx, b), t.Name()); doneB <- err }()
	<-b.claim
	cancel()
	close(release)
	<-a.writeEntered
	refreshGrantFlights.Lock()
	f := refreshGrantFlights.active[refreshGrantFlightKey(ClientID, t.Name())]
	refreshGrantFlights.Unlock()
	f.phaseMu.Lock()
	deadline := f.deadline
	f.phaseMu.Unlock()
	if time.Until(deadline) <= 0 || time.Until(deadline) > codexRefreshTimeout {
		t.Fatal("receipt phase has invalid independent save budget")
	}
	close(a.writeRelease)
	for _, done := range []chan error{doneA, doneB} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range []RefreshJournal{a, b} {
		raw, _ := j.RefreshRead(t.Context(), refreshGrantKey(ClientID, t.Name()))
		if !strings.Contains(string(raw), "saved-secret") {
			t.Fatal("cancelled successful participant lost receipt")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("cancelled grant resent")
	}
}

func flightTestIdentity(ctx context.Context, member string) context.Context {
	return WithRefreshIdentity(ctx, map[string]any{"chatgpt_user_id": member})
}
func flightTestDecode(v ojson.Result) (map[string]any, error) {
	return DecodeFileMetadata([]byte(v.Raw))
}
func flightTestValue() map[string]any {
	return map[string]any{"access_token": "secret-result", "refresh_token": "next", "expired": "2099-01-01T00:00:00Z"}
}

func TestRefreshGrantFlightPersistsEveryParticipant(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		shared, foreign, cancel, writeErr bool
	}{
		{"separate", false, false, false, false}, {"same", true, false, false, false}, {"foreign", false, true, false, false}, {"foreign-same", true, true, false, false}, {"cancel", false, false, true, false}, {"store-failure", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &memoryRefreshJournal{}
			var bBase RefreshJournal = &memoryRefreshJournal{}
			if tc.shared {
				bBase = a
			}
			b := &flightTestJournal{RefreshJournal: bBase, claim: make(chan struct{}), writeErr: tc.writeErr}
			ctx := flightTestIdentity(t.Context(), "member")
			bCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if tc.foreign {
				bCtx = flightTestIdentity(bCtx, "foreign")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			run := func() (map[string]any, error) { calls.Add(1); close(entered); <-release; return flightTestValue(), nil }
			grant := t.Name()
			key := refreshGrantKey("client", grant)
			doneA, doneB := make(chan error, 1), make(chan error, 1)
			go func() { _, err := journalRefresh(ctx, a, "client", grant, run, flightTestDecode); doneA <- err }()
			<-entered
			go func() {
				_, err := journalRefresh(context.WithoutCancel(bCtx), b, "client", grant, func() (map[string]any, error) { calls.Add(1); return flightTestValue(), nil }, flightTestDecode)
				doneB <- err
			}()
			<-b.claim
			if tc.cancel {
				cancel()
			}
			close(release)
			if err := <-doneA; err != nil {
				t.Fatal(err)
			}
			errB := <-doneB
			if tc.foreign || tc.writeErr {
				if !IsRefreshOutcomeUnknown(errB) {
					t.Fatalf("unsafe follower result: %v", errB)
				}
			} else if errB != nil {
				t.Fatal(errB)
			}
			raw, err := bBase.RefreshRead(t.Context(), key)
			if err != nil || len(raw) == 0 {
				t.Fatalf("follower lost consumption: %v", err)
			}
			if tc.foreign && !tc.shared && strings.Contains(string(raw), "secret-result") {
				t.Fatal("foreign journal received secret")
			}
			_, retryErr := journalRefresh(context.WithoutCancel(bCtx), bBase, "client", grant, func() (map[string]any, error) { calls.Add(1); return flightTestValue(), nil }, flightTestDecode)
			if (tc.foreign || tc.writeErr) && !IsRefreshOutcomeUnknown(retryErr) {
				t.Fatalf("failed outcome revived: %v", retryErr)
			}
			if calls.Load() != 1 {
				t.Fatalf("grant resent: %d", calls.Load())
			}
			refreshGrantFlights.Lock()
			_, retained := refreshGrantFlights.active[refreshGrantFlightKey("client", grant)]
			refreshGrantFlights.Unlock()
			if retained {
				t.Fatal("finished flight retained")
			}
		})
	}
}

func TestRefreshGrantFlightFailureOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		want     string
		released bool
	}{
		{"pre-send", &RefreshPreSendError{Stage: "connect"}, "connect", true},
		{"rejected", errors.New("invalid_grant"), "invalid_grant", false},
		{"unknown", &RefreshOutcomeUnknownError{Stage: "transport"}, "transport", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &memoryRefreshJournal{}
			b := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{}, claim: make(chan struct{})}
			ctx := flightTestIdentity(t.Context(), "member")
			entered, release := make(chan struct{}), make(chan struct{})
			doneA, doneB := make(chan error, 1), make(chan error, 1)
			go func() {
				_, err := journalRefresh(ctx, a, "client", t.Name(), func() (map[string]any, error) { close(entered); <-release; return nil, tc.err }, flightTestDecode)
				doneA <- err
			}()
			<-entered
			go func() {
				_, err := journalRefresh(ctx, b, "client", t.Name(), func() (map[string]any, error) { t.Error("follower executed grant"); return nil, nil }, flightTestDecode)
				doneB <- err
			}()
			<-b.claim
			close(release)
			<-doneA
			if err := <-doneB; err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("lost failure contract: %v", err)
			}
			raw, _ := b.RefreshRead(t.Context(), refreshGrantKey("client", t.Name()))
			if (len(raw) == 0) != tc.released {
				t.Fatalf("claim release=%t raw=%s", tc.released, raw)
			}
		})
	}
}

func TestRefreshGrantFlightCopiesExactChain(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%t", conflict), func(t *testing.T) {
			root, next := refreshGrantKey("client", t.Name()), refreshGrantKey("client", "second")
			first := []byte(`{"value":{"access_token":"first","refresh_token":"second","expired":"2000-01-01T00:00:00Z"}}`)
			last := []byte(`{"value":{"access_token":"last","refresh_token":"third","expired":"2099-01-01T00:00:00Z"}}`)
			a := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{receipts: map[string][]byte{root: first, next: last}}, read: make(chan struct{}), release: make(chan struct{})}
			bBase := &memoryRefreshJournal{}
			if conflict {
				bBase.receipts = map[string][]byte{next: []byte(PendingRefreshReceipt)}
			}
			b := &flightTestJournal{RefreshJournal: bBase, claim: make(chan struct{})}
			ctx := flightTestIdentity(t.Context(), "member")
			doneA, doneB := make(chan error, 1), make(chan error, 1)
			run := func() (map[string]any, error) { t.Error("consumed chain executed"); return nil, nil }
			go func() { _, err := journalRefresh(ctx, a, "client", t.Name(), run, flightTestDecode); doneA <- err }()
			<-a.read
			go func() { _, err := journalRefresh(ctx, b, "client", t.Name(), run, flightTestDecode); doneB <- err }()
			<-b.claim
			close(a.release)
			if err := <-doneA; err != nil {
				t.Fatal(err)
			}
			errB := <-doneB
			if conflict {
				if errB == nil || !strings.Contains(errB.Error(), "flight-receipt-conflict") {
					t.Fatalf("conflict accepted: %v", errB)
				}
				for _, key := range []string{root, next} {
					raw, _ := bBase.RefreshRead(ctx, key)
					if string(raw) != PendingRefreshReceipt {
						t.Fatal("conflicting node overwritten or root published")
					}
				}
			} else {
				if errB != nil {
					t.Fatal(errB)
				}
				for key, want := range map[string][]byte{root: first, next: last} {
					got, _ := bBase.RefreshRead(ctx, key)
					if string(got) != string(want) {
						t.Fatal("receipt chain re-encoded")
					}
				}
			}
		})
	}
}

func TestRefreshGrantFlightSeparatesPartitions(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%t", same), func(t *testing.T) {
			a := &memoryRefreshJournal{}
			var target RefreshJournal = &memoryRefreshJournal{}
			if same {
				target = a
			}
			b := &flightTestJournal{RefreshJournal: target, claim: make(chan struct{})}
			entered, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			svc := &CodexAuth{httpClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				close(entered)
				<-release
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(`{"access_token":"partition-secret","refresh_token":"next","expires_in":3600}`))}, nil
			})}}
			grant := t.Name()
			ctx := flightTestIdentity(t.Context(), "member")
			doneA, doneB := make(chan error, 1), make(chan error, 1)
			go func() { _, err := svc.RefreshTokens(WithRefreshJournal(ctx, a), grant); doneA <- err }()
			<-entered
			go func() { _, err := svc.RefreshSIWCTokens(WithRefreshJournal(ctx, b), grant, ClientID, ""); doneB <- err }()
			<-b.claim
			close(release)
			if err := <-doneA; err != nil {
				t.Fatal(err)
			}
			if err := <-doneB; !IsRefreshOutcomeUnknown(err) || !strings.Contains(err.Error(), "flight-partition-mismatch") {
				t.Fatalf("other partition adopted result: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("cross-partition grant sent %d times", calls.Load())
			}
			raw, _ := target.RefreshRead(ctx, refreshGrantKey(ClientID, grant))
			if !same && (len(raw) == 0 || strings.Contains(string(raw), "partition-secret")) {
				t.Fatal("foreign partition lost consumption or received secret")
			}
			_, err := svc.RefreshSIWCTokens(WithRefreshJournal(ctx, target), grant, ClientID, "")
			if !IsRefreshOutcomeUnknown(err) {
				t.Fatalf("completed foreign partition adopted result: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatal("completed foreign partition resent grant")
			}
		})
	}
}

func TestRefreshGrantFlightPreexistingPending(t *testing.T) {
	key := refreshGrantKey("client", t.Name())
	a := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{receipts: map[string][]byte{key: []byte(PendingRefreshReceipt)}}, read: make(chan struct{}), release: make(chan struct{})}
	b := &flightTestJournal{RefreshJournal: &memoryRefreshJournal{}, claim: make(chan struct{})}
	ctx := flightTestIdentity(t.Context(), "member")
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	run := func() (map[string]any, error) { t.Error("pending grant resent"); return nil, nil }
	go func() { _, err := journalRefresh(ctx, a, "client", t.Name(), run, flightTestDecode); doneA <- err }()
	<-a.read
	go func() { _, err := journalRefresh(ctx, b, "client", t.Name(), run, flightTestDecode); doneB <- err }()
	<-b.claim
	close(a.release)
	for _, done := range []chan error{doneA, doneB} {
		if err := <-done; !IsRefreshOutcomeUnknown(err) || !strings.Contains(err.Error(), "pending") {
			t.Fatalf("lost pending outcome: %v", err)
		}
	}
	raw, _ := b.RefreshRead(ctx, key)
	if string(raw) != PendingRefreshReceipt {
		t.Fatal("pending marker not retained")
	}
}

func TestRefreshGrantFlightKeyHasUnambiguousBoundary(t *testing.T) {
	for _, pair := range [][4]string{{"a:b", "c", "a", "b:c"}, {"a\x00b", "c", "a", "b\x00c"}} {
		if refreshGrantFlightKey(pair[0], pair[1]) == refreshGrantFlightKey(pair[2], pair[3]) {
			t.Fatal("client ID aliases grant")
		}
	}
}

func TestRefreshReceiptTokenKindPreventsCrossPartitionRecovery(t *testing.T) {
	for _, siwcFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(siwcFirst), func(t *testing.T) {
			journal := &memoryRefreshJournal{}
			ctx := flightTestIdentity(WithRefreshJournal(t.Context(), journal), "member")
			var calls atomic.Int32
			svc := &CodexAuth{httpClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(`{"access_token":"partition-secret","refresh_token":"next","expires_in":3600}`))}, nil
			})}}
			grant := t.Name()
			run := func(siwc bool) error {
				if siwc {
					_, err := svc.RefreshSIWCTokens(ctx, grant, ClientID, "")
					return err
				}
				_, err := svc.RefreshTokens(ctx, grant)
				return err
			}
			if err := run(siwcFirst); err != nil {
				t.Fatal(err)
			}
			if err := run(!siwcFirst); !IsRefreshOutcomeUnknown(err) || !strings.Contains(err.Error(), "receipt-partition-mismatch") {
				t.Fatalf("cross partition recovered: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatal("partition recovery resent consumed grant")
			}
		})
	}
}

func TestRefreshReceiptTokenKindRejectsMalformedMarker(t *testing.T) {
	for _, marker := range []string{`null`, `true`, `[]`, `{}`, `""`, `"other"`, `"oauth","token_kind":"oauth"`, `"oauth","token_\u006bind":"oauth"`} {
		t.Run(marker, func(t *testing.T) {
			grant := t.Name()
			raw := []byte(`{"token_kind":` + marker + `,"value":{"access_token":"secret","expired":"2099-01-01T00:00:00Z"}}`)
			journal := &memoryRefreshJournal{receipts: map[string][]byte{refreshGrantKey("client", grant): raw}}
			_, err := journalRefresh(t.Context(), journal, "client", grant, func() (*CodexTokenData, error) { t.Error("malformed receipt resent grant"); return nil, nil }, decodeRefreshReceipt)
			if !IsRefreshOutcomeUnknown(err) || !strings.Contains(err.Error(), "receipt-partition-mismatch") {
				t.Fatalf("malformed partition recovered: %v", err)
			}
		})
	}
}

func TestRefreshGrantFlightSharedPreSendRelease(t *testing.T) {
	a := &memoryRefreshJournal{}
	b := &flightTestJournal{RefreshJournal: a, claim: make(chan struct{})}
	entered, release := make(chan struct{}), make(chan struct{})
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	ctx := flightTestIdentity(t.Context(), "member")
	go func() {
		_, err := journalRefresh(ctx, a, "client", t.Name(), func() (map[string]any, error) {
			close(entered)
			<-release
			return nil, &RefreshPreSendError{Stage: "connect"}
		}, flightTestDecode)
		doneA <- err
	}()
	<-entered
	go func() {
		_, err := journalRefresh(ctx, b, "client", t.Name(), func() (map[string]any, error) { t.Error("follower resent pre-send grant"); return nil, nil }, flightTestDecode)
		doneB <- err
	}()
	<-b.claim
	close(release)
	for _, done := range []chan error{doneA, doneB} {
		if err := <-done; !IsRefreshPreSendError(err) {
			t.Fatalf("lost pre-send release: %v", err)
		}
	}
	raw, _ := a.RefreshRead(ctx, refreshGrantKey("client", t.Name()))
	if len(raw) != 0 {
		t.Fatal("pre-send claim retained")
	}
}

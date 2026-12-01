package codex

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/MoeForge/moego/ojson"
)

// A flight coordinates consumption, not ownership of its result. It lives only
// until all concurrent participants have recorded their own durable outcome.
// Independent stores which never participate together still need a shared
// authoritative journal to coordinate across calls, processes or restarts.
type refreshGrantFlight struct {
	ready, done    chan struct{}
	refs           int
	identity       string
	partition      reflect.Type
	receipts       map[string][]byte
	order          []string
	err            error
	writersMu      sync.Mutex
	writers        int
	writersChanged chan struct{}
	phaseMu        sync.Mutex
	deadline       time.Time
	phaseChanged   chan struct{}
}

var refreshGrantFlights = struct {
	sync.Mutex
	active map[string]*refreshGrantFlight
}{}

// Keep the in-process tuple unambiguous without changing existing journal keys.
func refreshGrantFlightKey(clientID, grant string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", []string{clientID, grant}))))
}

func refreshTokenKind[T any]() string {
	switch reflect.TypeFor[T]() {
	case reflect.TypeFor[*CodexTokenData]():
		return "oauth"
	case reflect.TypeFor[*CodexSIWCTokenData]():
		return "siwc"
	default:
		return ""
	}
}

func acquireRefreshGrantFlight(key, identity string, partition reflect.Type) (*refreshGrantFlight, bool) {
	refreshGrantFlights.Lock()
	defer refreshGrantFlights.Unlock()
	if f := refreshGrantFlights.active[key]; f != nil {
		f.refs++
		return f, false
	}
	f := &refreshGrantFlight{ready: make(chan struct{}), done: make(chan struct{}), refs: 1, identity: identity, partition: partition, receipts: make(map[string][]byte), writersChanged: make(chan struct{}), phaseChanged: make(chan struct{})}
	if refreshGrantFlights.active == nil {
		refreshGrantFlights.active = make(map[string]*refreshGrantFlight)
	}
	refreshGrantFlights.active[key] = f
	return f, true
}

func (f *refreshGrantFlight) setPhase(ctx context.Context) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(codexRefreshTimeout)
	}
	f.phaseMu.Lock()
	f.deadline = deadline
	close(f.phaseChanged)
	f.phaseChanged = make(chan struct{})
	f.phaseMu.Unlock()
}

func (f *refreshGrantFlight) waitResult() error {
	for {
		f.phaseMu.Lock()
		deadline, changed := f.deadline, f.phaseChanged
		f.phaseMu.Unlock()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-f.done:
			timer.Stop()
			return nil
		case <-changed:
			timer.Stop()
			continue
		case <-timer.C:
			// Prefer a completion/phase publication racing the expired timer.
			select {
			case <-f.done:
				return nil
			case <-changed:
				continue
			default:
				return context.DeadlineExceeded
			}
		}
	}
}

func (f *refreshGrantFlight) changeWriters(delta int) {
	f.writersMu.Lock()
	f.writers += delta
	close(f.writersChanged)
	f.writersChanged = make(chan struct{})
	f.writersMu.Unlock()
}

func (f *refreshGrantFlight) waitLocalReceipt(ctx context.Context, journal RefreshJournal, key string) error {
	for {
		f.writersMu.Lock()
		n, changed := f.writers, f.writersChanged
		f.writersMu.Unlock()
		raw, err := journal.RefreshRead(ctx, key)
		if err != nil {
			return &RefreshOutcomeUnknownError{Stage: "receipt-read", Cause: err}
		}
		if len(raw) > 0 && ojson.GetBytes(raw, "stage").String() != "pending" {
			return nil
		}
		if n == 0 {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func releaseRefreshGrantFlight(key string, f *refreshGrantFlight) {
	refreshGrantFlights.Lock()
	defer refreshGrantFlights.Unlock()
	f.refs--
	if f.refs == 0 {
		delete(refreshGrantFlights.active, key)
	}
}

func journalRefresh[T any](ctx context.Context, journal RefreshJournal, clientID, grant string, run func() (T, error), decode func(ojson.Result) (T, error)) (value T, err error) {
	key := refreshGrantKey(clientID, grant)
	flightKey := refreshGrantFlightKey(clientID, grant)
	f, leader := acquireRefreshGrantFlight(flightKey, refreshIdentityFlightKey(ctx), reflect.TypeFor[T]())
	defer releaseRefreshGrantFlight(flightKey, f)
	if leader {
		f.setPhase(ctx)
		recorder := &refreshFlightJournal{RefreshJournal: journal, flight: f}
		defer func() { recorder.publishReady(); f.err = err; close(f.done) }()
		return journalRefreshLocal(ctx, recorder, clientID, grant, run, decode)
	}
	// The leader must claim first. Otherwise a follower sharing its journal
	// could take the claim and leave the leader looking at an empty pending one.
	select {
	case <-f.ready:
	case <-ctx.Done():
		return value, &RefreshOutcomeUnknownError{Stage: "flight-ready", Cause: ctx.Err()}
	}
	// Register before claiming, including the brief claim-in-progress state.
	// Readers cannot overtake a writer using another handle for the same store.
	f.changeWriters(1)
	writer := true
	defer func() {
		if writer {
			f.changeWriters(-1)
		}
	}()
	claimed, claimErr := journal.RefreshClaim(ctx, key)
	if claimErr != nil {
		return value, &RefreshOutcomeUnknownError{Stage: "claim", Cause: claimErr}
	}
	if !claimed {
		f.changeWriters(-1)
		writer = false
	}
	foreign := f.identity != refreshIdentityFlightKey(ctx) || f.partition != reflect.TypeFor[T]()
	if foreign && !claimed {
		stage := "flight-identity-mismatch"
		if f.partition != reflect.TypeFor[T]() {
			stage = "flight-partition-mismatch"
		}
		return value, &RefreshOutcomeUnknownError{Stage: stage}
	}
	// Follow the leader's actual exchange or receipt-save deadline, rather
	// than starting a longer network timeout for each late participant.
	if errWait := f.waitResult(); errWait != nil {
		return value, &RefreshOutcomeUnknownError{Stage: "flight-wait", Cause: errWait}
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), codexRefreshTimeout)
	defer cancel()
	if claimed {
		if IsRefreshPreSendError(f.err) {
			if releaseErr := journal.RefreshRelease(finishCtx, key); releaseErr != nil {
				return value, errors.Join(f.err, &RefreshOutcomeUnknownError{Stage: "claim-release", Cause: releaseErr})
			}
			return value, f.err
		}
		// A foreign participant must remember consumption, but may not receive
		// the leader's credentials. Only identical request evidence and token
		// partitions may copy a successful chain into another private store.
		root := ojson.ParseBytes(f.receipts[key])
		knownFailure := !root.Get("value").Exists() && (root.Get("stage").String() != "" || root.Get("rejected").String() != "")
		if f.err != nil && !knownFailure || foreign {
			stage := "flight-identity-mismatch"
			if f.err != nil {
				stage = "flight-outcome-unknown"
			}
			if f.partition != reflect.TypeFor[T]() {
				stage = "flight-partition-mismatch"
			}
			if completeErr := journal.RefreshComplete(finishCtx, key, []byte(`{"stage":"`+stage+`"}`)); completeErr != nil {
				return value, &RefreshOutcomeUnknownError{Stage: "receipt-write", Cause: completeErr}
			}
			return value, &RefreshOutcomeUnknownError{Stage: stage}
		}
		if copyErr := copyRefreshFlightReceipts(finishCtx, journal, key, f); copyErr != nil {
			return value, copyErr
		}
		f.changeWriters(-1)
		writer = false
	} else {
		raw, readErr := journal.RefreshRead(finishCtx, key)
		if readErr != nil {
			return value, &RefreshOutcomeUnknownError{Stage: "receipt-read", Cause: readErr}
		}
		// A completed local receipt needs no other store to make progress.
		// Only a pending local claim may be owned by a concurrent publisher.
		if len(raw) == 0 || ojson.GetBytes(raw, "stage").String() == "pending" {
			if errWait := f.waitLocalReceipt(finishCtx, journal, key); errWait != nil {
				return value, &RefreshOutcomeUnknownError{Stage: "flight-persist", Cause: errWait}
			}
		}
	}
	if f.partition != reflect.TypeFor[T]() {
		return value, &RefreshOutcomeUnknownError{Stage: "flight-partition-mismatch"}
	}
	return journalRefreshLocal(finishCtx, refreshReadOnlyJournal{journal}, clientID, grant, run, decode)
}

// The recorder captures exact successful writes and reads. No token is decoded
// and re-encoded when copying a chain; each node retains its original binding.
type refreshFlightJournal struct {
	RefreshJournal
	flight *refreshGrantFlight
	ready  sync.Once
}

func (j *refreshFlightJournal) publishReady() { j.ready.Do(func() { close(j.flight.ready) }) }
func (j *refreshFlightJournal) RefreshClaim(ctx context.Context, key string) (bool, error) {
	claimed, err := j.RefreshJournal.RefreshClaim(ctx, key)
	j.publishReady()
	return claimed, err
}
func (j *refreshFlightJournal) record(key string, raw []byte) {
	if len(raw) == 0 {
		return
	}
	if _, exists := j.flight.receipts[key]; !exists {
		j.flight.order = append(j.flight.order, key)
	}
	j.flight.receipts[key] = append([]byte(nil), raw...)
}
func (j *refreshFlightJournal) RefreshRead(ctx context.Context, key string) ([]byte, error) {
	raw, err := j.RefreshJournal.RefreshRead(ctx, key)
	if err == nil {
		j.record(key, raw)
	}
	return raw, err
}
func (j *refreshFlightJournal) RefreshComplete(ctx context.Context, key string, raw []byte) error {
	j.flight.setPhase(ctx)
	err := j.RefreshJournal.RefreshComplete(ctx, key, raw)
	if err == nil {
		j.record(key, raw)
	}
	return err
}

func (j *refreshFlightJournal) RefreshRelease(ctx context.Context, key string) error {
	j.flight.setPhase(ctx)
	return j.RefreshJournal.RefreshRelease(ctx, key)
}

func (j *refreshFlightJournal) refreshCompletionPhase(ctx context.Context) {
	j.flight.setPhase(ctx)
}

type refreshReadOnlyJournal struct{ RefreshJournal }

func (refreshReadOnlyJournal) RefreshClaim(context.Context, string) (bool, error) { return false, nil }

func copyRefreshFlightReceipts(ctx context.Context, journal RefreshJournal, root string, f *refreshGrantFlight) error {
	if len(f.receipts[root]) == 0 {
		return &RefreshOutcomeUnknownError{Stage: "flight-receipt-missing"}
	}
	owned := map[string]bool{root: true}
	// Reserve every missing successor before publishing the root. Existing
	// nodes are authoritative and must match exactly; never overwrite them.
	for _, key := range f.order {
		if key == root {
			continue
		}
		claimed, err := journal.RefreshClaim(ctx, key)
		if err != nil {
			return &RefreshOutcomeUnknownError{Stage: "claim", Cause: err}
		}
		owned[key] = claimed
		if !claimed {
			raw, err := journal.RefreshRead(ctx, key)
			if err != nil {
				return &RefreshOutcomeUnknownError{Stage: "receipt-read", Cause: err}
			}
			if string(raw) != string(f.receipts[key]) {
				return &RefreshOutcomeUnknownError{Stage: "flight-receipt-conflict"}
			}
		}
	}
	for i := len(f.order) - 1; i >= 0; i-- {
		key := f.order[i]
		if key == root || !owned[key] {
			continue
		}
		if err := journal.RefreshComplete(ctx, key, f.receipts[key]); err != nil {
			return &RefreshOutcomeUnknownError{Stage: "receipt-write", Cause: err}
		}
	}
	if err := journal.RefreshComplete(ctx, root, f.receipts[root]); err != nil {
		return &RefreshOutcomeUnknownError{Stage: "receipt-write", Cause: err}
	}
	return nil
}

package auth

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// This model knows only that operator edits revoke dispatched work, and that a
// registration starts a new owner. It intentionally does not derive ownership
// from Auth epochs, private channels, credential versions, or production tests
// for changed settings. Those values are carried only as result inputs.
type codexResultModelOwner struct {
	registration int
	lifetime     int
}

type codexResultModelTicket struct {
	owner    codexResultModelOwner
	selected *Auth
}

func TestCodexFileCredentialResultOwnershipModel(t *testing.T) {
	for _, seed := range []uint64{1, 7, 19, 43, 101, 509, 20261130, 0xc0de} {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			const steps = 100
			m := NewManager(nil, nil, nil)
			id := t.Name()
			t.Cleanup(func() { m.Remove(context.Background(), id) })
			// Rebuilding a Result is legal for external policies. They cannot
			// copy the private file lifetime, so the Manager must preserve it.
			m.SetResultPolicy(ResultPolicyFunc(func(_ context.Context, r Result) Result {
				return Result{AuthID: r.AuthID, Provider: r.Provider, Model: r.Model,
					Success: r.Success, CompletedResponse: r.CompletedResponse,
					Error: r.Error, RetryAfter: r.RetryAfter, AccessToken: r.AccessToken,
					CredentialVersion: r.CredentialVersion, RegistrationEpoch: r.RegistrationEpoch}
			}))
			rng := rand.New(rand.NewPCG(seed, seed^0x726573756c74))
			modes := [...]string{"off", "device", "session", "full"}
			var owner codexResultModelOwner
			var present, disabled bool
			var mode, member int
			var tickets []codexResultModelTicket
			var trace []string
			var accepted, stale [3]int
			var operations [7]int
			step := -1
			fail := func(format string, args ...any) {
				t.Helper()
				// Every step is checked before the next begins: this is the
				// shortest failing prefix of this reproducible seeded program.
				t.Fatalf("seed=%d first_failing_step=%d: %s\nreplay: go test ./sdk/cliproxy/auth -run '^TestCodexFileCredentialResultOwnershipModel/seed_%d$' -count=1\ntrace:\n%s",
					seed, step, fmt.Sprintf(format, args...), seed, strings.Join(trace, "\n"))
			}
			register := func() {
				a := codexFileObservation()
				a.ID = id
				owner.registration++
				owner.lifetime = 0
				mode = owner.registration % len(modes)
				member++
				a.Metadata["codex_device_fingerprint"] = modes[mode]
				a.Metadata["chatgpt_user_id"] = fmt.Sprintf("member-%d", member)
				if _, err := m.Register(t.Context(), a); err != nil {
					fail("register: %v", err)
				}
				present, disabled = true, false
			}
			modify := func(edit func(*Auth)) {
				current, _ := m.GetByID(id)
				if current == nil {
					fail("model has an owner but Manager has none")
				}
				_, committed, err := m.Modify(t.Context(), id, current.RegistrationEpoch, func(a *Auth) error {
					edit(a)
					return nil
				})
				if err != nil || !committed {
					fail("operator edit: committed=%t err=%v", committed, err)
				}
				owner.lifetime++
			}
			register()
			for step = 0; step < steps; step++ {
				if !present {
					register()
				}
				if !disabled {
					selected, _ := m.GetByID(id)
					tickets = append(tickets, codexResultModelTicket{owner: owner, selected: selected})
				}
				op := rng.IntN(len(operations))
				operations[op]++
				switch op {
				case 0: // New registration, including replacement without Remove.
					register()
				case 1: // Every mode edit actually changes the setting.
					mode = (mode + 1 + rng.IntN(len(modes)-1)) % len(modes)
					modify(func(a *Auth) { a.Metadata["codex_device_fingerprint"] = modes[mode] })
				case 2:
					disabled = !disabled
					modify(func(a *Auth) {
						a.Disabled = disabled
						if disabled {
							a.Status = StatusDisabled
						} else {
							a.Status = StatusActive
						}
					})
				case 3: // Change member while keeping exactly the same bearer.
					member++
					modify(func(a *Auth) { a.Metadata["chatgpt_user_id"] = fmt.Sprintf("member-%d", member) })
				case 4:
					m.Remove(t.Context(), id)
					present = false
				case 5:
					m.Remove(t.Context(), id)
					register()
				case 6: // A result may still belong to the current lifetime.
				}
				which := rng.IntN(len(tickets))
				if rng.IntN(3) == 0 {
					which = len(tickets) - 1
				}
				ticket := tickets[which]
				outcome := rng.IntN(3)
				status := [...]int{0, http.StatusUnauthorized, http.StatusTooManyRequests}[outcome]
				wantAccepted := present && !disabled && ticket.owner == owner
				trace = append(trace, fmt.Sprintf("step=%d op=%d owner=%v present=%t disabled=%t ticket=%d/%v status=%d accept=%t",
					step, op, owner, present, disabled, which, ticket.owner, status, wantAccepted))
				before, _ := m.GetByID(id)
				selected := ticket.selected
				r := Result{AuthID: id, Provider: "codex", Model: "model", Success: status == 0,
					CompletedResponse: status == 0, AccessToken: authAccessToken(selected),
					RegistrationEpoch: selected.RegistrationEpoch, CredentialVersion: selected.CredentialVersion,
					codexFileDone: selected.CodexFileCredentialDone()}
				if status != 0 {
					r.Error = &Error{HTTPStatus: status, Message: "synthetic delayed result"}
				}
				if status == http.StatusTooManyRequests {
					retry := time.Hour
					r.RetryAfter = &retry
				}
				m.MarkResult(t.Context(), r)
				after, _ := m.GetByID(id)
				if !wantAccepted {
					stale[outcome]++
					// Compare the whole snapshot: counters, all errors and retry
					// deadlines, model state, rejected tokens and timestamps.
					if !reflect.DeepEqual(before, after) {
						fail("revoked result changed the current Auth snapshot: before=%+v after=%+v", before, after)
					}
					continue
				}
				accepted[outcome]++
				if before == nil || after == nil {
					fail("live result lost its owner")
				}
				wantSuccess, wantFailed := before.Success, before.Failed
				if status == 0 {
					wantSuccess++
				} else {
					wantFailed++
				}
				if after.Success != wantSuccess || after.Failed != wantFailed {
					fail("live result was ignored or counted twice: success=%d/%d failed=%d/%d", after.Success, wantSuccess, after.Failed, wantFailed)
				}
			}
			t.Logf("seed=%d steps=%d operations(register,mode,toggle,member,remove,recreate,keep)=%v accepted(success,401,429)=%v stale(success,401,429)=%v",
				seed, steps, operations, accepted, stale)
			for outcome, count := range stale {
				if count == 0 {
					t.Errorf("seed=%d did not exercise stale outcome %d", seed, outcome)
				}
			}
			for op, count := range operations {
				if count == 0 {
					t.Errorf("seed=%d did not exercise operation %d", seed, op)
				}
			}
		})
	}
}

package executor

import "sync"

// Bound queue amplification without changing the maximum accepted event size.
// One event larger than the budget may occupy the queue by itself. The read
// loop and its consumer can each hold one further event outside this budget.
const codexWebsocketReadBudgetBytes = 4 << 20

type codexWebsocketReadBudget struct {
	mu           sync.Mutex
	used         int
	changed      chan struct{}
	observations [4]codexWebsocketReadOutcome
}

func newCodexWebsocketReadBudget() *codexWebsocketReadBudget {
	b := &codexWebsocketReadBudget{changed: make(chan struct{}, 1)}
	for i := range b.observations {
		b.observations[i] = codexWebsocketReadOutcome{budget: b, previouslyTerminal: i&1 != 0, historyIncomplete: i&2 != 0}
	}
	return b
}

func (b *codexWebsocketReadBudget) acquire(size int, done <-chan struct{}) bool {
	if b == nil || size == 0 {
		return true
	}
	charge := min(size, codexWebsocketReadBudgetBytes)
	for {
		select {
		case <-done:
			return false
		default:
		}
		b.mu.Lock()
		if b.used <= codexWebsocketReadBudgetBytes-charge {
			b.used += charge
			b.mu.Unlock()
			return true
		}
		b.mu.Unlock()
		select {
		case <-done:
			return false
		case <-b.changed:
		}
	}
}

func (b *codexWebsocketReadBudget) release(size int) {
	if b == nil || size == 0 {
		return
	}
	b.mu.Lock()
	b.used -= min(size, codexWebsocketReadBudgetBytes)
	b.mu.Unlock()
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

func (b *codexWebsocketReadBudget) observation(prior, incomplete bool) *codexWebsocketReadOutcome {
	if b == nil {
		return nil
	}
	i := 0
	if prior {
		i |= 1
	}
	if incomplete {
		i |= 2
	}
	return &b.observations[i]
}

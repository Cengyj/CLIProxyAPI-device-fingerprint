package executor

const (
	codexTerminalHistoryEntries = 4096
	codexTerminalHistoryBytes   = 1 << 20
)

// codexTerminalHistory retains exact membership, not a probabilistic digest.
// The bounded form belongs only to a converged physical connection. Once any
// receipt is lost, a miss is no longer proof that the response was never seen.
// All access is under the session's activeMu.
type codexTerminalHistory struct {
	entries             map[string]struct{}
	order               []string
	head, bytes         int
	bounded, incomplete bool
}

func (h *codexTerminalHistory) contains(id string) bool {
	_, ok := h.entries[id]
	return ok
}

func (h *codexTerminalHistory) remember(id string) {
	if id == "" || h.contains(id) {
		return
	}
	if h.bounded {
		if len(id) > codexTerminalHistoryBytes {
			h.incomplete = true
			return
		}
		for len(h.entries) >= codexTerminalHistoryEntries || h.bytes+len(id) > codexTerminalHistoryBytes {
			old := h.order[h.head]
			delete(h.entries, old)
			h.order[h.head] = ""
			h.head = (h.head + 1) % len(h.order)
			h.bytes -= len(old)
			h.incomplete = true
		}
		if len(h.entries) == len(h.order) {
			grown := make([]string, min(codexTerminalHistoryEntries, max(16, len(h.order)*2)))
			for i := 0; i < len(h.entries); i++ {
				grown[i] = h.order[(h.head+i)%len(h.order)]
			}
			h.order, h.head = grown, 0
		}
		h.order[(h.head+len(h.entries))%len(h.order)] = id
		h.bytes += len(id)
	}
	if h.entries == nil {
		h.entries = make(map[string]struct{})
	}
	h.entries[id] = struct{}{}
}

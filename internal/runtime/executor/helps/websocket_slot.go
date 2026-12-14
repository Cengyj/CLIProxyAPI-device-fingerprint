package helps

import (
	"context"
	"sync"
)

// WebsocketSlot admits one turn or writer at a time. A queued operation
// may leave on cancellation without disturbing the active owner.
type WebsocketSlot struct {
	once sync.Once
	busy chan struct{}
}

func (s *WebsocketSlot) Acquire(ctx context.Context) error {
	s.once.Do(func() { s.busy = make(chan struct{}, 1) })
	select {
	case s.busy <- struct{}{}:
		if err := ctx.Err(); err != nil {
			s.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *WebsocketSlot) Lock() { _ = s.Acquire(context.Background()) }

func (s *WebsocketSlot) Unlock() { <-s.busy }

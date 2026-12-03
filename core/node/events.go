package node

import (
	"sync"

	"hlekkr/core/model"
)

// Event is a published event with its sequence number.
type Event struct {
	ID int64 `json:"id"`
	model.Event
}

// EventBus keeps the recent events and fans them out to subscribers.
type EventBus struct {
	mu     sync.Mutex
	nextID int64
	ring   []Event
	subs   map[chan Event]struct{}
}

const (
	ringSize   = 1000
	subBacklog = 256
)

func newEventBus() *EventBus {
	return &EventBus{subs: map[chan Event]struct{}{}}
}

// Publish records an event and delivers it. A subscriber that does not keep
// up loses events (it can replay from the ring by ID).
func (b *EventBus) Publish(e model.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	ev := Event{ID: b.nextID, Event: e}
	if len(b.ring) == ringSize {
		copy(b.ring, b.ring[1:])
		b.ring = b.ring[:ringSize-1]
	}
	b.ring = append(b.ring, ev)
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Subscribe returns the recorded events after since and a channel of the
// following ones. cancel must be called.
func (b *EventBus) Subscribe(since int64) (replay []Event, ch <-chan Event, cancel func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.ring {
		if e.ID > since {
			replay = append(replay, e)
		}
	}
	c := make(chan Event, subBacklog)
	b.subs[c] = struct{}{}
	return replay, c, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[c]; ok {
			delete(b.subs, c)
			close(c)
		}
	}
}

// Recent returns up to n of the latest events matching keep.
func (b *EventBus) Recent(n int, keep func(Event) bool) []Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Event
	for i := len(b.ring) - 1; i >= 0 && len(out) < n; i-- {
		if keep == nil || keep(b.ring[i]) {
			out = append(out, b.ring[i])
		}
	}
	return out
}

package node

import (
	"sync"
	"time"

	"hlekkr/core/model"
)

// Event is a published event with its sequence number.
type Event struct {
	ID int64 `json:"id"`
	model.Event
}

// EventBus keeps the recent events and fans them out to subscribers.
type EventBus struct {
	mu   sync.Mutex
	last int64 // number of the last event
	ring []Event
	subs map[*subscriber]struct{}
}

// subscriber is one reader. last is the number of the last event it was
// given; lost, whether it was told that those after it are missing.
type subscriber struct {
	ch   chan Event
	last int64
	lost bool
}

const (
	ringSize   = 1000
	subBacklog = 256
)

// NewEventsOnly is the since of a reader that wants no recorded event.
const NewEventsOnly int64 = 1 << 62

// newEventBus numbers the events from the clock, in microseconds: after a
// restart, the first one comes after those that a reader has seen. Those
// numbers stay exact in floating point, all that some JSON readers have.
func newEventBus() *EventBus {
	return &EventBus{last: time.Now().UnixMicro(), subs: map[*subscriber]struct{}{}}
}

// eventsLost says that events which followed number last are missing from what
// a reader gets.
func eventsLost(last int64, message string) Event {
	return Event{ID: last, Event: model.Event{Type: "events-lost", Time: time.Now(), Message: message}}
}

// Publish records an event and delivers it. A subscriber that does not keep
// up loses events, and is told so: it can have those still recorded by their
// number.
func (b *EventBus) Publish(e model.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last++
	ev := Event{ID: b.last, Event: e}
	if len(b.ring) == ringSize {
		copy(b.ring, b.ring[1:])
		b.ring = b.ring[:ringSize-1]
	}
	b.ring = append(b.ring, ev)
	for s := range b.subs {
		// The last place is kept to say that events are lost.
		switch free := cap(s.ch) - len(s.ch); {
		case free > 1:
			s.ch <- ev
			s.last, s.lost = ev.ID, false
		case free == 1 && !s.lost:
			s.ch <- eventsLost(s.last, "too many events at once: the following ones are missing here")
			s.lost = true
		}
	}
}

// Subscribe returns the recorded events after since (from NewEventsOnly on:
// none) and a channel of the following ones. cancel must be called. When some
// that followed since are no longer recorded, the first event returned says
// so.
func (b *EventBus) Subscribe(since int64) (replay []Event, ch <-chan Event, cancel func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if since < NewEventsOnly {
		before := b.last - int64(len(b.ring)) // the last one no longer recorded
		lost := since != 0 && since < before
		if since > b.last {
			// Read before a restart, and the clock went back since.
			since, lost = before, true
		}
		if lost {
			replay = append(replay, eventsLost(since, "the events between this one and the next are no longer recorded"))
		}
		for _, e := range b.ring {
			if e.ID > since {
				replay = append(replay, e)
			}
		}
	}
	s := &subscriber{ch: make(chan Event, subBacklog), last: b.last}
	b.subs[s] = struct{}{}
	return replay, s.ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[s]; ok {
			delete(b.subs, s)
			close(s.ch)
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

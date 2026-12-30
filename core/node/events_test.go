package node

import (
	"testing"
	"time"

	"hlekkr/core/model"
)

// eventTypes returns the types of a list of events, consecutive ones once.
func eventTypes(events []Event) (types []string) {
	for _, e := range events {
		if len(types) == 0 || types[len(types)-1] != e.Type {
			types = append(types, e.Type)
		}
	}
	return types
}

// eventsAfter returns the recorded events after a number.
func eventsAfter(n *tnode, since int64) []Event {
	replay, _, cancel := n.Events().Subscribe(since)
	cancel()
	return replay
}

// TestEventNumbersAfterARestart: a reader that asks for what follows the last
// event it saw gets it, the daemon having restarted meanwhile or not.
func TestEventNumbersAfterARestart(t *testing.T) {
	a := newTestNode(t, "alpha")
	for range 40 {
		a.publish(model.Event{Type: "before"})
	}
	seen := a.Events().Recent(1, nil)[0].ID
	if got := eventsAfter(a, seen); len(got) != 0 {
		t.Fatalf("%d events after the last one", len(got))
	}
	a.publish(model.Event{Type: "after"})
	if got := eventsAfter(a, seen); len(got) != 1 || got[0].Type != "after" || got[0].ID <= seen {
		t.Fatalf("after one more event: %+v", got)
	}

	addrs := a.ListenAddrs()
	a.Stop()
	a = reopened(t, a, addrs)
	a.publish(model.Event{Type: "restarted"})
	got := eventsAfter(a, seen)
	if len(got) < 2 || got[len(got)-1].Type != "restarted" {
		t.Fatalf("after a restart: %v", eventTypes(got))
	}
	// Those published between the two are gone, which the reader is told.
	if got[0].Type != "events-lost" || got[0].ID != seen || got[1].ID <= seen {
		t.Fatalf("after a restart: %+v", got[:2])
	}
	if got[len(got)-1].ID >= 1<<53 {
		t.Fatal("a number that a JSON reader rounds")
	}
	all := eventsAfter(a, 0)
	if len(all) < len(got)-1 || all[0].Type == "events-lost" {
		t.Fatalf("all that is recorded: %d events, from %+v", len(all), all[0])
	}

	// A clock that went back: everything recorded follows.
	if got := eventsAfter(a, seen+time.Hour.Microseconds()); len(got) < len(all)+1 || got[0].Type != "events-lost" {
		t.Fatalf("from a number to come: %v", eventTypes(got))
	}
	if got := eventsAfter(a, NewEventsOnly); len(got) != 0 {
		t.Fatalf("new events only: %v", eventTypes(got))
	}
}

// TestSlowReaderIsTold: a reader that does not keep up with the events is
// told that some are missing, where they are, and goes on from there.
func TestSlowReaderIsTold(t *testing.T) {
	b := newEventBus()
	_, ch, cancel := b.Subscribe(NewEventsOnly)
	defer cancel()
	for range 600 {
		b.Publish(model.Event{Type: "burst"})
	}
	var got []Event
	for len(ch) > 0 {
		got = append(got, <-ch)
	}
	b.Publish(model.Event{Type: "later"})
	got = append(got, <-ch)
	if types := eventTypes(got); len(types) != 3 || types[1] != "events-lost" || types[2] != "later" {
		t.Fatalf("events received: %v", types)
	}
	marker := got[len(got)-2]
	if marker.ID != got[len(got)-3].ID {
		t.Fatalf("the marker has the number %d after the event %d", marker.ID, got[len(got)-3].ID)
	}
	missing, _, cancel := b.Subscribe(marker.ID)
	cancel()
	if n := len(got) - 2 + len(missing) - 1; n != 600 || missing[0].Type != "burst" {
		t.Fatalf("%d events of 600 with those read from the marker on", n)
	}
	// More than what is recorded.
	for range ringSize {
		b.Publish(model.Event{Type: "burst"})
	}
	missing, _, cancel = b.Subscribe(marker.ID)
	cancel()
	if len(missing) != ringSize+1 || missing[0].Type != "events-lost" {
		t.Fatalf("%d events, the first one %+v", len(missing), missing[0])
	}
}

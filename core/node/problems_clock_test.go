package node

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/protocol/pb"
)

// clockOf gives a node a clock that the test moves.
func clockOf(ahead *atomic.Int64) func(*Options) {
	return func(o *Options) {
		fastReports(o)
		o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	}
}

// TestListOfADeviceAhead: the clock of a hub is ahead. Its problems are shown
// all the same, and the gap between the clocks is on both sides, until it is
// set right.
func TestListOfADeviceAhead(t *testing.T) {
	for _, gap := range []time.Duration{10 * time.Minute, 100 * 24 * time.Hour} {
		t.Run(gap.String(), func(t *testing.T) {
			var ahead atomic.Int64
			ahead.Store(int64(gap))
			hub, laptop := newTestNodeWith(t, "hub", clockOf(&ahead)), newTestNodeWith(t, "laptop", fastReports)
			both(t, hub, laptop)
			awaitLink(t, hub, laptop)
			hub.addNotice(Problem{Level: StateError, Kind: "self-revoked", Message: "a problem of the hub", Action: "dismiss"})
			waitFor(t, "the problem of the hub on the laptop", 20*time.Second, func() bool { return shown(laptop, hub, "self-revoked") != "" })
			if p := remoteProblem(laptop, hub, "self-revoked"); p.Reported.After(time.Now()) {
				t.Fatalf("a list of the future: %v", p.Reported)
			}
			p := problemsOf(laptop, "clock-skew")
			if len(p) != 1 || p[0].Device != hub.ID().String() || p[0].Source != "" || p[0].Level != StateWarning {
				t.Fatalf("on the laptop: %+v", p)
			}
			waitFor(t, "the gap shown on the hub", 20*time.Second, func() bool { return shown(hub, laptop, "clock-skew") != "" })

			// Nothing else changes on the hub: it says that its clock was set.
			ahead.Store(0)
			signal(hub.reportKick) // as after a minute without an event
			waitFor(t, "the clocks together again", 20*time.Second, func() bool {
				return !hasProblem(laptop, "clock-skew") && !hasProblem(hub, "clock-skew")
			})
			if shown(laptop, hub, "self-revoked") == "" {
				t.Fatal("the problem of the hub is gone")
			}
		})
	}
}

// TestListAfterClockSetBack: a device sets its clock back by an hour. Its next
// list replaces the one that was kept, here and on the devices it reaches
// through another one.
func TestListAfterClockSetBack(t *testing.T) {
	var ahead atomic.Int64
	a, b, c := newTestNodeWith(t, "alpha", clockOf(&ahead)), newTestNodeWith(t, "beta", fastReports), newTestNodeWith(t, "gamma", fastReports)
	both(t, a, b)
	both(t, b, c)
	knows(t, c, a, "", false)
	awaitLink(t, a, b)
	awaitLink(t, b, c)
	a.addNotice(Problem{Level: StateWarning, Kind: "vault-refused", Message: "before", Action: "dismiss"})
	for _, n := range []*tnode{b, c} {
		waitFor(t, "the first list on "+n.Name(), 20*time.Second, func() bool { return shown(n, a, "vault-refused") == "before" })
	}
	ahead.Store(-int64(time.Hour))
	a.Dismiss("vault-refused", "", "")
	a.addNotice(Problem{Level: StateWarning, Kind: "new-identity", Message: "after", Action: "dismiss"})
	for _, n := range []*tnode{b, c} {
		waitFor(t, "the second list on "+n.Name(), 20*time.Second, func() bool {
			return shown(n, a, "new-identity") == "after" && shown(n, a, "vault-refused") == ""
		})
	}
}

// TestListsInOrder: a relayed list only replaces an older one; the device that
// made it is believed as it speaks, and says nothing new by repeating itself.
func TestListsInOrder(t *testing.T) {
	a, b, c := newTestNodeWith(t, "alpha", func(o *Options) { o.ReportInterval = time.Hour }), newTestNode(t, "beta"), newTestNode(t, "gamma")
	knows(t, a, b, "", false)
	knows(t, a, c, "", false)
	at := time.Now().Add(-time.Hour)
	date := func() time.Time {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.remote[b.ID()].Generated
	}
	a.receiveReport(b.ID(), listOf(b, at, "first"))
	a.receiveReport(c.ID(), listOf(b, at.Add(-time.Minute), "relayed late"))
	a.receiveReport(c.ID(), listOf(b, at, "relayed, of the same time"))
	a.receiveReport(b.ID(), listOf(b, at, "first"))
	if got := shown(a, b, "stalled"); got != "first" || !date().Equal(at) {
		t.Fatalf("kept %q, of %v", got, date())
	}
	a.receiveReport(b.ID(), listOf(b, at.Add(-time.Minute), "clock set back"))
	if got := shown(a, b, "stalled"); got != "clock set back" || !date().After(at) {
		t.Fatalf("kept %q, of %v", got, date())
	}
	a.receiveReport(c.ID(), listOf(b, at.Add(time.Minute), "relayed, newer"))
	if got := shown(a, b, "stalled"); got != "relayed, newer" {
		t.Fatalf("kept %q", got)
	}
}

// TestClockSetHere: a hub without a battery clock starts three hours late, and
// gets the time from the network later on. What it said of the clocks of the
// others is over at once, without a word from them.
func TestClockSetHere(t *testing.T) {
	var ahead atomic.Int64
	ahead.Store(-int64(3 * time.Hour))
	hub, laptop := newTestNodeWith(t, "hub", clockOf(&ahead)), newTestNodeWith(t, "laptop", fastReports)
	both(t, hub, laptop)
	waitFor(t, "the gap on both sides", 20*time.Second, func() bool {
		p := problemsOf(hub, "clock-skew")
		return len(p) == 1 && p[0].Device == laptop.ID().String() && shown(laptop, hub, "clock-skew") != ""
	})
	if hasLocal(laptop, "clock-skew") {
		t.Fatal("the laptop takes the clock of the hub for one that is ahead")
	}
	if got := shown(laptop, hub, "clock-skew"); got != "the clock of laptop is 3h0m ahead of the clock of hub: set the wrong one" {
		t.Fatalf("said %q", got)
	}
	ahead.Store(0)
	if hasProblem(hub, "clock-skew") {
		t.Fatal("still on the hub")
	}
	signal(hub.reportKick) // the minute without an event after which it lists its problems again
	waitFor(t, "the clocks together again on the laptop", 20*time.Second, func() bool { return !hasProblem(laptop, "clock-skew") })
}

// hasLocal reports whether n has a problem of its own of that kind.
func hasLocal(n *tnode, kind string) bool {
	return slices.ContainsFunc(problemsOf(n, kind), func(p Problem) bool { return p.Source == "" })
}

// TestClockToldWithAnOldList: a session starts with the last list of a device,
// made up to an hour ago. The clock told with it is the one of that moment.
func TestClockToldWithAnOldList(t *testing.T) {
	for _, gap := range []time.Duration{0, 20 * time.Minute} {
		var hubTime, laptopTime atomic.Int64
		hubTime.Store(int64(gap))
		hub, laptop := newTestNodeWith(t, "hub", clockOf(&hubTime)), newTestNodeWith(t, "laptop", clockOf(&laptopTime))
		date := func() int64 {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.own.GetGenerated()
		}
		waitFor(t, "the first list of the hub", 20*time.Second, func() bool { return date() != 0 })
		made := date()
		hubTime.Add(int64(50 * time.Minute))
		laptopTime.Add(int64(50 * time.Minute))
		conn := &deafConn{hears: make(chan struct{})}
		close(conn.hears)
		knows(t, hub, laptop, "", false)
		knows(t, laptop, hub, "", false)
		connect(hub, laptop, conn)
		hub.sendReports(laptop.ID())
		waitFor(t, "the list of the hub", 20*time.Second, func() bool { return len(conn.messages()) > 0 })
		list := conn.messages()[0].GetProblemReport()
		if list.GetGenerated() != made {
			t.Fatal("the hub made another list: this one is not old")
		}
		laptop.receiveReport(hub.ID(), list)
		if hasLocal(laptop, "clock-skew") != (gap != 0) {
			t.Fatalf("a hub that is %v ahead: %+v", gap, problemsOf(laptop, "clock-skew"))
		}
	}
}

// TestDatesAfterClockSetBack: a version up to 0.14.4 only takes a list dated
// after the one it has, and dates its own that way when its clock was set back.
// It does not tell its clock: nothing is said of it.
func TestDatesAfterClockSetBack(t *testing.T) {
	var ahead atomic.Int64
	ahead.Store(int64(3 * time.Hour))
	a, b := newTestNodeWith(t, "alpha", clockOf(&ahead)), newTestNode(t, "beta")
	own := func() *pb.ProblemReport {
		a.refreshReport()
		a.mu.Lock()
		defer a.mu.Unlock()
		return proto.CloneOf(a.own)
	}
	before := own()
	ahead.Store(0)
	a.addNotice(Problem{Level: StateWarning, Kind: "stalled", Folder: "f", Message: "after", Action: "dismiss"})
	after := own()
	if after.Generated <= before.Generated {
		t.Fatalf("a list dated %v follows one dated %v", time.Unix(0, after.Generated), time.Unix(0, before.Generated))
	}
	if again := own(); again.Generated != after.Generated {
		t.Fatal("a new list at each look, for as long as the clock was ahead")
	}
	knows(t, b, a, "", false)
	after.Clock = 0
	b.receiveReport(a.ID(), after)
	if shown(b, a, "stalled") != "after" || hasProblem(b, "clock-skew") {
		t.Fatalf("on beta: %+v", b.Status().Problems)
	}
}

// TestListsKeptWithALateClock: a hub without a battery clock starts two days
// late, until the network gives it the time. It keeps what a phone that is off
// said last, and what it says next.
func TestListsKeptWithALateClock(t *testing.T) {
	var ahead atomic.Int64
	hub, phone, laptop := newTestNodeWith(t, "hub", clockOf(&ahead)), newTestNode(t, "phone"), newTestNode(t, "laptop")
	knows(t, hub, phone, "", false)
	knows(t, hub, laptop, "", false)
	made := time.Now()
	hub.receiveReport(phone.ID(), listOf(phone, made, "before"))
	hub.Stop()
	ahead.Store(-int64(48 * time.Hour))
	hub = startAgain(t, hub)
	if got := shown(hub, phone, "stalled"); got != "before" {
		t.Fatalf("kept %q", got)
	}
	ahead.Store(0)
	hub.receiveReport(laptop.ID(), listOf(phone, made.Add(time.Second), "relayed since"))
	if got := shown(hub, phone, "stalled"); got != "relayed since" {
		t.Fatalf("kept %q", got)
	}
}

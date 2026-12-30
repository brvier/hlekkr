package node

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/protocol/pb"
)

// deviceStatus is what n says about d.
func deviceStatus(t *testing.T, n, d *tnode) DeviceStatus {
	t.Helper()
	for _, ds := range n.Devices() {
		if ds.ID == d.ID().String() {
			return ds
		}
	}
	t.Fatalf("%s does not know %s", n.Name(), d.Name())
	return DeviceStatus{}
}

// staleAbout is the absence of d that n shows, its own or reported, if any.
func staleAbout(n, d *tnode) *Problem {
	for _, p := range n.Status().Problems {
		if p.Kind == "stale-device" && p.Device == d.ID().String() {
			return &p
		}
	}
	return nil
}

// TestPresenceThroughAnotherDevice (D64): a laptop and a phone that never
// reach each other are not absent to each other while a hub sees both; once
// the phone is gone for good, the laptop finds it absent through the hub.
func TestPresenceThroughAnotherDevice(t *testing.T) {
	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	opts := func(o *Options) { fastReports(o); o.Now = now }
	hub := newTestNodeWith(t, "hub", opts)
	laptop := newTestNodeWith(t, "laptop", opts)
	phone := newTestNodeWith(t, "phone", opts)
	knows(t, hub, laptop, "", true)
	knows(t, laptop, hub, "", true)
	knows(t, hub, phone, "", true)
	knows(t, phone, hub, "", true)
	knows(t, laptop, phone, "", false)
	knows(t, phone, laptop, "", false)
	waitFor(t, "sessions", 10*time.Second, func() bool {
		return hub.Model().Connected(laptop.ID()) && hub.Model().Connected(phone.ID())
	})

	// Eight days pass. The hub's list is then older than reportRefresh: it
	// makes it again, and its date says when it saw the two others.
	ahead.Store(int64(8 * 24 * time.Hour))
	for _, n := range []*tnode{hub, laptop, phone} {
		signal(n.reportKick)
	}
	for _, c := range [][2]*tnode{{laptop, phone}, {phone, laptop}} {
		waitFor(t, c[1].Name()+" present on "+c[0].Name()+" through the hub", 10*time.Second, func() bool {
			d := deviceStatus(t, c[0], c[1])
			return d.SeenVia != nil && d.SeenVia.Name == "hub" && now().Sub(d.SeenVia.At) < time.Minute &&
				staleAbout(c[0], c[1]) == nil
		})
		if d := deviceStatus(t, c[0], c[1]); d.Connected || !d.LastSeen.IsZero() {
			t.Fatalf("%s met %s: %+v", c[0].Name(), c[1].Name(), d)
		}
	}

	// The phone goes away. Eight more days, and the laptop finds it absent,
	// from what the hub saw last.
	phone.Stop()
	waitFor(t, "the hub without the phone", 10*time.Second, func() bool { return !hub.Model().Connected(phone.ID()) })
	ahead.Add(int64(8 * 24 * time.Hour))
	signal(hub.reportKick)
	signal(laptop.reportKick)
	waitFor(t, "the phone absent on the laptop", 10*time.Second, func() bool {
		p := staleAbout(laptop, phone)
		return p != nil && p.Source == "" && strings.HasSuffix(p.Message, ", through hub") && !p.Since.IsZero()
	})
	// Each dials the other: while one connection replaces the other, they are
	// apart for an instant, which may be the one when the clock moved.
	waitFor(t, "the hub present on the laptop", 30*time.Second, func() bool { return staleAbout(laptop, hub) == nil })
}

// TestReportContacts: the contacts of a trusted device's list make a device
// present, within their bounds; an untrusted node's are left out, and its
// report of an absence is not shown while the device is known present.
func TestReportContacts(t *testing.T) {
	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	a := newTestNodeWith(t, "alpha", func(o *Options) { o.Now = now })
	b := newTestNode(t, "beta")
	node := newTestNode(t, "node")
	phone := newTestNode(t, "phone")
	knows(t, a, b, "", false)
	knows(t, a, node, "untrusted", false)
	knows(t, a, phone, "", false)
	ahead.Store(int64(10 * 24 * time.Hour))
	if staleAbout(a, phone) == nil {
		t.Fatal("the phone, known ten days ago and never seen, is not absent")
	}

	// The node says it saw the phone just now, and that the phone is absent.
	at := now()
	a.receiveReport(node.ID(), &pb.ProblemReport{Device: idBytes(node), Generated: at.UnixNano(),
		Problems: []*pb.Problem{{Level: StateWarning, Kind: "stale-device", Device: phone.ID().String(), Message: "phone not seen since never"}},
		Contacts: []*pb.Contact{{Device: idBytes(phone)}}})
	if d := deviceStatus(t, a, phone); d.SeenVia != nil {
		t.Fatalf("contact of an untrusted node kept: %+v", d.SeenVia)
	}
	if d := deviceStatus(t, a, node); d.SeenVia == nil || !d.SeenVia.At.Equal(at) {
		t.Fatalf("the node's own list does not show it was there: %+v", d.SeenVia)
	}

	// Beta saw the phone two hours ago. It also reports this device, a
	// stranger, and the node at a date later than its list.
	stranger := make([]byte, 32)
	stranger[0] = 9
	a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: at.Add(-time.Hour).UnixNano(),
		Contacts: []*pb.Contact{
			{Device: idBytes(phone), Last: at.Add(-2 * time.Hour).UnixNano()},
			{Device: idBytes(a)},
			{Device: stranger},
			{Device: idBytes(node), Last: at.Add(5 * 24 * time.Hour).UnixNano()},
			{Device: []byte("short"), Last: 1},
		}})
	d := deviceStatus(t, a, phone)
	if d.SeenVia == nil || d.SeenVia.Name != "beta" || !d.SeenVia.At.Equal(at.Add(-2*time.Hour)) {
		t.Fatalf("phone seen through beta: %+v", d.SeenVia)
	}
	if p := staleAbout(a, phone); p != nil {
		t.Fatalf("the phone absent although beta saw it: %+v", p)
	}
	a.mu.Lock()
	kept := a.remote[b.ID()].Contacts
	a.mu.Unlock()
	if len(kept) != 2 || !kept[node.ID().String()].Equal(at.Add(-time.Hour)) {
		t.Fatalf("contacts kept: %v", kept)
	}

	// Eight days later, nobody has seen the phone for too long.
	ahead.Add(int64(8 * 24 * time.Hour))
	p := staleAbout(a, phone)
	if p == nil || p.Source != "" || !strings.HasSuffix(p.Message, ", through beta") || !p.Since.Equal(at.Add(-2*time.Hour)) {
		t.Fatalf("absence %+v", p)
	}
}

// TestContactNotedWithAClockAhead: the clock of a laptop is more than a year
// ahead while a phone is there, then it is set right, and the phone is lost. It
// is absent a week later, not in more than a year, for this laptop and for the
// hub that it tells: a contact of the future counts from the moment when the
// clock was set, even if the laptop is started again since. The same goes for a
// tablet that was declared then and never came.
func TestContactNotedWithAClockAhead(t *testing.T) {
	const day = 24 * time.Hour
	var ahead atomic.Int64
	set := func(d time.Duration) { ahead.Store(int64(d)) }
	set(400 * day)
	laptop, phone, tablet := newTestNodeWith(t, "laptop", clockOf(&ahead)), newTestNode(t, "phone"), newTestNode(t, "tablet")
	both(t, laptop, phone)
	knows(t, laptop, tablet, "", false)
	awaitLink(t, laptop, phone)
	phone.Stop()
	waitFor(t, "the phone gone", 20*time.Second, func() bool { return !laptop.Model().Connected(phone.ID()) })

	set(0)
	right := time.Now()
	if laptop.Status(); staleAbout(laptop, phone) != nil {
		t.Error("absent although it was there a moment ago")
	}
	for _, d := range []time.Duration{3 * day, 6 * day} {
		set(d)
		laptop = startAgain(t, laptop)
		if staleAbout(laptop, phone) != nil || staleAbout(laptop, tablet) != nil {
			t.Errorf("absent after %v", d)
		}
	}
	set(8 * day)
	limit := right.Add(time.Hour)
	for _, d := range []*tnode{phone, tablet} {
		if staleAbout(laptop, d) == nil {
			t.Errorf("the %s is not absent after 8 days", d.Name())
		}
	}
	if seen := deviceStatus(t, laptop, phone).LastSeen; seen.Before(right.Add(-time.Minute)) || seen.After(limit) {
		t.Errorf("last contact %v, the clock was set right at %v", seen, right)
	}
	for _, c := range laptop.ownContacts() {
		if at := time.Unix(0, c.Last); at.After(limit) {
			t.Errorf("the others are told of a contact at %v", at)
		}
	}
}

// TestContactsKeptWithALateClock: a small server without a battery clock starts
// in the past, until the network gives it the time. It does not take the devices
// that it saw the day before for absent since then.
func TestContactsKeptWithALateClock(t *testing.T) {
	const day = 24 * time.Hour
	var ahead atomic.Int64
	hub, phone := newTestNodeWith(t, "hub", clockOf(&ahead)), newTestNode(t, "phone")
	both(t, hub, phone)
	awaitLink(t, hub, phone)
	phone.Stop()
	waitFor(t, "the phone gone", 20*time.Second, func() bool { return !hub.Model().Connected(phone.ID()) })
	seen := deviceStatus(t, hub, phone).LastSeen

	hub.Stop()
	ahead.Store(int64(-10_000 * day))
	hub = startAgain(t, hub)
	if d := deviceStatus(t, hub, phone); d.LastSeen.After(hub.now()) || staleAbout(hub, phone) != nil {
		t.Errorf("with a late clock: %+v, absent %v", d, staleAbout(hub, phone))
	}
	hub.saveState()
	ahead.Store(int64(day))
	if d := deviceStatus(t, hub, phone); !d.LastSeen.Equal(seen) || staleAbout(hub, phone) != nil {
		t.Errorf("once it has the time: seen %v, %v before; absent %v", d.LastSeen, seen, staleAbout(hub, phone))
	}
}

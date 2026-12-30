package pairing

import (
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// A compromised member revokes devices it invented. The others do not keep
// them all, still describe every member and every device really removed, and
// never state an invented one again.
func TestFloodOfRevocations(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	evil, c, gone := newID(t), newID(t), newID(t)
	b := newMember(t, now, evil, c, gone)
	for _, d := range []*identity.Identity{evil, c, gone} {
		b.receive(announce(t, b.id, d, pb.TrustLevel_TRUSTED, now))
	}
	b.revoke(gone.ID)
	var flood []*Statement
	for i := range MaxStatements + 50 {
		var invented identity.DeviceID
		invented[0], invented[1], invented[2] = 1, byte(i>>8), byte(i)
		flood = append(flood, mustRevoke(t, evil, invented, now.Add(time.Hour)))
	}
	b.receive(flood...)
	if kept := len(b.statements()); kept > 300 {
		t.Errorf("%d statements kept", kept)
	}
	n := newMember(t, now, b.id)
	n.receive(b.statements()...)
	if !n.trust[c.ID] || !n.trust[evil.ID] || !n.g.Revoked(gone.ID) {
		t.Errorf("a newcomer knows c %v, evil %v, the removed device revoked %v", n.trust[c.ID], n.trust[evil.ID], n.g.Revoked(gone.ID))
	}
	b.now = now.Add(2 * time.Hour)
	if made := b.revoke(evil.ID); len(made) != 1 {
		t.Errorf("%d statements to remove one device: invented ones were taken over", len(made))
	}
	// The ones it really revoked before that are not lost in the crowd, even
	// one that was added by hand and never connected.
	d, manual := newMember(t, now, evil, c), newID(t).ID
	d.trust[manual] = true
	d.receive(announce(t, evil, c, pb.TrustLevel_TRUSTED, now))
	d.receive(append(flood, mustRevoke(t, evil, c.ID, now.Add(2*time.Hour)), mustRevoke(t, evil, manual, now.Add(2*time.Hour)))...)
	if !d.g.Revoked(c.ID) || !d.g.Revoked(manual) {
		t.Errorf("the flood hides the revocation of a member: revoked %v, added by hand %v", d.g.Revoked(c.ID), d.g.Revoked(manual))
	}
}

// Most devices of a group were removed. A list that is too short to say it all
// still names every member, whether its number or its size is bounded.
func TestRevokedDevicesLeaveRoomForTheMembers(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := newMember(t, now)
	var members []identity.DeviceID
	for i := range 20 {
		d := newID(t)
		b.receive(announce(t, b.id, d, pb.TrustLevel_TRUSTED, now))
		if i < 15 {
			b.revoke(d.ID)
		} else {
			members = append(members, d.ID)
		}
	}
	short, size := b.g.StatementsMax(20, 0), 0
	for _, ss := range short {
		size += proto.Size(ss)
	}
	for _, list := range [][]*pb.SignedStatement{short, b.g.StatementsMax(MaxStatements, size)} {
		named := map[identity.DeviceID]bool{}
		for _, ss := range list {
			st, err := Decode(ss)
			if err != nil {
				t.Fatal(err)
			}
			named[st.Subject] = named[st.Subject] || st.IsAnnounce()
		}
		left := slices.DeleteFunc(slices.Clone(members), func(id identity.DeviceID) bool { return named[id] })
		if len(left) > 0 {
			t.Errorf("%d members out of %d are missing from a list of %d statements", len(left), len(members), len(list))
		}
	}
}

// A member that comes back holds a device revoked. Meanwhile it was paired
// again, and the issuer of the revocation removed: every announcement still
// names the revocation, whoever signs it, and the member follows.
func TestLiftedRevocationStaysNamed(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	old, x := newID(t), newID(t)
	b := newMember(t, now, old, x)
	c := newMember(t, now, old, x, b.id)
	annOld, annX := announce(t, b.id, old, pb.TrustLevel_TRUSTED, now), announce(t, b.id, x, pb.TrustLevel_TRUSTED, now)
	revX := mustRevoke(t, old, x.ID, now)
	for _, m := range []*member{b, c} {
		m.receive(annOld, annX)
		m.receive(revX)
	}
	info := AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED}
	b.g.Record(b.must(b.g.Announce(b.id, info, now)))
	b.now = now.Add(time.Hour)
	b.revoke(old.ID)
	for range 3 { // however often it is signed again
		st := b.must(b.g.Refresh(b.id, info, b.now, true))
		if st == nil {
			st = b.must(b.g.Announce(b.id, info, b.now))
		}
		b.g.Record(st)
	}
	c.receive(b.statements()...)
	if len(c.takeOver()) != 0 || c.g.Revoked(x.ID) {
		t.Fatal("the member that was away removes x again")
	}
}

// Up to 0.14.4, a revocation taken over from a removed device names the one it
// repeats among those it replaces. It says nothing new: a device brought back
// since stays in the group.
func TestTakeoverOfAnEarlierVersion(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	old, x, q := newID(t), newID(t), newID(t)
	b := newMember(t, now, old, x, q)
	c := newMember(t, now, old, x, q, b.id)
	revX := mustRevoke(t, old, x.ID, now)
	for _, m := range []*member{b, c} {
		m.receive(announce(t, b.id, x, pb.TrustLevel_TRUSTED, now))
		m.receive(revX)
	}
	b.g.Record(b.must(b.g.Announce(b.id, AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED}, now)))
	takeover := b.must(Revoke(q, x.ID, now.Add(time.Hour), [][]byte{revX.Hash[:]}))
	if len(takeover.Body.Restates) != 0 {
		t.Fatal("not of the form of the earlier version")
	}
	c.now = now.Add(time.Hour)
	c.receive(append(b.statements(), mustRevoke(t, q, old.ID, c.now), takeover)...)
	if c.g.Revoked(x.ID) {
		t.Fatal("x is out again")
	}
}

// Statements signed by a clock that was ahead are signed again once it is
// right: a member of an older version refused them.
func TestStatementsDatedAheadSignedAgain(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	x, y := newID(t), newID(t)
	b := newMember(t, now.Add(48*time.Hour), x, y)
	b.receive(announce(t, b.id, x, pb.TrustLevel_TRUSTED, now))
	first := b.revoke(x.ID)[0]
	info := AnnounceInfo{Keys: KeysOf(y), Trust: pb.TrustLevel_TRUSTED}
	b.g.Record(b.must(b.g.Announce(b.id, info, b.now)))
	if st := b.must(b.g.Refresh(b.id, info, b.now, false)); st != nil || len(b.takeOver()) != 0 {
		t.Fatal("signed again while the clock is still ahead")
	}

	b.now = now
	again := b.takeOver()
	if len(again) != 1 || again[0].Body.IssuedAt != now.Unix() || !again[0].Names(first.Hash) || !b.g.Revoked(x.ID) {
		t.Fatalf("%d revocations signed again", len(again))
	}
	st := b.must(b.g.Refresh(b.id, info, now, false))
	if st == nil || st.Body.IssuedAt != now.Unix() {
		t.Fatal("the announcement is not signed again with the right date")
	}
	b.g.Record(st)
	if b.must(b.g.Refresh(b.id, info, now, false)) != nil || len(b.takeOver()) != 0 {
		t.Fatal("signed again for ever")
	}
	// A member that has the first one takes the second, although it is dated
	// earlier.
	c := newMember(t, now, b.id, x)
	c.receive(announce(t, b.id, x, pb.TrustLevel_TRUSTED, now))
	c.receive(first)
	if v := c.receive(again[0]); v[again[0]] != Accepted || !c.g.Revoked(x.ID) {
		t.Fatalf("the second one: %v", v[again[0]])
	}
}

// Two members announced each other after the device that had paired both was
// removed. One that comes back and knows neither cannot verify them: a member
// it knows sees that in how it describes the group, and announces them.
func TestMembersNobodyCanVerify(t *testing.T) {
	c := newClan(t, "A", "R", "C", "x", "y")
	// R is away. A pairs x and y, then is removed by C; x and y are the
	// first to announce each other again.
	c.now = c.now.Add(time.Hour)
	c.pair("A", "x", true)
	c.pair("A", "y", true)
	for range 3 {
		c.meet(c.dev("A"), c.dev("C"))
		c.meet(c.dev("x"), c.dev("y"))
		c.meet(c.dev("x"), c.dev("C"))
		c.meet(c.dev("y"), c.dev("C"))
	}
	c.now = c.now.Add(time.Hour)
	c.revoke("C", "A")
	x, y := c.dev("x"), c.dev("y")
	for _, p := range [][2]*relative{{x, y}, {y, x}} {
		st, err := p[0].g.Announce(p[0].id, AnnounceInfo{Keys: KeysOf(p[1].id), Trust: pb.TrustLevel_TRUSTED}, c.now)
		if err != nil {
			t.Fatal(err)
		}
		p[0].g.Record(st)
	}
	c.meet(x, y)
	c.meet(x, c.dev("C"))
	c.meet(y, c.dev("C"))
	for range 2 {
		c.meet(c.dev("C"), c.dev("R"))
	}
	r := c.dev("R")
	if !r.known[x.id.ID] || !r.known[y.id.ID] || !r.g.Revoked(c.dev("A").id.ID) {
		t.Fatalf("the device that was away knows x %v, y %v\n%s", r.known[x.id.ID], r.known[y.id.ID], c)
	}
}

// Two halves of a group each removed a device of the other one, unaware of it,
// and a new device was paired on both sides. One half cannot verify what the
// other says, whose word comes from a device that it does not know: the new
// device sees that in how it describes the group, and vouches for that device.
func TestDeviceBetweenTwoHalves(t *testing.T) {
	c := newClan(t, "A", "B", "C", "d", "e")
	c.pair("A", "e", true)
	c.revoke("e", "C")
	c.meet(c.dev("A"), c.dev("e"))
	c.pair("B", "d", true)
	c.revoke("C", "A")
	c.meet(c.dev("B"), c.dev("C"))
	c.pair("A", "d", true)
	c.gossip(false)
	c.agree()
	for _, name := range []string{"B", "d"} {
		if out := c.out(name); out != "AC" {
			t.Fatalf("%s holds %q revoked, want AC\n%s", name, out, c)
		}
	}
}

// What a statement may hold, and what an announcement leaves out to fit.
func TestStatementBounds(t *testing.T) {
	a, x := newID(t), newID(t)
	body := func(change func(*pb.StatementBody)) *pb.SignedStatement {
		var b pb.StatementBody
		if err := proto.Unmarshal(mustRevoke(t, a, x.ID, time.Unix(1_700_000_000, 0)).Signed.Body, &b); err != nil {
			t.Fatal(err)
		}
		change(&b)
		raw, err := proto.Marshal(&b)
		if err != nil {
			t.Fatal(err)
		}
		return &pb.SignedStatement{Body: raw}
	}
	hashes := func(n, size int) [][]byte { return slices.Repeat([][]byte{make([]byte, size)}, n) }
	for name, tc := range map[string]struct {
		change func(*pb.StatementBody)
		ok     bool
	}{
		"plain":                  {func(b *pb.StatementBody) {}, true},
		"clock never set":        {func(b *pb.StatementBody) { b.IssuedAt = 12 }, true},
		"before 1970":            {func(b *pb.StatementBody) { b.IssuedAt = -1 }, false},
		"end of 9999":            {func(b *pb.StatementBody) { b.IssuedAt = 253402300799 }, true},
		"year 10000":             {func(b *pb.StatementBody) { b.IssuedAt = 253402300800 }, false},
		"64 repeated":            {func(b *pb.StatementBody) { b.Restates = hashes(64, 32) }, true},
		"65 repeated":            {func(b *pb.StatementBody) { b.Restates = hashes(65, 32) }, false},
		"short hash":             {func(b *pb.StatementBody) { b.Restates = hashes(1, 31) }, false},
		"port given by name":     {func(b *pb.StatementBody) { b.Addresses = []string{"hub.example.net:https"} }, true},
		"address without port":   {func(b *pb.StatementBody) { b.Addresses = []string{"hub.example.net"} }, false},
		"address without a host": {func(b *pb.StatementBody) { b.Addresses = []string{":22000"} }, false},
	} {
		st, err := Decode(body(tc.change))
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil {
			if _, err := st.IssuedAt().UTC().MarshalJSON(); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}

	host := strings.Repeat("h", 240)
	info := AnnounceInfo{Keys: KeysOf(x), Name: strings.Repeat("n", 300), Trust: pb.TrustLevel_TRUSTED,
		Addresses:  append([]string{"no port"}, slices.Repeat([]string{host + ":22000"}, 20)...),
		Supersedes: hashes(64, 32), Restates: hashes(64, 32)}
	st, err := Announce(a, info, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatalf("an announcement that says too much is not signed: %v", err)
	}
	if n := len(st.Body.Addresses); n < 5 || n > 8 || st.Body.Addresses[0] != host+":22000" || len(st.Body.Restates) != 64 {
		t.Fatalf("%d addresses kept, %d revocations", n, len(st.Body.Restates))
	}
}

// A device was brought back by a member that it holds revoked: it cannot
// verify its own return, and takes itself for revoked. A member that knows
// better sees that in how the device describes the group, and vouches for it.
func TestReturnThatTheDeviceCannotVerify(t *testing.T) {
	c := newClan(t, "A", "C", "D", "E")
	a, m, d := c.dev("A"), c.dev("C"), c.dev("D")
	c.receive(d, c.dev("E"), c.revoke("E", "A")...) // D alone hears of it
	gone := c.revoke("C", "D")
	c.receive(d, m, gone...)
	c.receive(a, m, gone...)
	// D is paired again on A, but its own part of the pairing fails.
	back, err := a.g.Announce(a.id, AnnounceInfo{Keys: KeysOf(d.id), Name: "D", Trust: pb.TrustLevel_TRUSTED}, c.now)
	if err != nil {
		t.Fatal(err)
	}
	a.g.Record(back)
	a.knows(d.id.ID, true)
	c.meet(a, m)
	for range 2 {
		c.meet(m, d)
	}
	if !m.known[d.id.ID] || d.g.Revoked(d.id.ID) {
		t.Fatalf("C holds D as a member: %v; D takes itself for revoked: %v\n%s", m.known[d.id.ID], d.g.Revoked(d.id.ID), c)
	}
}

// A member paired a node again, then was removed before the others heard of
// that, or had been removed and did not know it yet. No other member accepted
// the pairing: the untrusted node that did follows them.
func TestNodeForgetsAPairingNobodyAccepted(t *testing.T) {
	follows := func(t *testing.T, c *clan, from string) {
		t.Helper()
		v, u := c.dev("V"), c.dev("U").id.ID
		if _, ok := v.known[u]; !ok {
			t.Fatalf("setup: the node did not hear of the pairing\n%s", c)
		}
		c.meet(c.dev(from), v)
		if _, ok := v.known[u]; ok || !v.g.Revoked(u) {
			t.Fatalf("the node still syncs with a device that no member knows\n%s", c)
		}
	}
	t.Run("removed since", func(t *testing.T) {
		c := newClan(t, "A", "B", "C", "V", "U")
		c.receive(c.dev("B"), c.dev("C"), c.revoke("C", "U")...)
		c.now = c.now.Add(time.Hour)
		c.pair("B", "U", false)
		c.meet(c.dev("B"), c.dev("V"))
		c.receive(c.dev("C"), c.dev("A"), c.revoke("A", "B")...)
		follows(t, c, "C")
	})
	t.Run("removed before", func(t *testing.T) {
		c := newClan(t, "A", "B", "V", "U")
		c.receive(c.dev("B"), c.dev("A"), c.revoke("A", "U")...)
		c.revoke("B", "A") // B takes the revocation of U over
		c.now = c.now.Add(time.Hour)
		c.pair("A", "U", false)
		c.meet(c.dev("A"), c.dev("V"))
		follows(t, c, "B")
	})
}

// The node gave up what a device had revoked, while it held that device out.
// The device was in for the others all along: once the node agrees, what it
// revoked counts as before.
func TestNodeHearsAgainOfARevocation(t *testing.T) {
	c := newClan(t, "A", "B", "C", "V", "U")
	a, b, m, v, u := c.dev("A"), c.dev("B"), c.dev("C"), c.dev("V"), c.dev("U").id.ID
	gone := c.revoke("C", "U")
	c.receive(v, m, gone...)
	c.receive(a, m, gone...)
	c.revoke("A", "B")
	c.revoke("B", "C") // B does not know yet that it was removed
	c.meet(b, v)
	if _, ok := v.known[u]; !ok || !v.g.Revoked(m.id.ID) {
		t.Fatalf("setup: the node does not follow B\n%s", c)
	}
	c.meet(a, v)
	if _, ok := v.known[u]; ok || !v.g.Revoked(u) || v.g.Revoked(m.id.ID) {
		t.Fatalf("the node does not follow A\n%s", c)
	}
}

// Members that removed each other contradict each other for good. The
// untrusted node that they all reach changes sides a few times, not at every
// session for ever.
func TestNodeBetweenMembersThatDisagree(t *testing.T) {
	for range 15 { // whether it goes on for ever depends on the devices' keys
		c := newClan(t, "A", "B", "C", "D", "E", "U")
		meet := func(a, b string) bool { return c.meet(c.dev(a), c.dev(b)) }
		c.revoke("E", "A")
		c.revoke("B", "E")
		c.revoke("B", "C")
		meet("A", "U")
		meet("D", "E")
		c.revoke("B", "D")
		meet("D", "C")
		meet("U", "A")
		c.revoke("E", "C")
		meet("A", "U")
		meet("U", "E")
		c.revoke("A", "B")
		for round := 0; ; round++ {
			moved := false
			for _, name := range []string{"A", "D", "B"} {
				moved = meet(name, "U") || moved
			}
			if !moved {
				break
			}
			if round == 40 {
				t.Fatalf("the node never settles\n%s", c)
			}
		}
	}
}

// TestAnnouncementTheNodeWouldRefuse: C does not know yet that B removed it. It
// pairs d, removes E, and the untrusted node hears of that first. A and B know
// neither d nor the removal of E: an announcement of E by either would not
// override it, and the node would refuse it. They do not go on signing one in
// turn at each session.
func TestAnnouncementTheNodeWouldRefuse(t *testing.T) {
	c := newClan(t, "A", "B", "C", "E", "U", "d")
	c.revoke("B", "C")
	c.pair("C", "d", true)
	c.revoke("C", "E")
	c.meet(c.dev("U"), c.dev("C"))
	c.gossip(false)
	if got := c.out("U"); got != "CE" {
		t.Fatalf("the node holds %q out, want C and E", got)
	}
}

// TestNodeFollowsAMemberThatNeverKnewTheOther: C and d removed each other. B
// never heard of d, which was paired by a device that B had removed: it cannot
// verify the removal of C, and does not count it. The untrusted node knows both
// removals, and follows B, the only member it has left: no announcement of C
// would ever name that removal, and C would stay out there for good.
func TestNodeFollowsAMemberThatNeverKnewTheOther(t *testing.T) {
	for _, backwards := range []bool{false, true} {
		c := newClan(t, "A", "B", "C", "U", "d")
		c.pair("A", "d", true)
		c.meet(c.dev("C"), c.dev("A"))
		c.revoke("d", "C")
		c.revoke("B", "A")
		c.meet(c.dev("C"), c.dev("U"))
		c.meet(c.dev("d"), c.dev("U"))
		c.revoke("C", "d")
		c.gossip(backwards)
		if !linked(c.dev("C"), c.dev("U")) || !linked(c.dev("B"), c.dev("C")) {
			t.Errorf("backwards %v: C is a member for B, and the node refuses it\n%s", backwards, c)
		}
	}
}

// TestNodeAwayWhileTheGroupGrew: an untrusted node that A paired was off while A
// paired b, which paired d. Each device announced the others again: nothing in
// what A has leads back to A any more. The node, whose list holds nothing but
// its own announcement, learns the new members from A all the same.
func TestNodeAwayWhileTheGroupGrew(t *testing.T) {
	c := newClan(t, "A", "U", "b", "d")
	c.now = c.now.Add(time.Hour)
	c.pair("A", "b", true)
	c.now = c.now.Add(time.Hour)
	c.pair("b", "d", true)
	for _, pair := range []string{"bd", "Ab", "Ad"} {
		c.meet(c.dev(pair[:1]), c.dev(pair[1:]))
	}
	c.gossip(false)
	for _, name := range []string{"b", "d"} {
		if !linked(c.dev("U"), c.dev(name)) {
			t.Errorf("the node does not accept %s, a member\n%s", name, c)
		}
	}
}

// TestNodeAndTheAnswerToALiftedRevocation: A removed B and paired it again. B
// then removed A, told the untrusted node alone, and was removed by C. For C,
// which holds the removal of B by A as lifted, B answered nothing: A is a
// member, and the node has to follow.
func TestNodeAndTheAnswerToALiftedRevocation(t *testing.T) {
	for _, backwards := range []bool{false, true} {
		c := newClan(t, "A", "B", "C", "U")
		c.revoke("A", "B")
		c.now = c.now.Add(time.Hour)
		c.pair("A", "B", true)
		c.meet(c.dev("A"), c.dev("C"))
		c.now = c.now.Add(time.Hour)
		c.revoke("B", "A")
		c.meet(c.dev("U"), c.dev("B"))
		c.now = c.now.Add(time.Hour)
		c.revoke("C", "B")
		c.gossip(backwards)
		if !linked(c.dev("A"), c.dev("C")) || !linked(c.dev("A"), c.dev("U")) {
			t.Errorf("backwards %v: A is a member for C, and the node refuses it\n%s", backwards, c)
		}
	}
}

// TestRemovedDeviceFollowsTheMembers: C, that A removed and that B paired
// without knowing it, brought D back, and D removed B, which is told. For A,
// both C and D are out. B signs nothing as long as it holds itself removed:
// nobody would name that removal, and B would stay mute for good.
func TestRemovedDeviceFollowsTheMembers(t *testing.T) {
	c := newClan(t, "A", "B", "C", "D")
	c.revoke("B", "C")
	c.now = c.now.Add(time.Hour)
	c.revoke("A", "D")
	c.revoke("A", "C")
	c.now = c.now.Add(time.Hour)
	c.pair("B", "C", true)
	c.meet(c.dev("C"), c.dev("D"))
	c.dev("C").g.Record(c.dev("A").g.Revocations(c.dev("D").id.ID)[0])
	c.now = c.now.Add(time.Hour)
	c.pair("C", "D", true)
	c.meet(c.dev("B"), c.dev("C"))
	told := c.revoke("D", "B")
	c.receive(c.dev("B"), c.dev("C"), told...)
	if !c.dev("B").g.Revoked(c.dev("B").id.ID) {
		t.Fatalf("B was not told that it is out\n%s", c)
	}
	c.gossip(false)
	if b := c.dev("B"); b.g.Revoked(b.id.ID) || !linked(b, c.dev("A")) {
		t.Errorf("B is a member for A, and holds itself removed\n%s", c)
	}
	c.agree()
}

// TestRemovedDeviceJoinsAnotherGroup: A removed C, which was told, and x, of
// another group, pairs it. Nobody there will ever name that revocation, nor
// knows the devices of the former group: C is a member like the others.
func TestRemovedDeviceJoinsAnotherGroup(t *testing.T) {
	c := newClan(t, "A", "B", "C", "x", "y")
	c.pair("x", "y", true)
	c.gossip(false)
	c.receive(c.dev("C"), c.dev("B"), c.revoke("A", "C")...)
	if out := c.out("C"); out != "C" {
		t.Fatalf("C holds %q revoked, want itself\n%s", out, c)
	}
	c.pair("x", "C", true)
	c.gossip(false)
	for name, want := range map[string]string{"C": "xy", "x": "Cy", "y": "Cx", "A": "B", "B": "A"} {
		var got string
		for _, o := range c.devs {
			if _, known := c.dev(name).known[o.id.ID]; known {
				got += o.name
			}
		}
		if got != want {
			t.Errorf("%s knows %q, want %q", name, got, want)
		}
	}
	if out := c.out("C"); out != "" {
		t.Errorf("C holds %q revoked in its new group", out)
	}
	c.revoke("C", "y")
	c.gossip(false)
	if out := c.out("x"); out != "y" {
		t.Errorf("C removed y: x holds %q revoked", out)
	}
	if t.Failed() {
		t.Log(c)
	}
}

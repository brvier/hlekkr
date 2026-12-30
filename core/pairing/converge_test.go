package pairing

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// clan is a group of devices that meet only when the test says so. Each has
// its own registry, and does around it what a node does: it remembers whom
// it knows, with what trust, and states again what it has to.
type clan struct {
	t    testing.TB
	now  time.Time
	devs []*relative
	log  []string
}

type relative struct {
	name string
	id   *identity.Identity
	g    *Group
	// known devices, with their trust. seen: those that were known once.
	known trustMap
	seen  map[identity.DeviceID]bool
}

// untrusted tells the names that stand for untrusted nodes.
func untrusted(name string) bool { return name == "U" || name == "V" }

// newClan returns devices, the first of which paired the others: all know
// each other. A name in lower case is a device that nobody paired yet.
func newClan(t testing.TB, names ...string) *clan {
	t.Helper()
	c := &clan{t: t, now: time.Unix(1_700_000_000, 0)}
	for _, name := range names {
		d := &relative{name: name, id: newID(t), known: trustMap{}, seen: map[identity.DeviceID]bool{}}
		d.g = NewGroup(KeysOf(d.id))
		c.devs = append(c.devs, d)
	}
	for _, name := range names[1:] {
		if name == strings.ToUpper(name) {
			c.pair(names[0], name, !untrusted(name))
		}
	}
	c.gossip(false)
	c.log = nil
	return c
}

// clone copies a clan, for another run from the same start: the statements
// it holds are not signed or verified again.
func (c *clan) clone(t testing.TB) *clan {
	n := &clan{t: t, now: c.now, log: slices.Clone(c.log)}
	for _, d := range c.devs {
		o := &relative{name: d.name, id: d.id, g: NewGroup(KeysOf(d.id)), known: maps.Clone(d.known), seen: maps.Clone(d.seen)}
		for _, k := range d.g.keys {
			o.g.AddKeys(k)
		}
		for _, st := range d.statements() {
			o.g.Record(st)
		}
		n.devs = append(n.devs, o)
	}
	return n
}

func (c *clan) logf(format string, args ...any) { c.log = append(c.log, fmt.Sprintf(format, args...)) }

func (c *clan) dev(name string) *relative {
	c.t.Helper()
	i := slices.IndexFunc(c.devs, func(d *relative) bool { return d.name == name })
	if i < 0 {
		c.t.Fatalf("no device %s", name)
	}
	return c.devs[i]
}

func (d *relative) knows(id identity.DeviceID, trusted bool) {
	d.known[id], d.seen[id] = trusted, true
}

func (d *relative) isNode() bool {
	st := d.g.Announcement(d.id.ID)
	return st != nil && st.Body.Trust == pb.TrustLevel_UNTRUSTED
}

func (d *relative) statements() []*Statement {
	revokes, announces := d.g.all()
	return append(revokes, announces...)
}

// settle states again what d has to. own: a device is being paired there.
func (c *clan) settle(d *relative, own bool, contested, unverifiable []identity.DeviceID) []*Statement {
	c.t.Helper()
	d.g.SetTrust(d.known.fn)
	if d.isNode() || d.g.Revoked(d.id.ID) {
		return nil
	}
	made, err := d.g.Second(d.id, contested, c.now)
	if err != nil {
		c.t.Fatal(err)
	}
	taken, err := d.g.TakeOver(d.id, identity.DeviceID{}, c.now)
	if err != nil {
		c.t.Fatal(err)
	}
	made = append(made, taken...)
	for _, o := range c.devs {
		trusted, ok := d.known[o.id.ID]
		if !ok {
			continue
		}
		st, err := d.g.Refresh(d.id, AnnounceInfo{Keys: KeysOf(o.id), Name: o.name, Trust: level(trusted)}, c.now,
			own || slices.Contains(unverifiable, o.id.ID))
		if err != nil {
			c.t.Fatal(err)
		}
		if st != nil {
			d.g.Record(st)
			made = append(made, st)
		}
	}
	return made
}

func level(trusted bool) pb.TrustLevel {
	if trusted {
		return pb.TrustLevel_TRUSTED
	}
	return pb.TrustLevel_UNTRUSTED
}

// receive has d process statements from a device, and reports whether it
// learned something.
func (c *clan) receive(d, from *relative, sts ...*Statement) bool {
	c.t.Helper()
	return c.take(d, from, false, sts)
}

// described is receive for the list by which a device describes the group.
func (c *clan) described(d, from *relative, list []*Statement) bool {
	c.t.Helper()
	return c.take(d, from, true, list)
}

func (c *clan) take(d, from *relative, list bool, sts []*Statement) bool {
	c.t.Helper()
	wasOut := d.g.Revoked(d.id.ID)
	b := d.g.Receive(from.id.ID, sts, d.known.fn, c.now)
	if wasOut && !d.g.Revoked(d.id.ID) {
		clear(d.seen) // it joins the group again
	}
	for id := range b.Returned {
		if trusted, ok := d.known[id]; ok && level(trusted) != d.g.Announcement(id).Body.Trust {
			delete(d.known, id)
			delete(d.seen, id)
		}
	}
	for _, o := range c.devs {
		id := o.id.ID
		if d.g.Revoked(id) {
			delete(d.known, id)
			delete(d.seen, id)
		} else if st := d.g.Announcement(id); st != nil && id != d.id.ID && !d.seen[id] {
			d.knows(id, st.Body.Trust == pb.TrustLevel_TRUSTED)
		}
	}
	var unverifiable []identity.DeviceID
	if list {
		unverifiable = d.g.Unverifiable(from.id.ID, sts)
	}
	return len(c.settle(d, false, b.Contested, unverifiable)) > 0 || len(b.Accepted) > 0
}

// heardOf tells whether the group of the device ever had the given one.
func (d *relative) heardOf(id identity.DeviceID) bool {
	_, known := d.known[id]
	return known || d.g.Announcement(id) != nil || len(d.g.Revocations(id)) > 0
}

// pair is an explicit pairing of dev on a member.
func (c *clan) pair(member, dev string, trusted bool) {
	c.t.Helper()
	c.logf("%s pairs %s, trusted %v", member, dev, trusted)
	m, d := c.dev(member), c.dev(dev)
	if m.g.Revoked(m.id.ID) && !m.heardOf(d.id.ID) {
		return // a removed device brings no newcomer in
	}
	for _, p := range [][2]*relative{{m, d}, {d, m}} {
		by, whom := p[0], p[1]
		by.g.AddKeys(KeysOf(whom.id))
		if by == d && d.g.Revoked(d.id.ID) {
			if devices := d.g.OtherGroup(m.id.ID, d.g.HeardFrom(KeysOf(m.id), m.statements(), c.now)); devices != nil {
				d.g.Leave()
				maps.DeleteFunc(d.known, func(id identity.DeviceID, _ bool) bool { return !devices[id] })
				maps.DeleteFunc(d.seen, func(id identity.DeviceID, _ bool) bool { _, listed := d.known[id]; return !listed })
			}
		}
		if told := by.g.Unheard(whom.id.ID, whom.g.Removal(whom.id.ID)); len(told) > 0 {
			c.receive(by, whom, told...)
		}
		if by == d && !trusted {
			// A node signs nothing: it forgets what it holds against the member.
			delete(by.g.revokes, whom.id.ID)
			by.knows(whom.id.ID, true)
			continue
		}
		st, err := by.g.Announce(by.id, AnnounceInfo{Keys: KeysOf(whom.id), Name: whom.name, Trust: level(by == d || trusted)}, c.now)
		if err != nil {
			c.t.Fatal(err)
		}
		by.g.Record(st)
		by.knows(whom.id.ID, by == d || trusted)
		c.settle(by, by == m, nil, nil)
	}
	c.described(d, m, m.statements())
}

// revoke is a removal asked for on a device. It returns what is sent.
func (c *clan) revoke(by, dev string) []*Statement {
	c.t.Helper()
	c.logf("%s revokes %s", by, dev)
	d, id := c.dev(by), c.dev(dev).id.ID
	if d.isNode() {
		return nil
	}
	if d.g.Revoked(d.id.ID) && !slices.ContainsFunc(d.g.Revocations(d.id.ID), func(r *Statement) bool { return r.Issuer == id }) {
		delete(d.known, id)
		return nil
	}
	made, err := d.g.TakeOver(d.id, id, c.now)
	if err != nil {
		c.t.Fatal(err)
	}
	st, err := d.g.Revoke(d.id, id, c.now)
	if err != nil {
		c.t.Fatal(err)
	}
	d.g.Record(st)
	delete(d.known, id)
	delete(d.seen, id)
	return append(append(made, st), c.settle(d, false, nil, nil)...)
}

// linked: a session between the two devices is possible.
func linked(a, b *relative) bool {
	_, ab := a.known[b.id.ID]
	_, ba := b.known[a.id.ID]
	return a != b && ab && ba && !a.g.Revoked(b.id.ID) && !b.g.Revoked(a.id.ID)
}

// meet is what a session between two devices does with statements.
func (c *clan) meet(a, b *relative) bool {
	c.t.Helper()
	if !linked(a, b) {
		return false
	}
	moved := len(c.settle(a, false, nil, nil))+len(c.settle(b, false, nil, nil)) > 0
	fromA, fromB := a.statements(), b.statements()
	moved = c.described(b, a, fromA) || moved
	return c.described(a, b, fromB) || moved
}

// gossip has the devices meet until nothing moves any more.
func (c *clan) gossip(backwards bool) {
	c.t.Helper()
	devs := slices.Clone(c.devs)
	if backwards {
		slices.Reverse(devs)
	}
	for round := 0; ; round++ {
		moved := false
		for i, a := range devs {
			for _, b := range devs[i+1:] {
				moved = c.meet(a, b) || moved
			}
		}
		if !moved {
			return
		}
		if round == 40 {
			c.t.Fatalf("the group never settles\n%s", c)
		}
	}
}

func (c *clan) String() string {
	var b strings.Builder
	fmt.Fprintln(&b, strings.Join(c.log, "\n"))
	name := func(id identity.DeviceID) string {
		for _, d := range c.devs {
			if d.id.ID == id {
				return d.name
			}
		}
		return id.Short()
	}
	for _, d := range c.devs {
		fmt.Fprintf(&b, "%s knows", d.name)
		for _, o := range c.devs {
			if trusted, ok := d.known[o.id.ID]; ok {
				fmt.Fprintf(&b, " %s(%v)", o.name, trusted)
			}
		}
		fmt.Fprintln(&b)
		for _, st := range d.statements() {
			kind := "revokes"
			if st.IsAnnounce() {
				kind = "announces"
			}
			fmt.Fprintf(&b, "    %s %s %s %x at %d supersedes %x restates %x\n", name(st.Issuer), kind, name(st.Subject), st.Hash[:2],
				st.Body.IssuedAt-1_700_000_000, short(st.Body.Supersedes), short(st.Body.Restates))
		}
	}
	return b.String()
}

func short(hs [][]byte) (out [][]byte) {
	for _, h := range hs {
		out = append(out, h[:2])
	}
	return out
}

// torn: d is an untrusted node, and the trusted devices it knows do not all
// accept it and each other, or it knows none any more. It signs nothing that
// could bring them together, and cannot agree with all of them.
func (c *clan) torn(d *relative) bool {
	if d.isNode() && !slices.Contains(slices.Collect(maps.Values(d.known)), true) {
		return true
	}
	members := []*relative{d}
	for _, o := range c.devs {
		if d.known[o.id.ID] {
			members = append(members, o)
		}
	}
	for i, a := range members {
		if slices.ContainsFunc(members[i+1:], func(b *relative) bool { return !linked(a, b) }) {
			return d.isNode()
		}
	}
	return false
}

// agree checks that the devices that accept each other have the same members.
// Two untrusted nodes have nothing to agree on: each follows the members.
func (c *clan) agree() {
	c.t.Helper()
	for i, a := range c.devs {
		for _, b := range c.devs[i+1:] {
			if !linked(a, b) || c.torn(a) || c.torn(b) || (a.isNode() && b.isNode()) {
				continue
			}
			for _, d := range c.devs {
				if d == a || d == b {
					continue
				}
				_, ka := a.known[d.id.ID]
				_, kb := b.known[d.id.ID]
				if ka != kb {
					c.t.Fatalf("about %s: %s knows it %v, holds it revoked %v; %s knows it %v, holds it revoked %v\n%s", d.name,
						a.name, ka, a.g.Revoked(d.id.ID), b.name, kb, b.g.Revoked(d.id.ID), c)
				}
			}
		}
	}
}

// out returns the devices that a device holds revoked.
func (c *clan) out(name string) string {
	c.t.Helper()
	var out []string
	for _, d := range c.devs {
		if c.dev(name).g.Revoked(d.id.ID) {
			out = append(out, d.name)
		}
	}
	return strings.Join(out, "")
}

// orders returns every way to receive some of n messages one after the
// other.
func orders(n int) [][]int {
	out := [][]int{nil}
	var add func(cur []int)
	add = func(cur []int) {
		for i := range n {
			if !slices.Contains(cur, i) {
				next := append(slices.Clone(cur), i)
				out = append(out, next)
				add(next)
			}
		}
	}
	add(nil)
	return out
}

// Two, three or four devices revoke each other before any of them hears of
// it. The others receive that in every order, some of it or nothing; one of
// them may be an untrusted node, another comes back when everything is over.
// In the end they agree, and nobody is left in the middle: a device revoked
// by one that nobody revoked is out, and one that nobody revoked is in.
func TestEveryOrderOfRevocations(t *testing.T) {
	cases := []struct {
		name      string
		revokes   []string // "AB": A revokes B
		observers []string
		// want: the devices out in the end, when it does not depend on
		// what was heard first. never: those that are not.
		want, never string
	}{
		{"mutual", []string{"AB", "BA"}, []string{"E", "F", "W"}, "AB", "EFW"},
		{"mutual, untrusted node", []string{"AB", "BA"}, []string{"E", "U", "W"}, "AB", "EUW"},
		{"mutual, two untrusted nodes", []string{"AB", "BA"}, []string{"W", "U", "V"}, "AB", "UVW"},
		{"mutual, a third device revokes one", []string{"AB", "BA", "CB"}, []string{"E", "U"}, "", "CEU"},
		{"ring of three", []string{"AB", "BC", "CA"}, []string{"E", "W"}, "", "EW"},
		{"ring of three, untrusted node", []string{"AB", "BC", "CA"}, []string{"E", "U"}, "", "EU"},
		{"chain", []string{"AB", "BC", "CD"}, []string{"E", "U"}, "", "AEU"},
		{"two against one", []string{"AB", "CB", "BA"}, []string{"E", "W"}, "", "CEW"},
	}
	if !testing.Short() {
		cases = append(cases, []struct {
			name        string
			revokes     []string
			observers   []string
			want, never string
		}{
			{"ring of four", []string{"AB", "BC", "CD", "DA"}, []string{"E", "F"}, "", "EF"},
			{"ring of four, untrusted node", []string{"AB", "BC", "CD", "DA"}, []string{"E", "U"}, "", "EU"},
			{"two pairs", []string{"AB", "BA", "CD", "DC"}, []string{"E", "U"}, "ABCD", "EU"},
			{"two pairs, crossed", []string{"AB", "BA", "BC", "CB"}, []string{"E", "F"}, "", "EF"},
		}...)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ways := orders(len(tc.revokes))
			if len(tc.revokes) == 4 {
				// Those that hear everything, or all but one.
				ways = slices.DeleteFunc(ways, func(w []int) bool { return len(w) < 3 })
			}
			runs := 1
			for range tc.observers {
				runs *= len(ways)
			}
			base := newClan(t, append(slices.Clone(tc.observers), devicesOf(tc.revokes)...)...)
			var sent [][]*Statement
			for _, r := range tc.revokes {
				sent = append(sent, base.revoke(r[:1], r[1:]))
			}
			base.now = base.now.Add(time.Hour)
			step := 1
			if len(tc.revokes) == 4 {
				step = 7 // coprime with the number of ways: every way is tried
			}
			for run := 0; run < runs; run += step {
				c := base.clone(t)
				heard := map[int]bool{}
				for i, k := 0, run; i < len(tc.observers); i, k = i+1, k/len(ways) {
					o := c.dev(tc.observers[i])
					way := ways[k%len(ways)]
					c.logf("%s hears %v", o.name, way)
					for _, m := range way {
						c.receive(o, c.dev(tc.revokes[m][:1]), sent[m]...)
						heard[m] = true
					}
				}
				c.gossip(run%2 == 1)
				c.agree()
				for _, o := range tc.observers {
					out := c.out(o)
					// What a revoked device signed and showed to nobody is
					// never heard.
					if tc.want != "" && len(heard) == len(tc.revokes) && out != tc.want {
						t.Fatalf("run %d: %s holds %q revoked, want %q\n%s", run, o, out, tc.want, c)
					}
					if strings.ContainsAny(out, tc.never) {
						t.Fatalf("run %d: %s holds %q revoked, never any of %q\n%s", run, o, out, tc.never, c)
					}
				}
			}
		})
	}
}

func devicesOf(revokes []string) []string {
	set := map[string]bool{}
	for _, r := range revokes {
		set[r[:1]], set[r[1:]] = true, true
	}
	return slices.Sorted(maps.Keys(set))
}

// Random histories: six devices pair, revoke and meet by chance, then all
// meet. Those that accept each other agree.
func TestRandomHistoriesAgree(t *testing.T) {
	seeds := 120
	if testing.Short() {
		seeds = 40
	}
	if n, _ := strconv.Atoi(os.Getenv("GROUP_SEEDS")); n > 0 {
		seeds = n
	}
	for _, names := range [][]string{
		{"A", "B", "C", "D", "E", "F"},
		{"A", "B", "C", "D", "E", "U"},
		{"A", "B", "C", "d", "e", "f"},
		{"A", "B", "C", "U", "V", "d"},
	} {
		t.Run(strings.Join(names, ""), func(t *testing.T) {
			cryptotest.SetGlobalRandom(t, 1) // the hash of a statement settles ties
			base := newClan(t, names...)
			for seed := range seeds {
				r := rand.New(rand.NewPCG(uint64(seed), 7))
				c := base.clone(t)
				c.logf("seed %d", seed)
				pick := func() *relative { return c.devs[r.IntN(len(c.devs))] }
				for range 3 + r.IntN(8) {
					c.now = c.now.Add(time.Duration(r.IntN(100)) * time.Minute)
					a, d := pick(), pick()
					if a == d || a.isNode() || len(a.known) == 0 {
						continue
					}
					if _, known := a.known[d.id.ID]; known {
						c.revoke(a.name, d.name)
					} else if !a.g.Revoked(a.id.ID) {
						c.pair(a.name, d.name, !untrusted(d.name))
					}
					for range r.IntN(6) {
						if x, y := pick(), pick(); linked(x, y) {
							c.logf("  %s meets %s", x.name, y.name)
							c.meet(x, y)
						}
					}
				}
				c.gossip(seed%2 == 1)
				c.agree()
			}
		})
	}
}

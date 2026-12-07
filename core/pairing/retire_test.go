package pairing

import (
	"crypto/rand"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// member is a device with its own registry, which trusts the given devices.
type member struct {
	t     testing.TB
	id    *identity.Identity
	g     *Group
	trust trustMap
	now   time.Time
}

func newMember(t testing.TB, now time.Time, trusted ...*identity.Identity) *member {
	m := &member{t: t, id: newID(t), trust: trustMap{}, now: now}
	m.g = NewGroup(KeysOf(m.id))
	for _, d := range trusted {
		m.g.AddKeys(KeysOf(d))
		m.trust[d.ID] = true
	}
	return m
}

// receive processes a batch the way a node does: revocations first, until
// nothing more is accepted. It returns the verdict of each statement.
func (m *member) receive(batch ...*Statement) map[*Statement]Verdict {
	m.t.Helper()
	out := map[*Statement]Verdict{}
	done := map[*Statement]bool{}
	for progress := true; progress; {
		progress = false
		for _, announces := range []bool{false, true} {
			for _, st := range batch {
				if done[st] || st.IsAnnounce() != announces {
					continue
				}
				out[st] = m.g.Evaluate(st, m.trust.fn, m.now)
				if out[st] == Accepted {
					m.g.Record(st)
					if st.IsAnnounce() && st.Body.Trust == pb.TrustLevel_TRUSTED {
						if _, known := m.trust[st.Subject]; !known {
							m.trust[st.Subject] = true
						}
					} else if !st.IsAnnounce() {
						delete(m.trust, st.Subject)
					}
					done[st], progress = true, true
				}
			}
		}
	}
	return out
}

func (m *member) must(st *Statement, err error) *Statement {
	m.t.Helper()
	if err != nil {
		m.t.Fatal(err)
	}
	return st
}

// revoke revokes a device the way a node does: what the device had revoked
// is taken over first.
func (m *member) revoke(subject identity.DeviceID) []*Statement {
	m.t.Helper()
	made, err := m.g.TakeOver(m.id, subject, m.now)
	if err != nil {
		m.t.Fatal(err)
	}
	st := m.must(m.g.Revoke(m.id, subject, m.now))
	m.g.Record(st)
	delete(m.trust, subject)
	return append(made, st)
}

func (m *member) takeOver() []*Statement {
	m.t.Helper()
	made, err := m.g.TakeOver(m.id, identity.DeviceID{}, m.now)
	if err != nil {
		m.t.Fatal(err)
	}
	return made
}

func (m *member) statements() []*Statement {
	m.t.Helper()
	var out []*Statement
	for _, ss := range m.g.Statements() {
		st, err := Decode(ss)
		if err != nil {
			m.t.Fatal(err)
		}
		out = append(out, st)
	}
	return out
}

// A device revoked by a member that is revoked later stays revoked, also
// for a device that joins afterwards and cannot verify the first
// revocation (docs/CRYPTO.md §4).
func TestRevocationOutlivesItsIssuer(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	a, x := newID(t), newID(t)
	b := newMember(t, now, a, x)
	annA, annX := announce(t, b.id, a, pb.TrustLevel_TRUSTED, now), announce(t, b.id, x, pb.TrustLevel_TRUSTED, now)
	revX := mustRevoke(t, a, x.ID, now.Add(time.Minute))
	b.receive(annA, annX)
	if v := b.receive(revX); v[revX] != Accepted || !b.g.Revoked(x.ID) {
		t.Fatalf("setup: %v", v)
	}

	// b revokes a: it takes the revocation of x over first.
	b.now = now.Add(time.Hour)
	made := b.revoke(a.ID)
	if len(made) != 2 || made[0].Subject != x.ID || !made[0].Names(revX.Hash) || made[1].Subject != a.ID {
		t.Fatalf("revoking the issuer made %d statements", len(made))
	}
	if !b.g.Revoked(x.ID) || !b.g.Revoked(a.ID) {
		t.Fatal("after the issuer was revoked: a device is no longer revoked")
	}
	for _, st := range b.statements() {
		if st.Hash == revX.Hash {
			t.Fatal("the revoked issuer's revocation is still described to peers")
		}
	}

	// A newcomer that trusts b only: it gets what b holds, and the old
	// statements from whoever kept them.
	n := newMember(t, b.now, b.id)
	v := n.receive(append(b.statements(), annA, annX, revX)...)
	if !n.g.Revoked(x.ID) || !n.g.Revoked(a.ID) || n.trust[x.ID] || n.trust[a.ID] {
		t.Fatalf("newcomer: x revoked=%v, a revoked=%v, verdicts %v", n.g.Revoked(x.ID), n.g.Revoked(a.ID), v)
	}
	if v[revX] != UnknownIssuer || v[annX] != Stale {
		t.Fatalf("newcomer: old revocation %v, old announcement %v", v[revX], v[annX])
	}

	// A member that was away holds the old revocation: it deletes it when
	// it learns the rest, and signs nothing itself.
	c := newMember(t, now, a, x, b.id)
	c.receive(annA, annX)
	c.receive(revX)
	c.now = b.now
	c.receive(made...)
	if !c.g.Revoked(x.ID) || len(c.takeOver()) != 0 {
		t.Fatal("member that was away: x not revoked, or taken over twice")
	}
	if got := len(c.statements()); got != 4 {
		t.Fatalf("member that was away holds %d statements, want 4", got)
	}
	// x is paired again on b: the announcement names b's revocation only,
	// and every device accepts it.
	again := b.must(b.g.Announce(b.id, AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED}, b.now))
	b.g.Record(again)
	for name, m := range map[string]*member{"newcomer": n, "member that was away": c} {
		if v := m.receive(again); v[again] != Accepted || m.g.Revoked(x.ID) {
			t.Fatalf("%s: new pairing %v, revoked=%v", name, v[again], m.g.Revoked(x.ID))
		}
	}
	// A member that comes back only now gets everything in one batch.
	d := newMember(t, now, a, x, b.id)
	d.receive(annA, annX)
	d.receive(revX)
	d.now = b.now
	if v := d.receive(b.statements()...); d.g.Revoked(x.ID) || len(d.takeOver()) != 0 {
		t.Fatalf("member that comes back after the new pairing: %v", v)
	}
}

// A revocation that only one member received, by an issuer revoked since by
// a device that did not know it: that member takes it over.
func TestOrphanRevocationTakenOver(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	a, x := newID(t), newID(t)
	b := newMember(t, now, a, x)
	annA, annX := announce(t, b.id, a, pb.TrustLevel_TRUSTED, now), announce(t, b.id, x, pb.TrustLevel_TRUSTED, now)
	b.receive(annA, annX)
	c := newMember(t, now, a, x, b.id)
	revX := mustRevoke(t, a, x.ID, now.Add(time.Minute))
	// One member knew x before, the other learned of x and of its
	// revocation at once and never recorded its announcement.
	c.receive(annA, annX)
	c.receive(revX)
	fresh := newMember(t, now, a, b.id)
	if v := fresh.receive(annA, annX, revX); v[annX] != Stale || !fresh.g.Revoked(x.ID) {
		t.Fatalf("setup: %v", v)
	}

	made := b.revoke(a.ID)
	if len(made) != 1 {
		t.Fatalf("b took over a revocation it does not hold: %d statements", len(made))
	}
	c.receive(made...)
	if !c.g.Revoked(x.ID) {
		t.Fatal("x no longer revoked for the member that held the revocation")
	}
	own := c.takeOver()
	if len(own) != 1 || own[0].Subject != x.ID || !own[0].Names(revX.Hash) || own[0].Issuer != c.id.ID {
		t.Fatalf("takeover: %d statements", len(own))
	}
	if len(c.takeOver()) != 0 {
		t.Fatal("taken over twice")
	}
	fresh.receive(made...)
	if v := fresh.receive(annX); v[annX] != Stale || !fresh.g.Revoked(x.ID) {
		t.Fatalf("x came back on the member that never recorded its announcement: %v", v)
	}
	if own := fresh.takeOver(); len(own) != 1 || !own[0].Names(revX.Hash) {
		t.Fatalf("takeover without an announcement: %d statements", len(own))
	}
	b.trust[c.id.ID] = true
	b.g.AddKeys(KeysOf(c.id))
	if v := b.receive(own...); v[own[0]] != Accepted || !b.g.Revoked(x.ID) {
		t.Fatalf("the takeover does not reach the others: %v", v)
	}

	// A revocation made after a reintroduction is not lost with its issuer
	// because an older, overridden one of a member still stands recorded.
	e, y := newID(t), newID(t)
	m := newMember(t, now, e, y)
	annE, annY := announce(t, m.id, e, pb.TrustLevel_TRUSTED, now), announce(t, m.id, y, pb.TrustLevel_TRUSTED, now)
	m.receive(annE, annY)
	first := m.must(m.g.Revoke(m.id, y.ID, now))
	m.g.Record(first)
	back := m.must(m.g.Announce(m.id, AnnounceInfo{Keys: KeysOf(y), Trust: pb.TrustLevel_TRUSTED}, now.Add(time.Minute)))
	m.g.Record(back)
	revY := mustRevoke(t, e, y.ID, now.Add(2*time.Minute))
	if v := m.receive(revY); v[revY] != Accepted || !m.g.Revoked(y.ID) {
		t.Fatalf("setup: %v", v)
	}
	outsider := newMember(t, now, m.id, e, y)
	outsider.receive(annE, annY)
	outsider.receive(first)
	outsider.receive(back)
	outsider.receive(revY)
	revE := mustRevoke(t, m.id, e.ID, now.Add(3*time.Minute)) // signed without taking over
	outsider.receive(revE)
	if !outsider.g.Revoked(y.ID) {
		t.Fatal("y came back when the issuer of its latest revocation was revoked")
	}
	if own := outsider.takeOver(); len(own) != 1 || !own[0].Names(revY.Hash) || !outsider.g.Revoked(y.ID) {
		t.Fatalf("takeover: %d statements", len(own))
	}
}

// The announcements a revoked device issued give way, and those that name
// a deleted revocation are made again: a newcomer learns every member.
func TestAnnouncementsOutliveARevokedIssuer(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	a, d, x := newID(t), newID(t), newID(t)
	b := newMember(t, now, a, d, x)
	annA := announce(t, b.id, a, pb.TrustLevel_TRUSTED, now)
	// a introduced d, with a date as far ahead as allowed; a revoked x,
	// which b then paired again.
	annD := announce(t, a, d, pb.TrustLevel_UNTRUSTED, now.Add(MaxClockSkew))
	annX := announce(t, b.id, x, pb.TrustLevel_TRUSTED, now)
	revX := mustRevoke(t, a, x.ID, now.Add(time.Minute))
	b.receive(annA, annD, annX)
	b.receive(revX)
	back := b.must(b.g.Announce(b.id, AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED}, now.Add(2*time.Minute)))
	b.g.Record(back)
	if !back.Names(revX.Hash) || b.g.Revoked(x.ID) {
		t.Fatal("setup: x not reintroduced")
	}
	// Nothing to make again while a is a member.
	info := func(dev *identity.Identity, trust pb.TrustLevel) AnnounceInfo {
		return AnnounceInfo{Keys: KeysOf(dev), Trust: trust}
	}
	for _, dev := range []*identity.Identity{d, x} {
		if st, err := b.g.Refresh(b.id, info(dev, pb.TrustLevel_TRUSTED), now, false); st != nil || err != nil {
			t.Fatalf("announcement made again for no reason: %v", err)
		}
	}

	b.now = now.Add(time.Hour)
	made := b.revoke(a.ID)
	if len(made) != 1 {
		t.Fatalf("the overridden revocation was taken over: %d statements", len(made))
	}
	if b.g.Revoked(x.ID) || b.g.Revoked(d.ID) {
		t.Fatal("a member was revoked along with the issuer")
	}
	newD := b.must(b.g.Refresh(b.id, info(d, pb.TrustLevel_UNTRUSTED), b.now, false))
	newX := b.must(b.g.Refresh(b.id, info(x, pb.TrustLevel_TRUSTED), b.now, false))
	if newD == nil || newX == nil {
		t.Fatal("no announcement made again")
	}
	if newD.Body.IssuedAt != b.now.Unix() || len(newX.Body.Supersedes) != 0 || !newer(newX, back) {
		t.Fatalf("made again: d dated %d (now %d), x names %d revocations", newD.Body.IssuedAt, b.now.Unix(), len(newX.Body.Supersedes))
	}
	// A member that holds the old ones takes the new ones, although the
	// old announcement of d is dated later.
	c := newMember(t, now, a, d, x, b.id)
	c.receive(annA, annD, annX)
	c.receive(revX)
	c.receive(back)
	c.now = b.now
	if v := c.receive(append(made, newD, newX)...); v[newD] != Accepted || v[newX] != Accepted {
		t.Fatalf("member: %v", v)
	}
	b.g.Record(newD)
	b.g.Record(newX)
	// A newcomer learns d and x from b, with the trust b states, and cannot
	// be told otherwise by the old statements.
	n := newMember(t, b.now, b.id)
	v := n.receive(append(b.statements(), annD, back, revX)...)
	if !n.trust[x.ID] || n.g.Announcement(d.ID) == nil || n.g.Announcement(d.ID).Hash != newD.Hash || n.g.Revoked(x.ID) {
		t.Fatalf("newcomer: %v", v)
	}
	if v[annD] != UnknownIssuer || v[revX] != UnknownIssuer {
		t.Fatalf("newcomer accepted a statement of the revoked issuer: %v", v)
	}
	// Refresh never reintroduces: a revoked device gets no announcement.
	gone := b.revoke(x.ID)
	if st, err := b.g.Refresh(b.id, info(x, pb.TrustLevel_TRUSTED), b.now, false); st != nil || err != nil || len(gone) != 1 {
		t.Fatalf("a revoked device was announced again: %v", err)
	}
}

// More devices than an announcement can name revoked a device: it comes
// back once those that should not count are revoked themselves.
func TestTooManyRevocations(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	v := newID(t)
	b := newMember(t, now, v)
	b.receive(announce(t, b.id, v, pb.TrustLevel_TRUSTED, now))
	var fakes []*identity.Identity
	for range MaxSupersedes + 1 {
		f := newID(t)
		fakes = append(fakes, f)
		b.g.AddKeys(KeysOf(f))
		b.trust[f.ID] = true
		ann := announce(t, b.id, f, pb.TrustLevel_TRUSTED, now)
		rev := mustRevoke(t, f, v.ID, now)
		if got := b.receive(ann, rev); got[rev] != Accepted {
			t.Fatalf("setup: %v", got[rev])
		}
	}
	info := AnnounceInfo{Keys: KeysOf(v), Trust: pb.TrustLevel_TRUSTED}
	if _, err := b.g.Announce(b.id, info, now); err == nil {
		t.Fatal("an announcement names more revocations than a statement holds")
	}
	for _, f := range fakes {
		b.revoke(f.ID)
	}
	if !b.g.Revoked(v.ID) {
		t.Fatal("v came back by itself")
	}
	st, err := b.g.Announce(b.id, info, now)
	if err != nil || len(st.Body.Supersedes) != 1 {
		t.Fatalf("new pairing once the issuers are revoked: %v", err)
	}
	b.g.Record(st)
	if b.g.Revoked(v.ID) {
		t.Fatal("still revoked")
	}
}

// A flood of announcements, even dated ahead, pushes no revocation out of
// what is described to a peer, and nothing out of the file.
func TestStatementsKeepRevocations(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	x := newID(t)
	b := newMember(t, now, x)
	b.receive(announce(t, b.id, x, pb.TrustLevel_TRUSTED, now.Add(-time.Hour)))
	rev := b.revoke(x.ID)[0]
	for range MaxStatements + 50 {
		ed, ml := make([]byte, 32), make([]byte, 64)
		rand.Read(ed)
		rand.Read(ml)
		st, err := Announce(b.id, AnnounceInfo{Keys: Keys{Ed25519: ed, MLDSA: ml}, Trust: pb.TrustLevel_UNTRUSTED}, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		b.g.Record(st)
	}
	sts := b.statements()
	if len(sts) != MaxStatements || sts[0].Hash != rev.Hash {
		t.Fatalf("%d statements described, the revocation first: %v", len(sts), sts[0].Hash == rev.Hash)
	}
	if got := b.g.StatementsMax(MaxStatements, 64<<10); len(got) == 0 || len(got) > 64<<10/3000 {
		t.Fatalf("size bound: %d statements", len(got))
	}
	raw, err := b.g.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g := NewGroup(KeysOf(b.id))
	if err := g.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	revokes, announces := g.all()
	if len(revokes) != 1 || len(announces) != MaxStatements+51 || !g.Revoked(x.ID) {
		t.Fatalf("reloaded: %d revocations, %d announcements", len(revokes), len(announces))
	}
}

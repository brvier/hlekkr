package pairing

import (
	"slices"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Refusal is a received statement that was not recorded, and why.
type Refusal struct {
	*Statement
	Verdict Verdict
}

// Batch is what became of statements received together.
type Batch struct {
	Accepted []*Statement
	// Refused are those to report: not one that is already known, nor one
	// that may be accepted later.
	Refused []Refusal
	// Returned are the devices that an announcement brought back from a
	// revocation, heard of here or not: they left, and are added again.
	Returned map[identity.DeviceID]bool
	// Crossed are the accepted revocations of a device that had revoked
	// their issuer: both are out.
	Crossed []*Statement
	// GaveWay are the devices about which this device deleted a statement, to
	// follow the group: they may be members again, or revoked.
	GaveWay []identity.DeviceID
	// Contested are devices that count here, but not for whoever heard first
	// of a revocation refused here because of its issuer: their own ones are
	// to be seconded (docs/CRYPTO.md §4).
	Contested []identity.DeviceID
}

// Receive evaluates statements received together from a device, whatever
// their order, until none can be accepted any more, and records those that
// are. The caller applies what changed afterwards, from what the registry
// holds in the end (docs/CRYPTO.md §4).
func (g *Group) Receive(from identity.DeviceID, sts []*Statement, trust TrustFunc, now time.Time) Batch {
	b := Batch{Returned: map[identity.DeviceID]bool{}}
	// The devices this batch announces count as issuers at once, with the
	// trust of their announcement: the result is the same when the
	// statements come in several messages.
	announced := map[identity.DeviceID]bool{}
	view := func(id identity.DeviceID) (trusted, known bool) {
		if t, ok := announced[id]; ok {
			return t, true
		}
		return trust(id)
	}
	g.SetTrust(trust)
	count := func(id identity.DeviceID) {
		if ann := g.Announcement(id); ann != nil && !g.Revoked(id) {
			announced[id] = ann.Body.Trust == pb.TrustLevel_TRUSTED
			g.setIssuer(id, announced[id])
		}
	}
	accept := func(st *Statement) {
		if g.answers(st) {
			b.Crossed = append(b.Crossed, st)
		}
		returned := st.IsAnnounce() && st.namesBeyond(g.Announcement(st.Subject))
		g.Record(st)
		b.Accepted = append(b.Accepted, st)
		if !st.IsAnnounce() || st.Subject == g.me {
			return
		}
		if returned {
			b.Returned[st.Subject] = true
		}
		if _, known := trust(st.Subject); returned || !known {
			count(st.Subject)
		}
	}

	// Revocations first: an announcement is judged against the revocations
	// that come with it.
	pending := make([]Refusal, 0, len(sts))
	for _, announces := range []bool{false, true} {
		for _, st := range sts {
			if st.IsAnnounce() == announces {
				pending = append(pending, Refusal{Statement: st})
			}
		}
	}
	for progress := true; progress; {
		progress = false
		var left []Refusal
		for _, p := range pending {
			switch p.Verdict = g.Evaluate(p.Statement, view, now); p.Verdict {
			case Accepted:
				accept(p.Statement)
				progress = true
			case Known:
			case Invalid, Postdated:
				b.Refused = append(b.Refused, p)
			default:
				// Another statement of the batch may still change that.
				left = append(left, p)
				progress = g.keepStale(p) || progress
			}
		}
		pending = left
		if !progress {
			progress = g.show(sts)
		}
		if !progress {
			for _, id := range g.giveWay(from, sts, pending, view) {
				if _, known := trust(id); !known {
					count(id)
				}
				b.GaveWay, progress = append(b.GaveWay, id), true
			}
		}
	}
	g.show(nil)
	for _, p := range pending {
		switch {
		case p.Verdict == UntrustedIssuer || p.Verdict == Excess:
			b.Refused = append(b.Refused, p)
		case p.Verdict == UnknownIssuer && g.contests(p.Statement) && !slices.Contains(b.Contested, p.Subject):
			b.Contested = append(b.Contested, p.Subject)
		}
	}
	return b
}

// Unverifiable returns the members that a device cannot know from what this
// one sends, given how that device describes the group: it holds as members
// neither them nor, however far one looks, those who announced them. That
// happens to a device that was away while the issuer of an announcement was
// removed, or while the group grew: the others announced each other again. It
// happens to the device itself, if it holds itself revoked and the one that
// brought it back as well. This device has to announce them itself (Refresh,
// own), unless that device would refuse it.
func (g *Group) Unverifiable(from identity.DeviceID, description []*Statement) []identity.DeviceID {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := map[identity.DeviceID]bool{g.me: true, from: true}
	revokes := map[identity.DeviceID][]*Statement{}
	for _, st := range description {
		if !st.IsAnnounce() {
			revokes[st.Subject] = append(revokes[st.Subject], st)
		} else if describesMember(description, st.Subject) {
			counts[st.Subject] = true
		}
	}
	// It refuses an announcement that leaves out a revocation it holds.
	refused := func(id identity.DeviceID, ann *Statement) bool {
		return slices.ContainsFunc(revokes[id], func(r *Statement) bool { return !ann.covers(r) })
	}
	for more := true; more; {
		more = false
		for id, ann := range g.announces {
			if !counts[id] && counts[ann.Issuer] && !refused(id, ann) {
				counts[id], more = true, true
			}
		}
	}
	var out []identity.DeviceID
	for id, ann := range g.announces {
		if id == from {
			counts[id] = len(revokes[id]) == 0 || counts[ann.Issuer] || describesMember(description, id)
		}
		if counts[id] || g.revokedLocked(id) {
			continue
		}
		// One signed here would be refused as well if it left something out:
		// the members would sign one in turn at every session.
		supersedes, restates := g.namesLocked(id)
		if !refused(id, &Statement{Body: &pb.StatementBody{Supersedes: supersedes, Restates: restates}}) {
			out = append(out, id)
		}
	}
	return out
}

// keepStale records an announcement that does not bring a revoked device back,
// when no other is recorded: it tells that the device was trusted, without
// which its answer to the one that revoked it does not count (answersLocked).
func (g *Group) keepStale(r Refusal) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Verdict != Stale || !r.IsAnnounce() || g.announces[r.Subject] != nil || g.announcedLocked(r.Issuer) >= maxAnnounced {
		return false
	}
	g.put(r.Statement)
	return true
}

// show tells which revocations the batch being received holds (heardLocked),
// and reports whether that is news.
func (g *Group) show(sts []*Statement) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	before := len(g.shown)
	g.shown = nil
	for _, st := range sts {
		if !st.IsAnnounce() {
			g.shown = append(g.shown, st.Hash[:])
		}
	}
	return len(g.shown) > before
}

// answers: st counts although its issuer is revoked (answersLocked).
func (g *Group) answers(st *Statement) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return st.Issuer != g.me && g.revokedLocked(st.Issuer) && g.answersLocked(st)
}

// contests: whoever heard of the revocation st before the one of its issuer
// holds its subject revoked. It counts here.
func (g *Group) contests(st *Statement) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	ann := g.announces[st.Issuer]
	if st.IsAnnounce() || st.Subject == g.me || ann == nil || ann.Body.Trust != pb.TrustLevel_TRUSTED ||
		!g.revokedLocked(st.Issuer) || g.revokedLocked(st.Subject) || !g.standsLocked(st) {
		return false
	}
	st.verified = st.verified || st.Verify(g.keys[st.Issuer]) == nil
	return st.verified
}

// giveWay makes an untrusted node, or a device that holds itself revoked,
// follow the group where a removed device had the last word: this device signs
// nothing, and nobody would state it again. A trusted device describes that
// issuer as out. When it describes a device as a member, the revocation of it
// by that issuer goes: the members do not know it, or do not count it. The
// issuer may be the node itself, from the time when it was trusted. When it
// describes a device as revoked, the announcement by that issuer goes: the
// members never accepted it. giveWay returns the devices about which something
// went; left are the statements not accepted.
func (g *Group) giveWay(from identity.DeviceID, sts []*Statement, left []Refusal, trust TrustFunc) (gave []identity.DeviceID) {
	if trusted, _ := trust(from); !trusted {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	me := g.announces[g.me]
	node := me != nil && me.Body.Trust == pb.TrustLevel_UNTRUSTED
	if !node && !g.revokedLocked(g.me) {
		return nil
	}
	describedOut := func(id identity.DeviceID) bool {
		return slices.ContainsFunc(sts, func(st *Statement) bool {
			return st.Subject == id && (!st.IsAnnounce() || st.Body.Trust == pb.TrustLevel_UNTRUSTED)
		})
	}
	// Two devices that revoked each other are both out, for from too as soon as
	// it hears of it, unless it cannot tell that the issuer of r was trusted, or
	// holds the revocation that r answers as lifted.
	answers := func(r *Statement) bool {
		return g.answersLocked(r) && slices.ContainsFunc(sts, func(st *Statement) bool {
			return st.Subject == r.Issuer && st.IsAnnounce() && st.Body.Trust == pb.TrustLevel_TRUSTED &&
				!st.covers(g.revokes[r.Issuer][r.Subject])
		})
	}
	for _, ann := range sts {
		if !ann.IsAnnounce() || !describesMember(sts, ann.Subject) {
			continue
		}
		for issuer, r := range g.revokes[ann.Subject] {
			void := g.voidLocked(issuer) || node && issuer == g.me
			if void && g.standsLocked(r) && !answers(r) && describedOut(issuer) {
				g.removeLocked(r)
				g.waived[r.Hash] = waiver{issuer: issuer, times: g.waived[r.Hash].times + 1}
				g.countsAgainLocked(ann.Subject)
				gave = append(gave, ann.Subject)
			}
		}
	}
	for _, r := range sts {
		ann := g.announces[r.Subject]
		if r.IsAnnounce() || r.Subject == g.me || ann == nil || !g.voidLocked(ann.Issuer) || !ann.covers(r) ||
			!describedOut(ann.Issuer) || describesMember(sts, r.Subject) {
			continue
		}
		// The issuer of r counts: it is recorded, or was only refused because
		// the announcement covers it.
		cur := g.revokes[r.Subject][r.Issuer]
		if (cur != nil && cur.Hash == r.Hash && !g.voidLocked(r.Issuer)) ||
			slices.ContainsFunc(left, func(l Refusal) bool { return l.Verdict == Stale && l.Hash == r.Hash }) {
			g.removeLocked(ann)
			gave = append(gave, r.Subject)
		}
	}
	return gave
}

// describesMember: statements received together announce a device, and none
// of them revokes it that this does not override.
func describesMember(sts []*Statement, id identity.DeviceID) bool {
	return slices.ContainsFunc(sts, func(ann *Statement) bool {
		return ann.Subject == id && ann.IsAnnounce() && !slices.ContainsFunc(sts, func(r *Statement) bool {
			return r.Subject == id && !r.IsAnnounce() && !ann.covers(r)
		})
	})
}

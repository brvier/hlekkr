package pairing

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Verdict is the outcome of evaluating a statement (docs/CRYPTO.md §4).
type Verdict int

const (
	// Accepted: valid and new; record it, apply it and relay it.
	Accepted Verdict = iota
	// Known: already recorded, or superseded by a newer statement.
	Known
	// UnknownIssuer: the issuer's keys or trust are not known yet, or the
	// issuer is revoked.
	UnknownIssuer
	// UntrustedIssuer: issued by a device known as untrusted: ignored, and
	// reported.
	UntrustedIssuer
	// Invalid: bad signature.
	Invalid
	// Stale: an announcement that leaves a recorded revocation of its
	// subject out (replay, or pairing made without knowing that revocation),
	// or a revocation that the recorded announcement overrides or that this
	// untrusted node gave up (giveWay).
	Stale
	// Incomplete: an announcement that overrides a revocation never seen
	// here. Like UnknownIssuer, it may be accepted once that one arrives.
	Incomplete
	// Postdated: an announcement dated further ahead of the local clock than
	// MaxClockSkew.
	Postdated
	// Excess: the registry holds as much from this issuer as it keeps.
	Excess
)

func (v Verdict) String() string {
	return [...]string{"accepted", "known", "unknown issuer", "untrusted issuer", "invalid signature", "stale",
		"overrides an unknown revocation", "dated in the future", "too many statements by this device"}[v]
}

// One issuer cannot fill the registry of the others: at most maxStrangers
// revocations of devices that nobody announced, and maxAnnounced
// announcements, are recorded for each (docs/CRYPTO.md §4).
const (
	maxStrangers = 256
	maxAnnounced = 500
)

// TrustFunc reports how the local device sees another one.
type TrustFunc func(identity.DeviceID) (trusted, known bool)

// Group is the local registry of public keys and accepted statements.
type Group struct {
	me identity.DeviceID

	mu        sync.Mutex
	keys      map[identity.DeviceID]Keys
	announces map[identity.DeviceID]*Statement // one per subject
	// revokes holds, per subject, the latest revocation of each issuer. A
	// subject is revoked while its announcement does not override them all.
	revokes map[identity.DeviceID]map[identity.DeviceID]*Statement
	// untrusted and unknown are the issuers the local device does not trust,
	// or does not know any more (SetTrust).
	untrusted, unknown map[identity.DeviceID]bool
	// lifted holds, per device, the revocations that a replaced announcement
	// named and the recorded one does not: the next announcement of that
	// device signed here names them again.
	lifted map[identity.DeviceID][][]byte
	// waived holds, by hash, the revocations that this device gave up to follow
	// the group (giveWay). One is not recorded again until its issuer counts
	// again, and never after maxWaived times: members that contradict each other
	// would have a node change sides at every session.
	waived map[[32]byte]waiver
	// shown holds the revocations of the batch being received once no more of
	// them can be recorded: an announcement need not wait for them.
	shown [][]byte
	// cleared are the devices whose last revocation went when the registry was
	// read (Cleared).
	cleared []identity.DeviceID
}

type waiver struct {
	issuer identity.DeviceID
	times  int
	over   bool // the issuer counts again since
}

const maxWaived = 3

// NewGroup returns a registry knowing only the local device's keys.
func NewGroup(self Keys) *Group {
	g := &Group{
		me:        self.ID(),
		keys:      map[identity.DeviceID]Keys{},
		announces: map[identity.DeviceID]*Statement{},
		revokes:   map[identity.DeviceID]map[identity.DeviceID]*Statement{},
		untrusted: map[identity.DeviceID]bool{},
		unknown:   map[identity.DeviceID]bool{},
		lifted:    map[identity.DeviceID][][]byte{},
		waived:    map[[32]byte]waiver{},
	}
	g.keys[g.me] = self
	return g
}

// AddKeys records keys verified by an authenticated session.
func (g *Group) AddKeys(k Keys) identity.DeviceID {
	id := k.ID()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.addKeysLocked(id, k)
	return id
}

func (g *Group) addKeysLocked(id identity.DeviceID, k Keys) {
	g.keys[id] = Keys{Ed25519: bytes.Clone(k.Ed25519), MLDSA: bytes.Clone(k.MLDSA)}
}

// Keys returns a device's public keys.
func (g *Group) Keys(id identity.DeviceID) (Keys, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	k, ok := g.keys[id]
	return k, ok
}

// newer orders two announcements of one subject, or two revocations of one
// subject by one issuer: issue time, then hash.
func newer(a, b *Statement) bool {
	if a.Body.IssuedAt != b.Body.IssuedAt {
		return a.Body.IssuedAt > b.Body.IssuedAt
	}
	return bytes.Compare(a.Hash[:], b.Hash[:]) > 0
}

// standsLocked: the recorded announcement of its subject does not override
// the revocation r. Called with g.mu held, like all that end in Locked.
func (g *Group) standsLocked(r *Statement) bool {
	ann := g.announces[r.Subject]
	return ann == nil || !ann.covers(r)
}

// revokedLocked: a recorded revocation of id is in effect.
func (g *Group) revokedLocked(id identity.DeviceID) bool {
	for _, r := range g.revokes[id] {
		if g.standsLocked(r) {
			return true
		}
	}
	return false
}

// voidLocked: id does not count as an issuer, being revoked or untrusted
// (docs/CRYPTO.md §4). The local device's own statements always count here.
func (g *Group) voidLocked(id identity.DeviceID) bool {
	return id != g.me && (g.untrusted[id] || g.revokedLocked(id))
}

// answersLocked: st is the revocation, by a revoked device, of the one that
// revoked it by its own decision. It counts against that one only: both are
// out, whichever revocation came first (docs/CRYPTO.md §4).
func (g *Group) answersLocked(st *Statement) bool {
	if st.IsAnnounce() {
		return false
	}
	r, ann := g.revokes[st.Issuer][st.Subject], g.announces[st.Issuer]
	return r != nil && len(r.Body.Supersedes) == 0 && g.standsLocked(r) &&
		ann != nil && ann.Body.Trust == pb.TrustLevel_TRUSTED
}

// takenOverLocked: another recorded revocation of the same device, by an
// issuer that counts, covers r.
func (g *Group) takenOverLocked(r *Statement) bool {
	for issuer, o := range g.revokes[r.Subject] {
		if issuer != r.Issuer && !g.voidLocked(issuer) && o.covers(r) {
			return true
		}
	}
	return false
}

// waivedLocked: this untrusted node gave the revocation up.
func (g *Group) waivedLocked(r *Statement) bool {
	w, ok := g.waived[r.Hash]
	return ok && !w.over
}

// countsAgainLocked: a device came back, by an announcement or because the
// revocation that kept it out was given up. What it revoked may be recorded
// again.
func (g *Group) countsAgainLocked(id identity.DeviceID) {
	for h, w := range g.waived {
		if w.issuer == id && w.times < maxWaived {
			w.over = true
			g.waived[h] = w
		}
	}
}

// SetTrust records how the local device sees the issuers of what the
// registry holds. The trust function is called without g.mu held.
func (g *Group) SetTrust(trust TrustFunc) {
	g.mu.Lock()
	issuers := map[identity.DeviceID]bool{}
	for _, st := range g.announces {
		issuers[st.Issuer] = true
	}
	for _, byIssuer := range g.revokes {
		for issuer := range byIssuer {
			issuers[issuer] = true
		}
	}
	g.mu.Unlock()
	delete(issuers, g.me)
	untrusted, unknown := map[identity.DeviceID]bool{}, map[identity.DeviceID]bool{}
	for id := range issuers {
		trusted, known := trust(id)
		untrusted[id], unknown[id] = known && !trusted, !known
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.untrusted, g.unknown = untrusted, unknown
	g.sweepLocked()
}

// setIssuer records how the local device sees one issuer from now on.
func (g *Group) setIssuer(id identity.DeviceID, trusted bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.untrusted[id], g.unknown[id] = !trusted, false
	g.sweepLocked()
}

// Evaluate checks a statement against the registry, the local view of trust
// and the local clock (docs/CRYPTO.md §4). It records no statement: call
// Record for an Accepted one.
func (g *Group) Evaluate(st *Statement, trust TrustFunc, now time.Time) Verdict {
	g.mu.Lock()
	keys, ok := g.keys[st.Issuer]
	revoked := st.Issuer != g.me && g.revokedLocked(st.Issuer)
	answers := revoked && g.answersLocked(st)
	g.mu.Unlock()
	if !ok || (revoked && !answers) {
		return UnknownIssuer
	}
	if !st.verified {
		if st.Verify(keys) != nil {
			return Invalid
		}
		st.verified = true
	}
	if st.Issuer != g.me && !answers {
		trusted, known := trust(st.Issuer)
		switch {
		case !known:
			return UnknownIssuer
		case !trusted:
			return UntrustedIssuer
		}
	}
	_, here := trust(st.Subject)
	g.mu.Lock()
	defer g.mu.Unlock()
	if st.IsAnnounce() {
		return g.evaluateAnnounceLocked(st, now)
	}
	cur := g.revokes[st.Subject][st.Issuer]
	switch {
	case cur != nil && (cur.Hash == st.Hash || cur.Names(st.Hash)):
		return Known
	case cur != nil && !newer(st, cur) && !st.Names(cur.Hash):
		return Known
	case g.waivedLocked(st), !g.standsLocked(st):
		// No date decides between a revocation and an announcement: only
		// one that names it, or all it repeats, overrides it.
		return Stale
	case answers && g.takenOverLocked(st):
		return Known
	case !here && g.strangerLocked(st.Subject) && g.strangersLocked(st.Issuer) >= maxStrangers:
		return Excess
	}
	return Accepted
}

func (g *Group) evaluateAnnounceLocked(st *Statement, now time.Time) Verdict {
	cur, revs := g.announces[st.Subject], g.revokes[st.Subject]
	switch {
	case cur != nil && cur.Hash == st.Hash && !g.revokedLocked(st.Subject):
		return Known
	case st.Body.IssuedAt > now.Add(MaxClockSkew).Unix():
		return Postdated
	}
	for _, r := range revs {
		if !st.covers(r) {
			// Its subject is no stranger any more: the revocation is one to
			// take over (restate).
			g.addKeysLocked(st.Subject, st.SubjectKeys())
			return Stale
		}
	}
	for _, h := range st.Body.Supersedes {
		if !g.heardLocked(st.Subject, [32]byte(h)) {
			return Incomplete
		}
	}
	switch {
	case cur == nil && st.Issuer != g.me && g.announcedLocked(st.Issuer) >= maxAnnounced:
		return Excess
	case cur == nil || g.revokedLocked(st.Subject):
		return Accepted
	}
	// What was lifted once stays so: the announcement that names more
	// revocations is kept, as long as the lists can hold them.
	if len(st.Body.Restates) < MaxSupersedes && len(cur.Body.Restates) < MaxSupersedes {
		more, less := st.namesBeyond(cur), cur.namesBeyond(st)
		if more != less {
			if more {
				return Accepted
			}
			return Known
		}
	}
	// Then the date decides, unless the issuer of the recorded one does not
	// count any more.
	if !g.voidLocked(cur.Issuer) && !newer(st, cur) {
		return Known
	}
	return Accepted
}

// heardLocked: a revocation of subject was recorded here, now or before, or
// shown and refused.
func (g *Group) heardLocked(subject identity.DeviceID, h [32]byte) bool {
	if ann := g.announces[subject]; hasHash(g.shown, h[:]) || (ann != nil && ann.Names(h)) {
		return true
	}
	for _, r := range g.revokes[subject] {
		if r.Hash == h || r.Names(h) {
			return true
		}
	}
	return false
}

// strangerLocked: nobody announced this device here, nor did it connect.
func (g *Group) strangerLocked(id identity.DeviceID) bool {
	_, ok := g.keys[id]
	return !ok
}

// strangersLocked counts the strangers a device revoked.
func (g *Group) strangersLocked(issuer identity.DeviceID) int {
	count := 0
	for subject, revs := range g.revokes {
		if revs[issuer] != nil && g.strangerLocked(subject) {
			count++
		}
	}
	return count
}

// announcedLocked counts the recorded announcements of an issuer.
func (g *Group) announcedLocked(issuer identity.DeviceID) int {
	count := 0
	for _, st := range g.announces {
		if st.Issuer == issuer {
			count++
		}
	}
	return count
}

// Record stores an accepted statement; an announcement also registers the
// announced device's keys.
func (g *Group) Record(st *Statement) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if st.IsAnnounce() {
		g.addKeysLocked(st.Subject, st.SubjectKeys())
		earlier := g.earlierLocked(st.Subject)
		g.countsAgainLocked(st.Subject)
		delete(g.lifted, st.Subject)
		if lost := latestHashes(earlier, st.Names); len(lost) > 0 && len(st.Body.Restates) < MaxSupersedes {
			g.lifted[st.Subject] = lost
		}
	}
	g.put(st)
	g.sweepLocked()
}

// earlierLocked returns the revocations of a device that were lifted here,
// the latest last.
func (g *Group) earlierLocked(subject identity.DeviceID) [][]byte {
	var out [][]byte
	if cur := g.announces[subject]; cur != nil {
		out = slices.Concat(cur.Body.Restates, cur.Body.Supersedes)
	}
	return append(out, g.lifted[subject]...)
}

// latestHashes returns the last MaxSupersedes hashes of a list, each once,
// without those skip tells.
func latestHashes(list [][]byte, skip func([32]byte) bool) [][]byte {
	var out [][]byte
	for _, h := range slices.Backward(list) {
		if len(out) < MaxSupersedes && !skip([32]byte(h)) && !hasHash(out, h) {
			out = append(out, h)
		}
	}
	slices.Reverse(out)
	return out
}

// put stores a statement in its slot. Called with g.mu held.
func (g *Group) put(st *Statement) {
	if st.IsAnnounce() {
		g.announces[st.Subject] = st
		return
	}
	if g.revokes[st.Subject] == nil {
		g.revokes[st.Subject] = map[identity.DeviceID]*Statement{}
	}
	g.revokes[st.Subject][st.Issuer] = st
}

// spentLocked: the revocation r need not be kept (docs/CRYPTO.md §4).
func (g *Group) spentLocked(r *Statement) bool {
	if ann := g.announces[r.Subject]; ann != nil && ann.covers(r) {
		// Lifted. It stays while a newcomer may need it, to accept an
		// announcement that supersedes it.
		return !hasHash(ann.Body.Supersedes, r.Hash[:]) || g.voidLocked(r.Issuer)
	}
	if !g.voidLocked(r.Issuer) {
		return false
	}
	// One of the local device: the others take it over if they hold it.
	return g.takenOverLocked(r) || (r.Subject == g.me && !g.answersLocked(r))
}

// sweepLocked deletes the revocations that need not be kept any more. What
// remains of an issuer that does not count is an orphan, to be taken over.
func (g *Group) sweepLocked() {
	for again := true; again; {
		again = false
		for subject, revs := range g.revokes {
			for issuer, r := range revs {
				if g.spentLocked(r) {
					delete(revs, issuer)
					// Deleting may change who is revoked, hence which
					// statements still count.
					again = true
				}
			}
			if len(revs) == 0 {
				delete(g.revokes, subject)
			}
		}
	}
}

// Revocations returns the revocations of a device that are in effect, oldest
// first.
func (g *Group) Revocations(id identity.DeviceID) []*Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []*Statement
	for _, r := range g.revokes[id] {
		if g.standsLocked(r) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, oldestFirst)
	return out
}

// Removal returns what the registry holds about a device that was revoked once:
// its announcement, which may have brought it back, and its revocations, oldest
// first. It returns nothing for another device.
func (g *Group) Removal(id identity.DeviceID) []*Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	revs := slices.SortedFunc(maps.Values(g.revokes[id]), oldestFirst)
	if ann := g.announces[id]; ann != nil && len(revs) > 0 {
		return append([]*Statement{ann}, revs...)
	}
	return revs
}

// Unheard returns what a device tells of its own removal (Removal), among the
// statements given, when there is a revocation in it that was never recorded
// here.
func (g *Group) Unheard(id identity.DeviceID, told []*Statement) []*Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	about := slices.DeleteFunc(slices.Clone(told), func(st *Statement) bool { return st.Subject != id })
	if !slices.ContainsFunc(about, func(st *Statement) bool {
		return !st.IsAnnounce() && !g.heardLocked(id, st.Hash) && !hasHash(g.lifted[id], st.Hash[:])
	}) {
		return nil
	}
	return about
}

// RevokedBy returns the devices that a revocation of the issuer given keeps
// out.
func (g *Group) RevokedBy(issuer identity.DeviceID) map[identity.DeviceID]bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[identity.DeviceID]bool{}
	for subject, revs := range g.revokes {
		if r := revs[issuer]; r != nil && g.standsLocked(r) {
			out[subject] = true
		}
	}
	return out
}

// Revoked reports whether a device is revoked: a revocation is recorded that
// the recorded announcement of the device does not override.
func (g *Group) Revoked(id identity.DeviceID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.revokedLocked(id)
}

// Announce signs the announcement of a device paired on this one: it names
// every revocation of that device recorded or lifted here, which
// reintroduces it. For a device that is only described to the group, use
// Refresh.
func (g *Group) Announce(id *identity.Identity, a AnnounceInfo, now time.Time) (*Statement, error) {
	subject := a.Keys.ID()
	g.mu.Lock()
	a.Supersedes, a.Restates = g.namesLocked(subject)
	now = g.afterAnnouncementLocked(subject, now)
	g.mu.Unlock()
	if len(a.Supersedes) > MaxSupersedes {
		return nil, fmt.Errorf("device %s was revoked by more than %d devices: revoke first those that should not count",
			subject.Short(), MaxSupersedes)
	}
	return Announce(id, a, now)
}

// namesLocked returns the revocations a new announcement of subject names:
// those recorded, and the latest of those heard of before.
func (g *Group) namesLocked(subject identity.DeviceID) (supersedes, restates [][]byte) {
	earlier := g.earlierLocked(subject)
	for _, r := range slices.SortedFunc(maps.Values(g.revokes[subject]), oldestFirst) {
		supersedes = append(supersedes, r.Hash[:])
		earlier = slices.Concat(earlier, r.Body.Restates, r.Body.Supersedes)
	}
	return supersedes, latestHashes(earlier, func(h [32]byte) bool { return hasHash(supersedes, h[:]) })
}

// afterAnnouncementLocked returns the date of a new announcement of
// subject: now, or the second that follows the recorded announcement when
// that one stands (subject not revoked, issuer still counting) and is not
// earlier than now. An announcement too far ahead to follow is not followed:
// the new one would be refused as well. Called with g.mu held.
func (g *Group) afterAnnouncementLocked(subject identity.DeviceID, now time.Time) time.Time {
	cur := g.announces[subject]
	if cur == nil || g.revokedLocked(subject) || g.voidLocked(cur.Issuer) || cur.Body.IssuedAt < now.Unix() {
		return now
	}
	if next := time.Unix(cur.Body.IssuedAt+1, 0); !next.After(now.Add(MaxClockSkew / 2)) {
		return next
	}
	return now
}

// Refresh signs a new announcement of a device this one knows, when none is
// recorded or when the recorded one does not serve a newcomer: issued by a
// device that does not count or that this one does not know any more, naming
// a revocation that is not recorded, or, for one signed here, dated by a
// clock that was ahead. With own, also when the recorded one is another
// device's: a device that trusts this one only can then verify it
// (docs/CRYPTO.md §5). It returns nil when there is nothing to do, and never
// announces a revoked device: it names what the previous announcements
// named, nothing else. Nor does it give a device more than the recorded
// announcement: this device alone holds it as trusted, by an old
// configuration for instance.
func (g *Group) Refresh(id *identity.Identity, a AnnounceInfo, now time.Time, own bool) (*Statement, error) {
	subject := a.Keys.ID()
	g.mu.Lock()
	cur := g.announces[subject]
	raised := cur != nil && cur.Body.Trust == pb.TrustLevel_UNTRUSTED && a.Trust != pb.TrustLevel_UNTRUSTED
	if raised || g.revokedLocked(subject) || (cur != nil && g.servesLocked(cur, now) && (!own || cur.Issuer == g.me)) {
		g.mu.Unlock()
		return nil, nil
	}
	a.Supersedes, a.Restates = g.namesLocked(subject)
	at := g.afterAnnouncementLocked(subject, now)
	// A recorded announcement that stands only gives way to a later one, or
	// to one that names more.
	stuck := cur != nil && !g.voidLocked(cur.Issuer) && !g.aheadLocked(cur, now) &&
		at.Unix() <= cur.Body.IssuedAt && len(g.lifted[subject]) == 0
	g.mu.Unlock()
	if stuck || len(a.Supersedes) > MaxSupersedes {
		return nil, nil
	}
	return Announce(id, a, at)
}

// servesLocked: a newcomer can accept the recorded announcement cur, and
// nothing is lost with it.
func (g *Group) servesLocked(cur *Statement, now time.Time) bool {
	return !g.voidLocked(cur.Issuer) && !g.unknown[cur.Issuer] && !g.danglingLocked(cur) &&
		len(g.lifted[cur.Subject]) == 0 && !g.aheadLocked(cur, now)
}

// aheadLocked: st was signed here while the clock was wrong: others may
// refuse it for its date.
func (g *Group) aheadLocked(st *Statement, now time.Time) bool {
	return st.Issuer == g.me && st.Body.IssuedAt > now.Add(MaxClockSkew).Unix()
}

// danglingLocked: the announcement names a revocation that is not recorded.
// Called with g.mu held.
func (g *Group) danglingLocked(ann *Statement) bool {
	revs := g.revokes[ann.Subject]
	for _, h := range ann.Body.Supersedes {
		found := false
		for _, r := range revs {
			if found = bytes.Equal(h, r.Hash[:]); found {
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// Revoke signs the revocation of a device, a decision of this one. What the
// device had revoked itself is taken over first (TakeOver).
func (g *Group) Revoke(id *identity.Identity, subject identity.DeviceID, now time.Time) (*Statement, error) {
	g.mu.Lock()
	now = g.afterRevocationLocked(subject, now)
	g.mu.Unlock()
	return Revoke(id, subject, now, nil)
}

// TakeOver signs this device's own revocation of every device revoked by an
// issuer that does not count or that this one does not know any more, or by
// the issuer given (about to be revoked here), and records them. Each names
// the revocations it replaces, which are deleted as soon as their issuer
// does not count, and repeats their decisions (docs/CRYPTO.md §4). It also
// signs again its own revocations dated by a clock that was ahead.
func (g *Group) TakeOver(id *identity.Identity, also identity.DeviceID, now time.Time) ([]*Statement, error) {
	return g.restate(id, now, func(r, own *Statement) bool {
		if r == own {
			return g.aheadLocked(own, now)
		}
		return (own == nil || !own.covers(r)) && (r.Issuer == also || g.unknown[r.Issuer] || g.voidLocked(r.Issuer))
	})
}

// Second signs this device's own revocation of every device that the issuers
// given revoked, unless it has one: they count here, but not for everyone
// (Batch.Contested).
func (g *Group) Second(id *identity.Identity, issuers []identity.DeviceID, now time.Time) ([]*Statement, error) {
	return g.restate(id, now, func(r, own *Statement) bool { return own == nil && slices.Contains(issuers, r.Issuer) })
}

// maxRestated bounds the devices one call of restate handles: what is left
// waits for the next call.
const maxRestated = 256

// restate signs and records this device's own revocation of the devices
// revoked by the statements in effect that pick chooses, given this device's
// own one, nil if it is not in effect. Not those of the local device, which
// are for the others, nor those of a stranger, whom no announcement can bring
// back. pick is called with g.mu held.
func (g *Group) restate(id *identity.Identity, now time.Time, pick func(r, own *Statement) bool) ([]*Statement, error) {
	g.mu.Lock()
	picked := map[identity.DeviceID][]*Statement{}
	for subject, revs := range g.revokes {
		if subject == g.me || g.strangerLocked(subject) || len(picked) == maxRestated {
			continue
		}
		own := revs[g.me]
		if own != nil && !g.standsLocked(own) {
			own = nil
		}
		for _, r := range revs {
			if g.standsLocked(r) && pick(r, own) {
				picked[subject] = append(picked[subject], r)
			}
		}
	}
	g.mu.Unlock()
	var made []*Statement
	for _, subject := range slices.SortedFunc(maps.Keys(picked), func(a, b identity.DeviceID) int { return bytes.Compare(a[:], b[:]) }) {
		rest := slices.SortedFunc(slices.Values(picked[subject]), oldestFirst)
		for len(rest) > 0 {
			// One name is for the previous revocation signed here.
			part := rest[:min(len(rest), MaxSupersedes-1)]
			rest = rest[len(part):]
			st, err := g.repeat(id, subject, part, now)
			if err != nil {
				return made, err
			}
			g.Record(st)
			made = append(made, st)
		}
	}
	return made, nil
}

// repeat signs the revocation of a device that replaces the given ones, and
// the one this device made before if it is in effect.
func (g *Group) repeat(id *identity.Identity, subject identity.DeviceID, revs []*Statement, now time.Time) (*Statement, error) {
	g.mu.Lock()
	own := g.revokes[subject][g.me]
	stands := own != nil && g.standsLocked(own)
	if stands && !slices.Contains(revs, own) {
		revs = append(slices.Clone(revs), own)
	}
	// One that names the previous one replaces it whatever its date.
	if !stands || !g.aheadLocked(own, now) {
		now = g.afterRevocationLocked(subject, now)
	}
	g.mu.Unlock()
	b := &pb.StatementBody{Kind: pb.StatementBody_REVOKE, Subject: subject[:], IssuedAt: now.Unix()}
	for _, r := range revs {
		b.Supersedes = append(b.Supersedes, r.Hash[:])
		b.Restates = append(b.Restates, r.decisions()...)
	}
	slices.SortFunc(b.Restates, bytes.Compare)
	b.Restates = slices.CompactFunc(b.Restates, bytes.Equal)
	if len(b.Restates) > MaxSupersedes {
		b.Restates = nil // the ones it supersedes stand for them
	}
	return sign(id, b)
}

// afterRevocationLocked returns now, or the second that follows this
// device's recorded revocation of subject if now is not later: a new one
// must replace it. No other statement, and no other device's clock, moves
// the date of a revocation.
func (g *Group) afterRevocationLocked(subject identity.DeviceID, now time.Time) time.Time {
	if own := g.revokes[subject][g.me]; own != nil && own.Body.IssuedAt >= now.Unix() {
		return time.Unix(own.Body.IssuedAt+1, 0)
	}
	return now
}

// Announcement returns the latest announcement of a device, if any.
func (g *Group) Announcement(id identity.DeviceID) *Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.announces[id]
}

// Members returns the announcements of the devices that are members, the local
// one excepted, oldest first.
func (g *Group) Members() []*Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []*Statement
	for id, st := range g.announces {
		if id != g.me && !g.revokedLocked(id) {
			out = append(out, st)
		}
	}
	slices.SortFunc(out, oldestFirst)
	return out
}

// all returns every recorded statement, revocations first, each kind oldest
// first.
func (g *Group) all() (revokes, announces []*Statement) {
	g.mu.Lock()
	for _, s := range g.announces {
		announces = append(announces, s)
	}
	for _, byIssuer := range g.revokes {
		for _, s := range byIssuer {
			revokes = append(revokes, s)
		}
	}
	g.mu.Unlock()
	slices.SortFunc(revokes, oldestFirst)
	slices.SortFunc(announces, oldestFirst)
	return revokes, announces
}

func oldestFirst(a, b *Statement) int {
	switch {
	case newer(a, b):
		return 1
	case newer(b, a):
		return -1
	}
	return 0
}

// Statements returns the recorded statements to describe the group to a
// peer: at most MaxStatements, revocations first.
func (g *Group) Statements() []*pb.SignedStatement {
	return g.StatementsMax(MaxStatements, 0)
}

// record is all that is recorded about one device: its announcement is
// never described without its revocations.
type record struct {
	sts  []*Statement
	size int
	at   int64 // date of the latest one
}

// recordsLocked returns what is recorded about the revoked devices, the
// members, and the revoked strangers, the latest first.
func (g *Group) recordsLocked() (revoked, members, strangers []record) {
	about := map[identity.DeviceID]*record{}
	add := func(st *Statement) {
		r := about[st.Subject]
		if r == nil {
			r = &record{}
			about[st.Subject] = r
		}
		r.sts = append(r.sts, st)
		r.size += len(st.Signed.Body) + len(st.Signed.SigEd25519) + len(st.Signed.SigMldsa) + 16
		r.at = max(r.at, st.Body.IssuedAt)
	}
	for _, st := range g.announces {
		add(st)
	}
	for _, revs := range g.revokes {
		for _, st := range revs {
			add(st)
		}
	}
	for id, r := range about {
		switch {
		case !g.revokedLocked(id):
			members = append(members, *r)
		case g.strangerLocked(id):
			strangers = append(strangers, *r)
		default:
			revoked = append(revoked, *r)
		}
	}
	for _, rs := range [][]record{revoked, members, strangers} {
		slices.SortFunc(rs, func(a, b record) int { return cmp.Compare(b.at, a.at) })
	}
	return revoked, members, strangers
}

// StatementsMax is Statements with a bound on their number and, if size is
// not zero, on the sum of their sizes. The revoked devices have half of the
// room, the members the other half and what the first leave: neither a flood
// of announcements nor one of revocations hides the others.
func (g *Group) StatementsMax(count, size int) []*pb.SignedStatement {
	if size == 0 {
		size = math.MaxInt
	}
	g.mu.Lock()
	revoked, members, strangers := g.recordsLocked()
	g.mu.Unlock()
	var revokes, announces []*Statement
	used, bytes := 0, 0
	// take describes the devices that fit in the room given, and returns the
	// others.
	take := func(rs []record, count, size int) (left []record) {
		for _, r := range rs {
			if used+len(r.sts) > count || bytes+r.size > size {
				left = append(left, r)
				continue
			}
			used += len(r.sts)
			bytes += r.size
			for _, st := range r.sts {
				if st.IsAnnounce() {
					announces = append(announces, st)
				} else {
					revokes = append(revokes, st)
				}
			}
		}
		return left
	}
	left := take(revoked, count/2, size/2)
	take(members, count, size)
	take(left, count, size)
	take(strangers, count, size)
	slices.SortFunc(revokes, oldestFirst)
	slices.SortFunc(announces, oldestFirst)
	var out []*pb.SignedStatement
	for _, st := range append(revokes, announces...) {
		out = append(out, st.Signed)
	}
	return out
}

// Revalidate checks a registry read from disk against the current local
// trust view. It removes the statements whose signature is wrong, and the
// keys that nothing recorded needs any more. A statement is never removed
// because of who signed it: an issuer that is unknown, untrusted or revoked
// since does not count, but the devices it revoked stay out, and the ones it
// brought back stay in, until a member states it again (docs/CRYPTO.md §4).
// The returned error reports the bad entries; changed, whether the registry
// was modified.
func (g *Group) Revalidate(trust TrustFunc) (changed bool, err error) {
	revokes, announces := g.all()
	var errs []error
	g.mu.Lock()
	for _, st := range append(revokes, announces...) {
		if st.verified {
			continue
		}
		if err := st.Verify(g.keys[st.Issuer]); err != nil {
			errs = append(errs, fmt.Errorf("group registry: statement signature: %w", err))
			g.removeLocked(st)
			continue
		}
		st.verified = true
	}
	ids := slices.Collect(maps.Keys(g.keys))
	g.mu.Unlock()
	g.SetTrust(trust)

	needed := map[identity.DeviceID]bool{g.me: true}
	left, kept := g.all()
	for _, st := range append(left, kept...) {
		needed[st.Issuer], needed[st.Subject] = true, true
	}
	for _, id := range ids {
		// The keys of a known device come from an authenticated session.
		if _, known := trust(id); known {
			needed[id] = true
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range ids {
		if !needed[id] {
			delete(g.keys, id)
			changed = true
		}
	}
	return changed || len(left)+len(kept) != len(revokes)+len(announces), errors.Join(errs...)
}

// removeLocked takes a statement out of its slot.
func (g *Group) removeLocked(st *Statement) {
	if st.IsAnnounce() {
		delete(g.announces, st.Subject)
		return
	}
	delete(g.revokes[st.Subject], st.Issuer)
}

// ---------------------------------------------------------------- storage

type storedStatement struct {
	Body []byte `json:"body"`
	Ed   []byte `json:"ed25519"`
	ML   []byte `json:"mldsa"`
}

type stored struct {
	Version    int               `json:"version"`
	Keys       map[string]Keys   `json:"keys"`
	Statements []storedStatement `json:"statements"`
}

// Marshal serializes the registry (keys and statements).
func (g *Group) Marshal() ([]byte, error) {
	s := stored{Version: 1, Keys: map[string]Keys{}}
	g.mu.Lock()
	for id, k := range g.keys {
		s.Keys[id.String()] = k
	}
	g.mu.Unlock()
	// Every statement: nothing recorded is ever left out of the file.
	revokes, announces := g.all()
	for _, st := range append(revokes, announces...) {
		ss := st.Signed
		s.Statements = append(s.Statements, storedStatement{Body: ss.Body, Ed: ss.SigEd25519, ML: ss.SigMldsa})
	}
	return json.MarshalIndent(s, "", "  ")
}

// Unmarshal loads a registry written by Marshal. Statement structure and
// signatures are checked again with the reloaded keys; trust is evaluated by
// the node when the statements are applied.
func (g *Group) Unmarshal(b []byte) error {
	var s stored
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s.Version != 1 {
		return fmt.Errorf("group registry: unsupported version %d", s.Version)
	}
	var errs []error
	for idStr, k := range s.Keys {
		id, err := identity.ParseDeviceID(idStr)
		if err != nil || k.ID() != id {
			errs = append(errs, fmt.Errorf("group registry: keys of %q do not match", idStr))
			continue
		}
		g.AddKeys(k)
	}
	for _, ss := range s.Statements {
		st, err := Decode(&pb.SignedStatement{Body: ss.Body, SigEd25519: ss.Ed, SigMldsa: ss.ML})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys, ok := g.Keys(st.Issuer)
		if !ok {
			errs = append(errs, fmt.Errorf("group registry: statement issuer %s has no keys", st.Issuer.Short()))
			continue
		}
		if err := st.Verify(keys); err != nil {
			errs = append(errs, fmt.Errorf("group registry: statement signature: %w", err))
			continue
		}
		st.verified = true
		g.mu.Lock()
		cur := g.announces[st.Subject]
		if !st.IsAnnounce() {
			cur = g.revokes[st.Subject][st.Issuer]
		}
		if cur == nil || newer(st, cur) {
			g.put(st)
		}
		g.mu.Unlock()
	}
	g.mu.Lock()
	before := slices.Collect(maps.Keys(g.revokes))
	g.sweepLocked()
	for _, id := range before {
		if len(g.revokes[id]) == 0 {
			g.cleared = append(g.cleared, id)
		}
	}
	g.mu.Unlock()
	return errors.Join(errs...)
}

// Cleared returns the devices that the version which wrote the registry held
// out of the group, and that are in it for this one: up to 0.14.4, a revocation
// taken over from a removed device counted although the user had brought its
// subject back since.
func (g *Group) Cleared() []identity.DeviceID {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.cleared)
}

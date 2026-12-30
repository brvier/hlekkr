package pairing

import (
	"slices"
	"time"

	"hlekkr/core/identity"
)

// Forget deletes the recorded revocations of a device. A member that pairs a
// revoked device again signs an announcement that names them (Announce). An
// untrusted node signs nothing: it forgets them, for itself alone
// (docs/CRYPTO.md §5).
func (g *Group) Forget(subject identity.DeviceID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.revokes, subject)
	g.sweepLocked()
}

// HeardFrom returns the registry that this device would have, had it only ever
// heard the given member describe its group: what it knows itself has no say.
func (g *Group) HeardFrom(member Keys, description []*Statement, now time.Time) *Group {
	own, _ := g.Keys(g.me)
	there := NewGroup(own)
	there.AddKeys(member)
	from := member.ID()
	there.Receive(from, description, func(id identity.DeviceID) (trusted, known bool) { return id == from, id == from }, now)
	return there
}

// OtherGroup returns the devices of the group that a member describes (there),
// for a device that was removed from its own and joins that member. It returns
// nil when it is the same group: the member lifts the revocation of this
// device, or counts one of those that made it (docs/CRYPTO.md §5).
func (g *Group) OtherGroup(member identity.DeviceID, there *Group) map[identity.DeviceID]bool {
	devices := map[identity.DeviceID]bool{member: true}
	for id := range there.announces {
		if id != there.me && !there.Revoked(id) {
			devices[id] = true
		}
	}
	by, back := g.Revocations(g.me), there.Announcement(g.me)
	lifted := func(r *Statement) bool { return back != nil && back.covers(r) }
	if slices.ContainsFunc(by, func(r *Statement) bool { return lifted(r) || devices[r.Issuer] }) {
		return nil
	}
	return devices
}

// Leave forgets all that was said in the group of this device, which was
// removed from it and joins another one. The keys of the devices are no
// statement: they stay.
func (g *Group) Leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.announces)
	clear(g.revokes)
	clear(g.lifted)
	clear(g.waived)
}

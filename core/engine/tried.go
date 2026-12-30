package engine

import (
	"hash/maphash"
	"slices"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
)

// This file is what pulls remember of the names that they looked at without
// bringing them in sync, so as not to begin with them again each time.
//
// A pull gives way to a scan (Interrupt), and another one goes on later. Where
// something changes all the time, none would ever go further than some tens of
// thousands of names that cannot be received now, and what comes after them,
// the deletions first of all, would never be reached. A pull passes over what
// those before it looked at, until one goes to its end.
//
// What no connected device has may still be made of what is here: a file that
// was moved, or copied. Finding out takes as long as receiving a small file, and
// is in vain most of the time. It is done again when a device that has it
// connects, or after something changed here.
//
// Either way, no more than a twentieth of the time goes to looking in vain.

// outcome is why a name that is needed was not brought in sync.
type outcome uint8

const (
	itWaits   outcome = iota + 1 // for a scan, the user, or another name
	isHeld                       // for another network (ErrHeld)
	hasFailed                    // and shows an error
	isKept                       // a directory, until the deletions are done
	nobodyHas                    // it, neither a connected device nor this one
)

// tried is guarded by the lock of the folder.
type tried struct {
	with     []identity.DeviceID // the devices connected
	sequence uint64              // the state of the local index
	seed     maphash.Seed
	left     looks // all but what nobody has
	absent   looks // what nobody has
	// unplaced is what the disk, full or failing, did not take, by its digest,
	// for as long as left is remembered.
	unplaced map[string]bool
	// spent is the time that pulls took for all the names they looked at, and
	// that of the rest after those that went to their end, the last one at
	// ended (zero: the last one did not). A scan that takes long does not
	// count: a pull that gives way to it after each slice has not done more.
	spent time.Duration
	ended time.Time
}

// looks are names that were looked at in vain.
type looks struct {
	names    map[uint64]outcome // by key
	cost     time.Duration      // what looking at them took
	since    time.Duration      // spent, before the first one
	sequence uint64             // when the first one was looked at
}

// begin prepares a pull from the devices connected now. sequence is the state
// of the local index.
func (t *tried) begin(with []identity.DeviceID, now time.Time, sequence uint64) {
	if t.seed == (maphash.Seed{}) {
		t.seed = maphash.MakeSeed()
	}
	if !t.ended.IsZero() {
		t.spent += max(now.Sub(t.ended), 0)
		t.ended = time.Time{}
	}
	if !slices.Equal(t.with, with) || t.over(t.left) {
		t.left, t.unplaced = looks{}, nil // what a device had no time to give may come now
	}
	if t.absent.sequence != sequence && t.over(t.absent) {
		t.absent = looks{}
	}
	t.with, t.sequence = with, sequence
}

// end is for a pull that went to its end: the next one looks at every name, but
// those that nobody has.
func (t *tried) end(now time.Time) { t.left, t.unplaced, t.ended = looks{}, nil, now }

// over reports whether the names of l may be looked at again.
func (t *tried) over(l looks) bool { return t.spent-l.since >= 20*l.cost }

// given reports whether what n asks for can come from a connected device, or
// needs none: a directory has no content.
func (t *tried) given(n index.Need) bool {
	return n.Bytes == 0 || slices.ContainsFunc(t.with, n.Sources.Has)
}

// outcome is what the pulls before this one made of n, 0 if this one is to
// look at it.
func (t *tried) outcome(n index.Need) outcome {
	key := t.key(n)
	if o := t.left.names[key]; o != 0 {
		return o
	}
	if t.absent.names[key] != 0 && !t.given(n) {
		return nobodyHas
	}
	return 0
}

// looked counts the time that a pull took for a name.
func (t *tried) looked(took time.Duration) { t.spent += max(took, 0) }

// note records what a pull made of n, and how long it took in vain.
func (t *tried) note(n index.Need, o outcome, took time.Duration) {
	l := &t.left
	if o == nobodyHas {
		l = &t.absent
	}
	if l.names == nil {
		*l = looks{names: map[uint64]outcome{}, since: t.spent, sequence: t.sequence}
	}
	l.names[t.key(n)] = o
	l.cost += max(took, 0)
}

// key stands for a name and for what is needed of it: some hundreds of
// thousands of names would take too much memory on a phone.
func (t *tried) key(n index.Need) uint64 {
	var h maphash.Hash
	h.SetSeed(t.seed)
	maphash.WriteComparable(&h, n)
	return h.Sum64()
}

func (t *tried) lacks(digest []byte) {
	if t.unplaced == nil {
		t.unplaced = map[string]bool{}
	}
	t.unplaced[string(digest)] = true
}

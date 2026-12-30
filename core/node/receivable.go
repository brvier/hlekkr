package node

import (
	"fmt"
	"maps"
	"sync"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
)

// reading tells how long what was read of an index can be used: as long as
// the index is the same, and while it changes for some times what reading it
// took, so that reading states, which is done all the time, costs little.
type reading struct {
	changes int64
	at      time.Time // real time, as the cost
	cost    time.Duration
}

func (r reading) holds(changes int64, times time.Duration) bool {
	return !r.at.IsZero() && (r.changes == changes || time.Since(r.at) < times*r.cost)
}

// supply remembers whether a content that a folder needs can come now.
type supply struct {
	reading
	links string          // who could give it then (linkedWith)
	aside map[string]bool // the names that did not count
	found bool
}

// incoming remembers whether what a folder needs can come now.
type incoming struct {
	mu sync.Mutex
	supply
	since time.Time // when it was first seen that something can come; zero: nothing can
}

// canReceive reports whether something the folder needs can come now:
// deletions, which need nobody, or contents that a device it is exchanged
// with has and may give. Otherwise what is needed waits for an absent device,
// another network or the user, and the folder is at rest: it neither
// synchronizes nor is stuck. since is from when on it could, as far as was
// seen.
func (r *runner) canReceive(st engine.Status) (can bool, since time.Time, err error) {
	in := &r.incoming
	in.mu.Lock()
	defer in.mu.Unlock()
	switch {
	case r.cfg.Paused || st.NeedFiles+st.NeedDeletions == 0:
	case st.NeedDeletions > 0 && st.PendingDeletions == 0:
		can = true
	default:
		if can, err = r.obtainable(&in.supply, nil); err != nil {
			return false, time.Time{}, err
		}
	}
	if !can {
		in.since = time.Time{}
	} else if in.since.IsZero() {
		in.since = r.n.now()
	}
	return can, in.since, nil
}

// obtainable reports whether a device the folder is exchanged with has, and
// may give, a content it needs, names of aside excepted. s is what was found
// last, which the caller guards.
func (r *runner) obtainable(s *supply, aside map[string]bool) (bool, error) {
	devices, links := r.n.linkedWith(r.cfg.ID)
	if len(devices) == 0 {
		return false, nil
	}
	changes, err := r.changes()
	if err != nil || s.links == links && maps.Equal(s.aside, aside) && s.holds(changes, 10) {
		return s.found, err
	}
	start := time.Now()
	var found bool
	if r.vf != nil {
		found, err = r.vf.Obtainable(devices)
	} else {
		found, err = r.eng.Obtainable(devices, aside)
	}
	if err != nil {
		return false, err
	}
	*s = supply{links: links, aside: aside, found: found,
		reading: reading{changes: changes, at: time.Now(), cost: time.Since(start)}}
	return found, nil
}

// changes counts what was written in the index of the folder.
func (r *runner) changes() (int64, error) {
	if r.store != nil {
		return r.store.Changes()
	}
	return r.db.Changes()
}

// linkedWith lists the devices a folder is exchanged with now. What they can
// give or take is the same while links is: it tells them and the size of the
// files they exchange.
func (n *Node) linkedWith(folder string) (devices []identity.DeviceID, links string) {
	devices = n.model.SharingPeers(folder)
	links = fmt.Sprint(n.model.SizeLimit(folder))
	for _, d := range devices {
		links += fmt.Sprintf(" %s %d", d, n.model.PeerSizeLimit(d, folder))
	}
	return devices, links
}

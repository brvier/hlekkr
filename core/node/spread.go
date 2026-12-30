package node

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
)

// Where the files of a folder are, by what each device announced of them.
// Counting it takes a reading of the whole index, where the versions and the
// contents are: it is done apart from the reading of states, and once for the
// same index.

// spread is where the files of a folder were when they were counted.
type spread struct {
	reading
	// devices, takers and limit are what they were counted for: the devices
	// that keep copies, those that take changes, and the largest size
	// exchanged from here (0: any).
	devices map[identity.DeviceID]model.Trust
	takers  []taker
	limit   int64

	BackupSummary
	// lacking counts, for each device, the files it has not and would take;
	// alone, those of them that no other device has either.
	lacking, alone map[identity.DeviceID]int
}

// spreader counts the spread of a folder.
type spreader struct {
	mu   sync.Mutex // held while the index is read
	last atomic.Pointer[spread]
	ask  chan struct{} // wakes up keepSpread
}

// spreadNow returns where the files of the folder are now.
func (r *runner) spreadNow() (*spread, error) {
	r.spread.mu.Lock()
	defer r.spread.mu.Unlock()
	s := &spread{devices: r.n.folderDevices(r), takers: r.n.takers(r), limit: r.n.model.SizeLimit(r.cfg.ID),
		lacking: map[identity.DeviceID]int{}, alone: map[identity.DeviceID]int{}}
	var err error
	if s.changes, err = r.db.Changes(); err != nil {
		return nil, err
	}
	if last := r.spread.last.Load(); last != nil && last.changes == s.changes && maps.Equal(last.devices, s.devices) &&
		slices.Equal(last.takers, s.takers) && last.limit == s.limit {
		return last, nil
	}
	start := time.Now()
	if err := r.eachLocal("", func(e index.LocalRemotes) bool { s.count(e); return true }); err != nil {
		return nil, err
	}
	s.at, s.cost = time.Now(), time.Since(start)
	r.spread.last.Store(s)
	return s, nil
}

func (s *spread) count(e index.LocalRemotes) {
	fc, ok := copiesOf(e, s.devices)
	if !ok {
		return
	}
	s.add(fc)
	if e.Local.Invalid || s.limit > 0 && fc.Size > s.limit {
		return // it does not leave, or only on another network
	}
	for _, t := range s.takers {
		if !t.takes(e) {
			continue
		}
		s.lacking[t.id]++
		if len(fc.Trusted)+len(fc.Untrusted) == 0 {
			s.alone[t.id]++
		}
	}
}

// keepSpread counts the spread again when it is asked for, a small part of
// the time at most.
func (r *runner) keepSpread() {
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.spread.ask:
		}
		before := r.spread.last.Load()
		s, err := r.spreadNow()
		if err != nil || s == before {
			continue
		}
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(spreadPause * s.cost):
		}
	}
}

const (
	// spreadPause is how long the spread is not counted again, in times of
	// what counting it took.
	spreadPause = 50
	// spreadQuick is what counting it may cost to one who reads states.
	spreadQuick = 20 * time.Millisecond
)

// lastSpread returns where the files of the folder are if counting them is
// quick. Otherwise it is where they were when they were last counted, nil if
// they never were, and they are counted again if anything changed.
func (r *runner) lastSpread() *spread {
	last := r.spread.last.Load()
	if last != nil && last.cost < spreadQuick {
		if now, err := r.spreadNow(); err == nil {
			return now
		}
	}
	signal(r.spread.ask)
	return last
}

// takers lists the devices that take the changes made here: not those that
// only send, nor those that do not keep the folder.
func (n *Node) takers(r *runner) (out []taker) {
	for _, d := range n.devicesOf(r) {
		if s := n.share(r, d.ID); s.Keeps() && !s.SendOnly {
			out = append(out, taker{d.ID, s.ReceiveOnly})
		}
	}
	return out
}

// tellSpread completes the state of a folder with the files that the other
// devices have not.
func (n *Node) tellSpread(r *runner, fs *FolderStatus) {
	s := r.lastSpread()
	if s == nil {
		return
	}
	fs.Nowhere = s.Nowhere
	fs.Undelivered, fs.alone = map[string]int{}, map[string]int{}
	sharing := n.model.SharingPeers(r.cfg.ID)
	for d, count := range s.lacking {
		if !slices.Contains(sharing, d) {
			fs.Undelivered[d.String()] = count
		}
	}
	for d, count := range s.alone {
		fs.alone[d.String()] = count
	}
}

package engine

import (
	"bytes"
	"slices"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

type decisionKind int

const (
	decideNone decisionKind = iota
	decideUpdate
	decideConflict
	// decideDeleted: the others have deleted what this device has no entry
	// for. Nothing is needed, it is only to be recorded (settleUnheld).
	decideDeleted
)

// candidate is one distinct version of a file and the devices holding it.
type candidate struct {
	fi      *pb.FileInfo
	devices []identity.DeviceID
	local   bool
}

// decision is what must happen to one name.
type decision struct {
	kind   decisionKind
	local  *pb.FileInfo
	winner candidate
	losers []candidate // conflict: every other maximal version
	merged *pb.Vector  // conflict: version recorded once resolved
	// renew: the result needs a version later than merged, which an entry
	// that did not win already has.
	renew bool
	// saveLocal: in a receive-only folder, the winner was not made from what
	// the file holds, which is kept as a conflict copy, on this device only,
	// and never sent.
	saveLocal bool
}

// wins reports whether a beats b in a conflict (SPEC.md §8): a modification
// beats a deletion, a directory beats a file or a link, since what it holds
// has no place in a conflict copy, the most closed of two directories beats
// the other, then the newest modification time, then the one that says its
// permissions, which not every device knows, then the highest author ID; the
// version encoding breaks the remaining ties so that every device picks the
// same winner.
func wins(a, b *pb.FileInfo) bool {
	if a.Deleted != b.Deleted {
		return !a.Deleted
	}
	dir := a.Type == pb.FileType_DIRECTORY
	if !a.Deleted && dir != (b.Type == pb.FileType_DIRECTORY) {
		return dir
	}
	if dir && !a.Deleted {
		// The date of a directory is that of the last name put in it, and
		// says nothing of its permissions: what someone has closed is not
		// opened by a device that did not know it yet.
		if oa, ob := openness(a), openness(b); oa != ob {
			return oa < ob
		}
	}
	if a.ModifiedNs != b.ModifiedNs {
		return a.ModifiedNs > b.ModifiedNs
	}
	if known := a.Permissions != 0; known != (b.Permissions != 0) {
		return known
	}
	if a.ModifiedBy != b.ModifiedBy {
		return a.ModifiedBy > b.ModifiedBy
	}
	if c := bytes.Compare(vectorBytes(a.Version), vectorBytes(b.Version)); c != 0 {
		return c > 0
	}
	return bytes.Compare(entryKey(a), entryKey(b)) > 0
}

// openness ranks directories by what their permissions let the others do:
// everybody first, then the group. Those that are not known come last.
func openness(dir *pb.FileInfo) uint32 {
	if dir.Permissions == 0 {
		return 0o100
	}
	return dir.Permissions&7<<3 | dir.Permissions>>3&7
}

func vectorBytes(v *pb.Vector) []byte {
	b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(index.Normalize(index.Clone(v)))
	return b
}

// entryKey is the canonical encoding of what an entry says about a file,
// without the fields that legitimately differ between devices (sequence,
// validity) and without the version, compared separately.
func entryKey(fi *pb.FileInfo) []byte {
	c := proto.Clone(fi).(*pb.FileInfo)
	c.Sequence = 0
	c.Invalid = false
	c.Version = nil
	b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(c)
	return b
}

// sameEntry reports whether two entries with equal versions really are the
// same. A version vector does not identify a state on its own: conflict
// resolution merges vectors without a new event, so two devices that
// resolved different (partially known) sets of versions can reach the same
// vector with different contents. Such entries are treated as concurrent.
func sameEntry(a, b *pb.FileInfo) bool {
	return bytes.Equal(entryKey(a), entryKey(b))
}

// sameContent reports whether two entries describe the same data, so that a
// concurrent pair needs no conflict copy.
func sameContent(a, b *pb.FileInfo) bool {
	if a.Deleted != b.Deleted {
		return false
	}
	if a.Deleted {
		return true
	}
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case pb.FileType_DIRECTORY:
		return true
	case pb.FileType_SYMLINK:
		return a.SymlinkTarget == b.SymlinkTarget
	default:
		return a.Size == b.Size && sameBlocks(a.Blocks, b.Blocks)
	}
}

// decide compares the local entry with every remote entry of a name.
func (f *Folder) decide(name string, local *pb.FileInfo, remotes []index.RemoteEntry) decision {
	d := f.compare(name, local, remotes)
	switch {
	case d.kind == decideNone:
	case local == nil && d.winner.fi.Deleted:
		d.kind = decideDeleted
	case f.cfg.Type == SendOnly:
		return decision{local: local} // nothing is received
	}
	return d
}

func (f *Folder) compare(name string, local *pb.FileInfo, remotes []index.RemoteEntry) decision {
	d := decision{local: local}
	if f.cfg.Type == SendOnly && local != nil || f.ignored(name) {
		return d
	}
	var cands []candidate
	add := func(fi *pb.FileInfo, dev *identity.DeviceID) {
		for i := range cands {
			if index.VectorEqual(cands[i].fi.Version, fi.Version) && sameEntry(cands[i].fi, fi) {
				if dev != nil {
					cands[i].devices = append(cands[i].devices, *dev)
				} else {
					cands[i].local = true
				}
				return
			}
		}
		c := candidate{fi: fi}
		if dev != nil {
			c.devices = []identity.DeviceID{*dev}
		} else {
			c.local = true
		}
		cands = append(cands, c)
	}
	switch {
	case local == nil:
	case !local.Invalid:
		add(local, nil)
	case !local.Deleted && f.cfg.Type != ReceiveOnly:
		// Changed while the folder was receive-only: nothing takes its
		// place before the next scan has given it a version (ownVersion).
		return d
	}
	for i := range remotes {
		if remotes[i].File.Invalid {
			continue
		}
		add(remotes[i].File, &remotes[i].Device)
	}
	if len(cands) == 0 {
		return d
	}
	var maximal []candidate
	for i, c := range cands {
		dominated := false
		for j, o := range cands {
			if i != j && index.Compare(o.fi.Version, c.fi.Version) == index.Greater {
				dominated = true
				break
			}
		}
		if !dominated {
			maximal = append(maximal, c)
		}
	}
	if f.cfg.Type == ReceiveOnly {
		return f.follow(d, maximal, remotes)
	}
	if len(maximal) == 1 {
		g := maximal[0]
		if g.local {
			return d
		}
		d.kind = decideUpdate
		d.winner = g
		return d
	}
	// The version is merged from every concurrent one, as for a conflict;
	// but a version another one was made from loses without a conflict
	// copy, whatever its date: nothing it holds is missing from the other
	// (ancestry.go). When a single one is left, nothing else changes.
	vs := []*pb.Vector{}
	for _, c := range maximal {
		vs = append(vs, c.fi.Version)
	}
	all := maximal
	maximal = notSuperseded(maximal)
	sortWinnerFirst(maximal)
	d.kind = decideConflict
	d.winner = rememberReturn(maximal[0], all)
	d.losers = maximal[1:]
	if local != nil {
		vs = append(vs, local.Version)
	}
	d.merged = index.Merge(vs...)
	// A device would adopt the winner under the version it has; an untrusted
	// node, which cannot tell them apart, or a device that decides by the
	// rules of another version of this program, would keep its entry for ever.
	d.renew = slices.ContainsFunc(all, func(c candidate) bool {
		return index.VectorEqual(c.fi.Version, d.merged) && !sameEntry(c.fi, d.winner.fi)
	})
	return d
}

func sortWinnerFirst(cands []candidate) {
	slices.SortFunc(cands, func(a, b candidate) int {
		switch {
		case wins(a.fi, b.fi):
			return -1
		case wins(b.fi, a.fi):
			return 1
		}
		return 0
	})
}

// needOf converts a decision to the stored need summary.
func needOf(d decision) *index.Need {
	switch d.kind {
	case decideUpdate:
		g := d.winner.fi
		return &index.Need{Name: g.Name, Deletion: g.Deleted, Bytes: g.Size}
	case decideConflict:
		return &index.Need{Name: d.winner.fi.Name, Deletion: d.winner.fi.Deleted, Bytes: d.winner.fi.Size}
	}
	return nil
}

// sourcesOf lists the devices with a version that this one lacks.
func sourcesOf(local *pb.FileInfo, remotes []index.RemoteEntry) (out []identity.DeviceID) {
	for _, r := range remotes {
		if r.File.Invalid {
			continue // not for the others
		}
		if local != nil {
			if c := index.Compare(r.File.Version, local.Version); c != index.Greater && c != index.Concurrent {
				continue
			}
		}
		out = append(out, r.Device)
	}
	return out
}

// RefreshNeeds recomputes the need status of every name whose local or
// remote entries changed.
func (f *Folder) RefreshNeeds() error {
	return f.refreshNeedsLocked()
}

func (f *Folder) refreshNeedsLocked() error {
	for {
		names, err := f.db.DirtyNames(500)
		if err != nil || len(names) == 0 {
			return err
		}
		// Nothing was needed until now: what these names bring has waited
		// since now, however long ago the last pull was (LastProgress).
		// Noted before the needs are written, so that no reader sees them
		// with the older time.
		has, err := f.db.HasNeeds()
		if err != nil {
			return err
		}
		if !has {
			f.progressed()
		}
		err = f.db.Update(func(tx *index.Tx) error {
			for _, name := range names {
				local, err := tx.Local(name)
				if err != nil {
					return err
				}
				remotes, err := tx.Remotes(name)
				if err != nil {
					return err
				}
				d := f.decide(name, local, remotes)
				if d.kind == decideDeleted {
					if err := tx.PutUnheld(name, f.now()); err != nil {
						return err
					}
				}
				need := needOf(d)
				if need != nil {
					need.Sources = index.SourcesOf(sourcesOf(local, remotes)...)
				}
				if err := tx.SetNeed(name, need); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
}

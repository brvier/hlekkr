package engine

import (
	"slices"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// A receive-only folder follows the others and adds nothing (SPEC.md §8).
// What is changed in it keeps the version it was made from and is flagged
// invalid (stampVersion): it is not a version, the others never apply it,
// and it never counts among theirs.

// follow is decide for a receive-only folder, among the versions no other
// one replaces: the one that wins is taken as it is. The conflict is left to
// the devices that send, which resolve it for everyone: a version merged
// here would replace theirs on their own disks, while the copy of the losing
// one, made here, would never reach them.
//
// When this folder holds the losing one, it keeps it beside the other, for
// itself: the device that made it may never come back, or only receive by now.
// The copy that a device that sends makes has the same name: it is that one
// from then on.
//
// Where only untrusted nodes are met, nobody resolves anything, as a node
// keeps the version it has: what was made here while the folder still sent
// gives way to it, whichever wins.
func (f *Folder) follow(d decision, maximal []candidate, remotes []index.RemoteEntry) decision {
	kept := notSuperseded(maximal)
	here := slices.ContainsFunc(kept, func(c candidate) bool { return c.local })
	if !slices.ContainsFunc(remotes, func(r index.RemoteEntry) bool { return !r.Sealed }) {
		own := func(c candidate) bool { return c.local && len(c.devices) == 0 }
		if others := slices.DeleteFunc(slices.Clone(maximal), own); len(others) > 0 {
			kept = notSuperseded(others)
		}
	}
	sortWinnerFirst(kept)
	g, local := kept[0], d.local
	switch {
	case g.local:
		return d
	case local != nil && local.Invalid:
		switch index.Compare(g.fi.Version, local.Version) {
		case index.Equal:
			// Neither the date nor the permissions count (applyGlobal).
			if !sameContent(local, g.fi) {
				return d
			}
		case index.Lesser:
			return d
		default:
			d.saveLocal = !madeFrom(g.fi, local)
		}
	default:
		d.saveLocal = here
	}
	d.kind = decideUpdate
	d.winner = g
	return d
}

// unsent reports whether the entry fi is a change made while the folder was
// receive-only, which it is not any more: the scan settles it.
func (f *Folder) unsent(fi *pb.FileInfo) bool { return fi.Invalid && f.cfg.Type != ReceiveOnly }

// ownVersion gives a version to fi, what the disk holds under a name whose
// entry prev is unsent: the one prev was made from if fi says the same, a
// new one otherwise.
func (f *Folder) ownVersion(prev, fi *pb.FileInfo) (*pb.FileInfo, error) {
	remotes, err := f.db.Remotes(prev.Name)
	if err != nil {
		return nil, err
	}
	for _, r := range remotes {
		base := r.File
		if base.Invalid || !index.VectorEqual(base.Version, prev.Version) {
			continue
		}
		if sameContent(fi, base) &&
			(!f.syncPerm() || base.Permissions == 0 || base.Permissions == fi.Permissions) &&
			(fi.Type != pb.FileType_FILE || f.sameDate(base.ModifiedNs, fi.ModifiedNs)) {
			return proto.Clone(base).(*pb.FileInfo), nil
		}
		if !f.readsPerm() && fi.Type == base.Type {
			fi.Permissions = base.Permissions // prev may have those of the disk
		}
	}
	f.stampVersion(prev, fi)
	return fi, nil
}

// notHere is the entry of a name that this device has nothing under, and
// says nothing about: what the others hold is received again.
func notHere(prev *pb.FileInfo) *pb.FileInfo {
	return &pb.FileInfo{Name: prev.Name, Type: prev.Type, Deleted: true, Invalid: true}
}

// isNotHere reports whether fi is such an entry.
func isNotHere(fi *pb.FileInfo) bool {
	return fi.Invalid && fi.Deleted && len(fi.GetVersion().GetCounters()) == 0
}

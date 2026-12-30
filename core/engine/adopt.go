package engine

import (
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// announced returns the entry by which another device has announced what fi
// says the disk holds, if it comes after prev, what was known here until now.
// It returns nil if there is none: fi is a change made here.
//
// This device has stopped between putting that in place and recording it. A
// version of its own would compete with what the others do next: undo a change
// there, and each file has a conflict copy; restore a file deleted there, and
// it is deleted again.
func (f *Folder) announced(prev, fi *pb.FileInfo, remotes []index.RemoteEntry) *pb.FileInfo {
	for _, r := range remotes {
		g := r.File
		if g.Invalid || !sameContent(g, fi) ||
			prev != nil && index.Compare(g.Version, prev.Version) != index.Greater {
			continue
		}
		if !g.Deleted {
			if f.readsPerm() && g.Permissions != 0 && g.Permissions != fi.Permissions ||
				g.Type == pb.FileType_FILE && !f.sameDate(g.ModifiedNs, fi.ModifiedNs) {
				continue
			}
		}
		// All of it, its date included: two entries that differ under one
		// version pass for concurrent changes.
		return g
	}
	return nil
}

package node

import (
	"path"
	"slices"
	"strings"

	"hlekkr/core/engine"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// originalsGone lists, among the copies that a list of problems names one by
// one (maxSameProblems, or one more), those whose original does not exist any
// more: the copy is the only version left, there is nothing to choose. The
// state is read often, and must not wait for the disk of the folder: the index
// alone is asked.
func (r *runner) originalsGone(copies []string) (gone []string) {
	for _, name := range copies[:min(len(copies), maxSameProblems+1)] {
		original, ok := engine.ConflictOrigin(name)
		// The copy of a very long name tells only the start of it, then "~"
		// and a digest: its original may be there, under the whole name.
		if !ok || strings.Contains(path.Base(original), "~") {
			continue
		}
		if r.gone(original) {
			gone = append(gone, name)
		}
	}
	return gone
}

// gone reports whether a file does not exist any more: this device has none
// under that name, and none is still to come from another one. As for the
// engine, a version older than another one does not count, nor does the file
// that a device keeps for itself.
func (r *runner) gone(name string) bool {
	here, err := r.db.Local(name)
	if err != nil || here != nil && !here.Deleted {
		return false
	}
	elsewhere, err := r.db.Remotes(name)
	if err != nil {
		return false
	}
	known := []*pb.Vector{here.GetVersion()}
	for _, e := range elsewhere {
		if !e.File.Invalid {
			known = append(known, e.File.Version)
		}
	}
	return !slices.ContainsFunc(elsewhere, func(e index.RemoteEntry) bool {
		older := slices.ContainsFunc(known, func(v *pb.Vector) bool { return index.Compare(v, e.File.Version) == index.Greater })
		return !e.File.Deleted && !e.File.Invalid && !older
	})
}

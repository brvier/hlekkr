package engine

import (
	"io/fs"
	"slices"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// The deletion of a file that this device never had is also its own: what its
// user puts under that name one day comes after it, and another device that
// still has the file may meet no other than this one. It is recorded as the
// others made it. Nothing is done on the disk, so it is no need, and no
// deletion of this folder.
//
// Only what the disk has not is recorded. A file that is there already, and
// that no scan has read yet, may be an old copy of the one that was deleted
// (docs/DECISIONS.md D62): the scan says so, unless it came after the deletion
// was heard of (madeAfter).

// unheldPage is how many of these deletions are recorded at once.
const unheldPage = 1000

// settleUnheld records the deletions of the names that this device has no
// entry for and nothing under. The others wait: for the scan that reads what
// is there, or for a disk that is away.
//
// A folder that has never held anything, in an empty directory, may have been
// set up before its disk was mounted (setUpAgain): nothing is recorded of it
// until something is there.
func (f *Folder) settleUnheld() (err error) {
	recorded := 0
	defer func() {
		if recorded > 0 {
			f.event(EventLocalIndexChange, "", "", recorded)
		}
	}()
	mounts, err := f.nestedMounts()
	if err != nil {
		return err
	}
	for after := ""; ; {
		names, err := f.db.UnheldNames(after, unheldPage)
		if err != nil || len(names) == 0 {
			return err
		}
		if after == "" && f.db.Sequence() == 0 {
			if bare, err := f.holdsNothing(); err != nil || bare {
				return err
			}
		}
		free, err := f.free(names, mounts)
		if err != nil {
			return err
		}
		last, n := names[len(names)-1], 0
		err = f.db.Update(func(tx *index.Tx) error {
			waiting, err := tx.Unheld(after, last)
			if err != nil {
				return err
			}
			for _, w := range waiting {
				d := f.decide(w.Name, w.Local, w.Remotes)
				if d.kind == decideDeleted {
					if !free[w.Name] {
						continue
					}
					if err := tx.PutLocal(f.deletionOf(d)); err != nil {
						return err
					}
					if err := tx.SetNeed(w.Name, nil); err != nil {
						return err
					}
					n++
				}
				if err := tx.ForgetUnheld(w.Name); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		after, recorded = last, recorded+n
	}
}

// deletionOf is the entry to record for d, the deletion of a name that has
// none.
func (f *Folder) deletionOf(d decision) *pb.FileInfo {
	fi := proto.Clone(d.winner.fi).(*pb.FileInfo)
	switch {
	case d.renew:
		fi.Version = f.nextVersion(d.merged)
	case d.merged != nil:
		fi.Version = d.merged
	}
	return fi
}

// free returns those of names that nothing has on the disk. What cannot be
// looked at is not among them.
func (f *Folder) free(names []string, mounts map[string][]byte) (map[string]bool, error) {
	out := map[string]bool{}
	listed := newListings(f.fs)
	for _, name := range names {
		if f.onAwayDisk(name, mounts) {
			continue
		}
		_, err := f.fs.Lstat(name)
		if err == nil && listed.folds {
			there, _, lerr := listed.has(name)
			out[name] = !there && lerr == nil
			continue
		}
		out[name] = isAbsent(err)
	}
	// The disk may have gone while it was looked at.
	return out, f.checkRoot()
}

// madeAfter returns the deletion that what st describes was made after: this
// device had no entry for its name, that the others had deleted, and knew it
// before that file was put there. It returns nil if there is none.
func (f *Folder) madeAfter(name string, st fs.FileInfo, remotes []index.RemoteEntry) (*pb.FileInfo, error) {
	if !slices.ContainsFunc(remotes, func(r index.RemoteEntry) bool { return r.File.Deleted }) {
		return nil, nil
	}
	since, err := f.db.UnheldSince(name)
	if err != nil || since == 0 || fsys.ChangeTime(st) <= since {
		return nil, err
	}
	d := f.decide(name, nil, remotes)
	if d.kind != decideDeleted {
		return nil, nil
	}
	return f.deletionOf(d), nil
}

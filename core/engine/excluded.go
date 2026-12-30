package engine

import (
	"errors"
	"path"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/protocol/pb"
)

// ctimeExcluded is recorded instead of a change time with the entry of a name
// that an exclusion covers since it was indexed. The entry is invalid, under
// the version it had: the other devices keep the file and no longer count on
// this one for it. This tells it from a change made in a receive-only folder.
const ctimeExcluded = -1

// excludedEntry is the entry that replaces prev, whose name is excluded now,
// nil if it has nothing to change: nobody counts on it already.
func excludedEntry(prev *pb.FileInfo) *pb.FileInfo {
	if prev.Deleted || prev.Invalid {
		return nil
	}
	fi := proto.Clone(prev).(*pb.FileInfo)
	fi.Invalid = true
	return fi
}

// includedEntry is the entry of a name that is not excluded any more and
// whose file is still what prev says: valid again under the same version.
func includedEntry(prev *pb.FileInfo) *pb.FileInfo {
	fi := proto.Clone(prev).(*pb.FileInfo)
	fi.Invalid = false
	return fi
}

// absentEntry is the entry of a name whose file is not there any more. It is
// a deletion, unless the name was excluded or the folder receive-only until
// now: what happened to the file then was not for the others to know, and it
// is received again from them.
func (f *Folder) absentEntry(prev *pb.FileInfo, ctime int64) (*pb.FileInfo, error) {
	if ctime == ctimeExcluded || f.unsent(prev) {
		return notHere(prev), nil
	}
	fi := &pb.FileInfo{Name: prev.Name, Type: prev.Type, Deleted: true, ModifiedNs: f.now().UnixNano()}
	remotes, err := f.db.Remotes(prev.Name)
	if err != nil {
		return nil, err
	}
	if g := f.announced(prev, fi, remotes); g != nil {
		return g, nil
	}
	f.stampVersion(prev, fi)
	return fi, nil
}

// keptForExcluded reports whether dir holds something, and nothing that is
// synchronized. Deleted on another device, such a directory stays here: its
// deletion is recorded, and the scan does not take it for a new one. gone are
// the directories whose deletion the index is about to know.
func (f *Folder) keptForExcluded(dir string, gone map[string]bool) (bool, error) {
	entries, err := f.fs.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		if f.ignored(name) {
			continue
		}
		if !e.IsDir() {
			return false, nil
		}
		if !gone[name] {
			if local, err := f.db.Local(name); err != nil || local == nil || !local.Deleted {
				return false, err
			}
		}
		if kept, err := f.keptForExcluded(name, gone); err != nil || !kept {
			return false, err
		}
	}
	return len(entries) > 0, nil
}

// leaves reports whether the directory name, which could not be removed for
// the reason err, stays for what is excluded in it.
func (p *puller) leaves(name string, err error) bool {
	if notEmpty := (notEmptyError{}); !errors.As(err, &notEmpty) {
		return false
	}
	kept, err := p.f.keptForExcluded(name, p.left)
	if err != nil || !kept {
		return false
	}
	p.left[name] = true
	return true
}

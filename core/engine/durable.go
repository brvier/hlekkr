package engine

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"

	"hlekkr/core/fsys"
	"hlekkr/core/protocol/pb"
)

// fewEntries is how many files and directories are synced one at a time. For
// more, syncing the whole filesystem costs less, where that can be done.
const fewEntries = 15

// durable puts on the disk what a batch of entries says, before the index
// records them and the other devices hear of them. What a user saves may stay
// in memory for half a minute, names and permissions too. If the index were
// ahead of its disk, the first scan after a power cut would take the older
// contents it finds for new ones and the missing files for deleted ones, and
// spread that over the good copies of the other devices.
//
// The files in placed were synced before they took their name, which is all
// that is left to sync. dirs are other directories whose names changed.
//
// It returns the entries to leave out of the index: those the disk refuses,
// with the reason, and with a nil error those whose file has gone meanwhile,
// which the next scan looks at. spoiled are entries to record although the
// disk has refused a part of the content of their file, with the reason
// (spoil).
func (f *Folder) durable(disk heldDisk, entries []*pb.FileInfo, placed, dirs map[string]bool) (left, spoiled map[string]error, err error) {
	var files []string
	folders := map[string]bool{}
	maps.Copy(folders, dirs)
	holder := map[string]string{} // the directory where the name of an entry is, or was
	for _, fi := range entries {
		dir := parentOf(fi.Name)
		for fi.Deleted && dir != "." && !f.isDir(dir) {
			dir = parentOf(dir)
		}
		holder[fi.Name], folders[dir] = dir, true
		switch {
		case fi.Deleted:
		case fi.Type == pb.FileType_DIRECTORY:
			folders[fi.Name] = true
		case fi.Type == pb.FileType_FILE && !placed[fi.Name]:
			files = append(files, fi.Name)
		}
	}
	failed, spoiled, err := f.syncNames(files, slices.Sorted(maps.Keys(folders)))
	if err == nil {
		// If the disk has left, the directory it was mounted on has taken the
		// syncs of the names, which say nothing of it.
		err = disk.check()
	}
	if err != nil {
		return nil, nil, err
	}
	left = map[string]error{}
	judged := map[string]bool{} // directories whose error is that of their entries
	for _, fi := range entries {
		dir := holder[fi.Name]
		judged[dir] = true
		switch err := cmp.Or(failed[fi.Name], failed[dir]); {
		case err == nil:
			continue
		case fsys.IsNotExist(err):
			left[fi.Name] = nil
			f.requestRescan()
		default:
			left[fi.Name] = notTaken(err)
		}
		delete(spoiled, fi.Name)
	}
	for dir := range dirs {
		if err := failed[dir]; err != nil && !judged[dir] && !fsys.IsNotExist(err) {
			return nil, nil, err
		}
	}
	return left, spoiled, nil
}

func notTaken(err error) error { return fmt.Errorf("the disk did not take it: %w", err) }

func (f *Folder) isDir(name string) bool {
	st, err := f.fs.Lstat(name)
	return err == nil && st.IsDir()
}

// syncNames makes files and directories durable. It returns the error of each
// one that is not, and of each file that is but for its content.
func (f *Folder) syncNames(files, folders []string) (failed, spoiled map[string]error, err error) {
	root, err := f.fs.Lstat(".")
	if err != nil {
		return nil, nil, err
	}
	// An error of the whole, which may come from anything else on the same
	// disk, says nothing of these: they are then asked one by one.
	whole := len(files)+len(folders) > fewEntries && f.fs.SyncAll() == nil
	sync := func(name string, st fs.FileInfo) error {
		done := whole && fsys.Device(st) == fsys.Device(root) // unlike a disk mounted inside the folder
		var err error
		switch {
		case !done:
			err = f.fs.SyncFile(name)
		case st.Mode().IsRegular():
			err = f.fs.WriteError(name)
		}
		if errors.Is(err, fs.ErrPermission) {
			// The permissions it has just received keep even its owner
			// from opening it.
			if done {
				return nil
			}
			if err = f.fs.SyncAll(); errors.Is(err, errors.ErrUnsupported) {
				err = nil
			}
		}
		return err
	}
	failed, spoiled = map[string]error{}, map[string]error{}
	for _, name := range slices.Concat(files, folders) {
		st, err := f.fs.Lstat(name)
		if err == nil && st.Mode()&fs.ModeSymlink != 0 {
			err = fs.ErrNotExist // it has just been replaced by a link
		}
		if err != nil {
			failed[name] = err
			continue
		}
		r, refused := f.refused[name]
		refused = refused && r.was == stateOf(st)
		err = sync(name, st)
		if st.Mode().IsRegular() && storageError(err) && ofContent(err) {
			// Asked again, the system answers for the rest of the file: its
			// name, its size and its date.
			r, refused = refusal{err: err}, true
			err = f.fs.SyncFile(name)
			r.was = f.stateOf(name)
		}
		if refused {
			f.refused[name] = r
		} else {
			delete(f.refused, name)
		}
		switch {
		case err != nil:
			failed[name] = err
		case refused:
			spoiled[name] = r.err
		}
	}
	if !whole {
		err = f.fs.SyncDir(".") // for a Mac's disk, the end of all of them
	}
	return failed, spoiled, err
}

// ofContent reports whether err is what the disk answered about the content
// of that very file. One met while it was opened, or while everything was
// synced, says nothing of it: the disk is asked again the next time.
func ofContent(err error) bool {
	pe := (*fs.PathError)(nil)
	return errors.As(err, &pe) && pe.Op == "sync"
}

// refusal is what a disk answered about a file whose content it did not take,
// and that file as the sync left it. The system says so once: asked again, it
// answers that all is well, while the content is still in memory only.
type refusal struct {
	was fileState
	err error
}

// fileState tells whether a file is still as it was.
type fileState struct {
	Size     int64 `json:"size"`
	Modified int64 `json:"modified"`
	Changed  int64 `json:"changed"`
}

func stateOf(st fs.FileInfo) fileState {
	return fileState{st.Size(), modified(st), fsys.ChangeTime(st)}
}

// stateOf is the state of the file name holds, zero if there is none.
func (f *Folder) stateOf(name string) fileState {
	st, err := f.fs.Lstat(name)
	if err != nil {
		return fileState{}
	}
	return stateOf(st)
}

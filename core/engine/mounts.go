package engine

import (
	"errors"
	"io/fs"
	"strings"

	"hlekkr/core/fsys"
)

// mountMeta starts the keys that keep the directories of the folder on which
// another disk was found mounted, each followed by its name.
const mountMeta = "mount:"

func (f *Folder) nestedMounts() (map[string][]byte, error) { return f.db.MetaUnder(mountMeta) }

// mounts follows the disks mounted inside the folder while it is scanned.
type mounts struct {
	f     *Folder
	disk  heldDisk          // that of the folder
	known map[string][]byte // by the directory they are mounted on
	met   map[string]bool
}

func (f *Folder) newMounts(disk heldDisk) (*mounts, error) {
	known, err := f.nestedMounts()
	return &mounts{f: f, disk: disk, known: known, met: map[string]bool{}}, err
}

// errMountAway says why the files of a directory are left as they were.
var errMountAway = errors.New("a disk was mounted here and is not any more: mount it again, " +
	"or delete this directory to delete its files on every device")

// enter reports whether the walk may go into the directory name, which e
// describes and whose parent is on the device parent. A disk that was mounted
// there and is not any more has taken its files with it: nobody deleted them.
func (m *mounts) enter(name string, e fs.FileInfo, parent uint64) (bool, error) {
	device, known := fsys.Device(e), m.known[name] != nil
	mounted := device != parent && device != 0 && parent != 0
	if mounted { // or the disk of the folder itself is not what it was
		if err := m.disk.check(); err != nil {
			return false, err
		}
	}
	if known || mounted {
		m.met[name] = true
	}
	switch {
	case mounted && !known:
		// Noted before anything it holds is indexed.
		m.known[name] = []byte{1}
		return true, m.f.db.SetMeta(mountMeta+name, m.known[name])
	case mounted || !known:
		return true, nil
	}
	moved, err := m.movedHere(name)
	if err != nil {
		return false, err
	}
	if !moved {
		// Not under the name of the directory, which is as it should be:
		// receiving it clears the errors of its name.
		m.f.scanError(name+"/", errMountAway)
		return false, nil
	}
	return true, m.forget(name)
}

// movedHere reports whether the directory name holds itself, now, everything
// the index knows of the disk that was mounted on it.
func (m *mounts) movedHere(name string) (bool, error) {
	for after := name + "/"; ; {
		page, more, err := m.f.db.LocalAfter(after, scanPage)
		if err != nil {
			return false, err
		}
		for _, e := range page {
			if !strings.HasPrefix(e.Info.Name, name+"/") {
				return true, nil
			}
			if !e.Info.Deleted && !m.f.ignored(e.Info.Name) && !m.f.asIndexed(e.Info) {
				return false, nil
			}
		}
		if !more {
			return true, nil
		}
		after = page[len(page)-1].Info.Name
	}
}

func (m *mounts) forget(name string) error {
	delete(m.known, name)
	return m.f.db.SetMeta(mountMeta+name, nil)
}

// forgetGone forgets, at the end of a scan, the disks whose directory the
// walk has not met: it was deleted, or it is excluded.
func (m *mounts) forgetGone() error {
	for name := range m.known {
		if m.met[name] {
			continue
		}
		if _, err := m.f.fs.Lstat(name); !fsys.IsNotExist(err) && !m.f.ignored(name) {
			continue // in a directory that could not be read
		}
		if err := m.forget(name); err != nil {
			return err
		}
	}
	return nil
}

// onAwayDisk reports whether name belongs to a disk that was mounted inside
// the folder and is not now: what is written there would be under the disk
// once it is back, and look deleted.
func (f *Folder) onAwayDisk(name string, mounts map[string][]byte) bool {
	for dir := range mounts {
		if name != dir && !strings.HasPrefix(name, dir+"/") {
			continue
		}
		st, err := f.fs.Lstat(dir)
		if err != nil {
			continue
		}
		if above, err := f.fs.Lstat(parentOf(dir)); err == nil && fsys.Device(st) == fsys.Device(above) {
			return true
		}
	}
	return false
}

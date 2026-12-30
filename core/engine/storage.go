package engine

import (
	"io/fs"
	"math"
	"os"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/protocol/pb"
)

// storage is what the disk of a folder makes of the permissions and the dates
// it is given. A disk for Windows, a memory card or the shared storage of a
// phone shows permissions of its own, and rounds dates. Those are not what
// somebody gave to the files: they are neither recorded nor sent.
type storage struct {
	noPerm       bool
	step         time.Duration // of its dates, 0 if it keeps them as they are
	first, last  int64         // what it makes of the first and of the last date of the index
	tellsChanges bool          // it says when something happened to a file, whatever the date of the file
}

// dateSteps are those of NTFS, of some network disks, of exFAT, of older Mac
// disks and of FAT.
var dateSteps = []time.Duration{100, time.Microsecond, time.Millisecond, 10 * time.Millisecond, time.Second, 2 * time.Second}

// learnStorage finds out what the disk keeps, once for as long as the root is
// there. Where that fails, the disk is full or read only: it is tried again
// the next time, and nothing is made of permissions and dates until then.
func (f *Folder) learnStorage() {
	f.stMu.Lock()
	missing := f.rootMissing
	f.stMu.Unlock()
	if missing {
		f.storage.Store(nil) // another disk may come in its place
		return
	}
	if f.storage.Load() == nil {
		if s, err := f.tryStorage(); err == nil {
			f.storage.Store(s)
		}
	}
}

// tryStorage gives permissions and a date to a file of the reserved directory
// and looks at what they have become.
func (f *Folder) tryStorage() (*storage, error) {
	const name = brand.ReservedDir + "/trial"
	w, err := f.fs.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.fs.Remove(name)
	if err := w.Close(); err != nil {
		return nil, err
	}
	// Some disks refuse what they cannot keep, others say nothing. It is given
	// twice: one refusal may come from anything else.
	kept := map[fs.FileMode]bool{}
	for _, perm := range []fs.FileMode{0o755, 0o600, 0o755, 0o600} {
		if err := f.fs.Chmod(name, perm); storageError(err) {
			return nil, err
		}
		st, err := f.fs.Lstat(name)
		if err != nil {
			return nil, err
		}
		if st.Mode().Perm() == perm {
			kept[perm] = true
		}
	}
	s := &storage{noPerm: len(kept) < 2, first: -lastDate, last: lastDate}
	shown := func(date int64) (int64, error) {
		if err := f.fs.Chtimes(name, time.Unix(0, date)); err != nil {
			return 0, err
		}
		st, err := f.fs.Lstat(name)
		if err != nil {
			return 0, err
		}
		return modified(st), nil
	}
	date := time.Date(2001, 2, 3, 4, 5, 7, 987654321, time.UTC).UnixNano()
	got, err := shown(date)
	if err != nil {
		return nil, err
	}
	st, err := f.fs.Lstat(name)
	if err != nil {
		return nil, err
	}
	// A disk that has no change times shows the dates in their place: some do
	// so only once they were removed, and are among those that round them.
	changed := fsys.ChangeTime(st)
	s.tellsChanges = got == date && changed != 0 && changed != date
	if got != date {
		for _, step := range dateSteps {
			if sameMtime(date, got, step) {
				s.step = step
				break
			}
		}
	}
	for _, end := range []*int64{&s.first, &s.last} {
		if got, err := shown(*end); err == nil {
			*end = got
		}
	}
	return s, nil
}

// lastDate is the last date that the index tells, in 2262. The first one, in
// 1677, is its opposite.
const lastDate = math.MaxInt64 / int64(time.Second) * int64(time.Second)

// modified returns the date of a file for the index: the nearest that it can
// tell.
func modified(st fs.FileInfo) int64 {
	date := st.ModTime()
	switch last := time.Unix(0, lastDate); {
	case date.After(last):
		return lastDate
	case date.Before(time.Unix(0, -lastDate)):
		return -lastDate
	}
	return date.UnixNano()
}

// sameMtime reports whether two dates are less than window apart, or the same.
func sameMtime(a, b int64, window time.Duration) bool {
	return a == b || uint64(max(a, b))-uint64(min(a, b)) < uint64(window)
}

// sameDate reports whether shown, which the disk says of a file, is what it
// makes of date: it may round it, or have none that early or that late.
func (f *Folder) sameDate(date, shown int64) bool {
	if sameMtime(date, shown, f.modTimeWindow()) {
		return true
	}
	s := f.storage.Load()
	return s != nil && sameMtime(min(max(date, s.first), s.last), shown, s.step)
}

func (f *Folder) noPerm() bool {
	s := f.storage.Load()
	return s != nil && s.noPerm
}

// syncPerm reports whether the permissions of the others are for this device.
func (f *Folder) syncPerm() bool { return f.cfg.SyncPermissions && !f.noPerm() }

// readsPerm reports whether the disk shows those that a file was given.
func (f *Folder) readsPerm() bool { return f.storage.Load() != nil && f.syncPerm() }

// sendsPerm reports whether those given here are for the others. In a
// receive-only folder they are no change of a file, which is still theirs.
func (f *Folder) sendsPerm() bool { return f.readsPerm() && f.cfg.Type != ReceiveOnly }

// modTimeWindow is the step of the dates on the disk: they are closer than
// that to those the files were given.
func (f *Folder) modTimeWindow() time.Duration {
	if s := f.storage.Load(); s != nil {
		return s.step
	}
	return dateSteps[len(dateSteps)-1]
}

// permToGive returns the permissions to give to what fi describes, 0 to leave
// those it has. What a pull has just made, for which nobody knows any, or
// which this device wants none of, gets ordinary ones, whatever the umask of
// the daemon: the directories above it say who may go that far. What its
// author keeps for himself stays closed to the others.
func (f *Folder) permToGive(fi *pb.FileInfo, made bool) fs.FileMode {
	perm := fs.FileMode(fi.Permissions) & fs.ModePerm
	switch {
	case f.noPerm():
		return 0
	case f.cfg.SyncPermissions && perm != 0:
		return perm
	case !made:
		return 0
	}
	ordinary := ordinaryPerm(fi.Type)
	if perm != 0 && perm&0o077 == 0 {
		ordinary &= 0o700
	}
	return ordinary
}

func ordinaryPerm(typ pb.FileType) fs.FileMode {
	if typ == pb.FileType_DIRECTORY {
		return 0o755
	}
	return 0o644
}

// permToRecord returns the permissions to record for what the disk describes
// as st and the index as prev. Where the disk does not tell, those that others
// gave are kept, a new file has none, and a new directory ordinary ones: it is
// the same for everyone.
func (f *Folder) permToRecord(prev *pb.FileInfo, typ pb.FileType, st fs.FileInfo) uint32 {
	known := prev != nil && !prev.Deleted && prev.Type == typ
	switch {
	case f.readsPerm(), f.syncPerm() && !known:
		return permOf(st.Mode())
	case known:
		return prev.Permissions
	case typ == pb.FileType_DIRECTORY:
		return permOf(ordinaryPerm(typ))
	}
	return 0
}

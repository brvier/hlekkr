package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// ErrRootMissing means the folder root or its marker is missing: the disk is
// probably not mounted, and nothing must be scanned or deleted.
var ErrRootMissing = errors.New("folder root or marker missing (storage not mounted?)")

// rootError is an ErrRootMissing that says what is there instead.
type rootError string

func (e rootError) Error() string { return string(e) }

func (e rootError) Is(target error) bool { return target == ErrRootMissing }

func unreadableMarker(err error) error {
	return rootError(fmt.Sprintf("the marker of the folder cannot be read: %v", err))
}

// marker is what the file that proves the storage is mounted holds: the
// folder it was made for and a token drawn then, which the index knows too.
// The token tells the root from the other directories that have a marker: the
// disk of another folder, or the directory a disk is mounted on, where the
// folder was set up one day without it.
type marker struct {
	folder string
	token  string // empty: made by 0.14.4 or before
}

func (f *Folder) readMarker() (marker, error) {
	var m marker
	r, err := f.fs.Open(brand.MountMarker)
	if err != nil {
		return m, err
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, 4<<10))
	if err != nil {
		return m, err
	}
	for line := range strings.Lines(string(content)) {
		switch key, value, _ := strings.Cut(strings.TrimSpace(line), " "); key {
		case "folder":
			m.folder = value
		case "token":
			m.token = value
		}
	}
	return m, nil
}

// writeMarker replaces the marker in one step: a power cut leaves the old one
// or the new one.
func (f *Folder) writeMarker(m marker) error {
	const tmp = brand.MountMarker + ".new"
	w, err := f.fs.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "folder %s\ntoken %s\n", m.folder, m.token)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := f.fs.Rename(tmp, brand.MountMarker); err != nil {
		return err
	}
	return f.fs.SyncDir(brand.ReservedDir)
}

// tokenMeta keeps the token of the marker in the index.
const tokenMeta = "root-token"

// Known reports whether the folder of this index was set up once: its
// directory is then never made again, it is on a disk that is away.
func Known(db *index.DB) (bool, error) {
	token, err := db.Meta(tokenMeta)
	return token != nil || db.Sequence() != 0, err
}

// Init makes the folder ready: the first time, it puts the marker in its
// directory. Afterwards it only checks that the directory is the one the
// index describes.
func (f *Folder) Init() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.init()
	f.setFolderError(err)
	f.learnStorage()
	return err
}

func (f *Folder) init() error {
	if f.badExclude != nil {
		return f.badExclude
	}
	if err := f.checkAccess(); err != nil {
		return err
	}
	if !f.settingsRead {
		if err := f.followSettings(); err != nil {
			return err
		}
		f.settingsRead = true
	}
	if err := f.readToken(); err != nil {
		return err
	}
	if f.token == "" {
		return f.adoptRoot()
	}
	err := f.provenRoot()
	if err == ErrRootMissing && f.db.Sequence() == 0 {
		return f.setUpAgain()
	}
	return err
}

func (f *Folder) readToken() error {
	if f.token != "" {
		return nil
	}
	token, err := f.db.Meta(tokenMeta)
	f.token = string(token)
	return err
}

// checkRoot reports whether the root is there now. It is asked before
// anything is written to the folder or recorded from it, and writes nothing.
func (f *Folder) checkRoot() error {
	err := f.checkAccess()
	if err == nil {
		err = f.readToken()
	}
	if err == nil {
		err = f.provenRoot()
	}
	f.setFolderError(err)
	return err
}

func (f *Folder) provenRoot() error {
	if st, err := f.fs.Lstat("."); err != nil || !st.IsDir() {
		return ErrRootMissing
	}
	m, err := f.readMarker()
	switch {
	case fsys.IsNotExist(err), f.token == "" && !f.noToken:
		return ErrRootMissing
	case err != nil:
		return unreadableMarker(err)
	case m.folder != "" && m.folder != f.cfg.ID:
		return anotherFolder(m)
	case m.token != f.token:
		return rootError("this directory is not the one that was synchronized (another disk, or a copy?): " +
			"to use it, remove the folder from this device and add it again")
	}
	return nil
}

// heldDisk is the disk that a folder is on, held for as long as a scan or a
// pull works there: one that leaves and comes back meanwhile has lost what it
// had not written yet. Recorded all the same, that loss would pass for the work
// of the user at the next scan, which would spread the older versions and the
// deletions.
//
// The number of a disk is given to no other, nor to itself mounted again, as
// long as one of its files is open: here, the marker.
type heldDisk struct {
	f      *Folder
	marker fsys.File // nil where the system does not tell the number of a disk
	number uint64
}

const errCameBack = rootError("the disk of the folder left and came back meanwhile")

// holdDisk holds the disk that is there now, until release.
func (f *Folder) holdDisk() (heldDisk, error) {
	marker, err := f.fs.Open(brand.MountMarker)
	if err != nil {
		err = unreadableMarker(err)
		f.setFolderError(err)
		return heldDisk{}, err
	}
	if st, err := marker.Stat(); err == nil && fsys.Device(st) != 0 {
		return heldDisk{f, marker, fsys.Device(st)}, nil
	}
	// Android stops a program that has a file open on a card that is taken out.
	marker.Close()
	return heldDisk{f: f}, nil
}

func (d heldDisk) release() {
	if d.marker != nil {
		d.marker.Close()
	}
}

// check is checkRoot, for the same disk.
func (d heldDisk) check() error {
	if err := d.f.checkRoot(); err != nil || d.marker == nil {
		return err
	}
	if st, err := d.f.fs.Lstat(brand.MountMarker); err != nil || fsys.Device(st) != d.number {
		d.f.setFolderError(errCameBack)
		return errCameBack
	}
	return nil
}

// RootMissing reports whether the storage of the folder is away right now, or
// was found to be another one: a file that cannot be read then says nothing
// about the file.
func (f *Folder) RootMissing() bool {
	f.stMu.Lock()
	missing := f.rootMissing
	f.stMu.Unlock()
	if missing {
		return true
	}
	_, err := f.fs.Lstat(brand.MountMarker)
	return err != nil
}

func anotherFolder(m marker) error {
	return rootError(fmt.Sprintf("this directory holds another folder, %q (another disk mounted in its place?): %s", m.folder, ifRight))
}

// adoptRoot sets up a folder whose index has no token yet: a new one, or one
// an earlier version made. The marker comes first: if the index does not get
// the token, it takes it from there the next time.
func (f *Folder) adoptRoot() error {
	if st, err := f.fs.Lstat("."); err != nil || !st.IsDir() {
		return ErrRootMissing
	}
	m, err := f.readMarker()
	switch {
	case fsys.IsNotExist(err):
		if f.db.Sequence() != 0 {
			return ErrRootMissing
		}
		if err := f.fs.MkdirAll(brand.ReservedDir, 0o755); err != nil {
			return err
		}
	case err != nil && f.db.Sequence() == 0:
		return err // a new folder cannot be set up there
	case err != nil:
		return unreadableMarker(err)
	default:
		if err := f.recognize(m); err != nil {
			return err
		}
	}
	if m.folder != f.cfg.ID || m.token == "" {
		random := make([]byte, 16)
		rand.Read(random)
		now := marker{folder: f.cfg.ID, token: hex.EncodeToString(random)}
		if err := f.writeMarker(now); err != nil {
			if m.folder != f.cfg.ID {
				return err
			}
			// A full disk, or one that is read only now: its marker proves as
			// much as it did for the earlier version. Tried again next time.
			f.noToken = true
			return nil
		}
		m = now
	} else {
		// By an attempt that may have stopped just before doing this. A disk
		// that refuses is no reason to refuse the folder.
		f.fs.SyncDir(brand.ReservedDir)
	}
	if err := f.db.SetMeta(tokenMeta, []byte(m.token)); err != nil {
		return err
	}
	f.token = m.token
	return nil
}

// setUpAgain sets up, in the directory that is there now, a folder that has
// never held anything: it may have been set up before its disk was mounted.
// An empty directory does not tell the disk from what is under it.
func (f *Folder) setUpAgain() error {
	if _, err := f.readMarker(); !fsys.IsNotExist(err) {
		return f.provenRoot() // the disk has failed for a moment
	}
	bare, err := f.holdsNothing()
	switch {
	case err != nil:
		return ErrRootMissing
	case bare:
		return rootError("the directory is empty and has no marker (storage not mounted?): " +
			"if it is the right one, put a file in it")
	}
	if err := f.db.SetMeta(tokenMeta, nil); err != nil {
		return err
	}
	f.token = ""
	return f.adoptRoot()
}

// recognize refuses to take for the root, on the word of a marker m without a
// proof, a directory that its index contradicts: the disk of another folder,
// or the directory a disk is mounted on, which has the marker and some of the
// files when the folder was set up there one day. Everything it lacks would be
// deleted on the other devices: in doubt, it is refused.
func (f *Folder) recognize(m marker) error {
	in, err := f.recall()
	// With a new index, the user has just chosen the directory.
	own := m.folder == "" || m.folder == f.cfg.ID || f.db.Sequence() == 0
	switch {
	case err != nil:
		return err
	case in.same > 0 && in.copies == 0:
		return nil // it is that one, whatever the user has done there since
	case own && in.alike == in.files:
		return nil // copied whole, or empty: there is nothing to lose
	case !in.dated && (in.alike > 0 || own && in.missing < in.files):
		return nil // nothing more can be known (Android)
	case !own:
		return anotherFolder(m)
	case in.missing == in.files:
		return rootError("none of the files that were synchronized is in this directory (storage not mounted?): " + ifRight)
	}
	return rootError(fmt.Sprintf("%d of the %d files that were synchronized are missing from this directory or different, "+
		"and nothing proves that it is the right one (storage not mounted?): %s", in.files-in.alike, in.files, ifRight))
}

// ifRight is what to do of a directory that was refused by mistake. The folder
// then gets a new index: what is missing is received again, not deleted.
const ifRight = "if it is the right one, remove the folder from this device and add it again"

// holdsNothing reports whether the root holds nothing that is synchronized.
func (f *Folder) holdsNothing() (bool, error) {
	entries, err := f.fs.ReadDir(".")
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if !f.ignored(e.Name()) {
			return false, nil
		}
	}
	return true, nil
}

// resemblance is what a directory holds of the files and links of the index.
type resemblance struct {
	files   int  // in the index
	missing int  // nothing has their name here
	alike   int  // here as the index describes them (asIndexed)
	same    int  // the very files that were indexed
	copies  int  // alike, but not those that were indexed
	dated   bool // the index knows change times
}

// recall compares the directory with the index. A file that has the change
// time recorded for it is the one that was indexed: no program can give that
// time to a copy (D63).
func (f *Folder) recall() (resemblance, error) {
	var in resemblance
	var last int64    // the latest change time of the index
	var moved []int64 // the change times of files that are alike but for it
	err := f.db.LocalAllCtime(func(fi *pb.FileInfo, ctime int64) error {
		if fi.Deleted || fi.Type == pb.FileType_DIRECTORY || f.ignored(fi.Name) {
			return nil
		}
		in.files++
		in.dated = in.dated || ctime > 0
		last = max(last, ctime)
		st, err := f.fs.Lstat(fi.Name)
		if err != nil {
			in.missing++
			return nil
		}
		now, alike := fsys.ChangeTime(st), f.describes(fi, st)
		if alike {
			in.alike++
		}
		switch {
		case ctime <= 0 || now == 0 || !alike && now != ctime:
		case now == ctime:
			in.same++
		case now == modified(st) && now%int64(10*time.Millisecond) == 0:
			// The disk keeps no change times, and shows dates in their place
			// once it was mounted again (exFAT): this tells nothing.
		default:
			moved = append(moved, now)
		}
		return nil
	})
	// Something may have happened to such a file since it was indexed: its
	// permissions were changed, a hard link was made to it. That was after the
	// last change of the index, as the scan that saw that one would have seen
	// it: otherwise the file is a copy. An index that was used now with the disk
	// and now without it knows files of both.
	for _, now := range moved {
		if now <= last {
			in.copies++
		}
	}
	return in, err
}

// asIndexed reports whether what the disk holds under the name of fi is what
// fi says, as far as its type, its size and its date tell.
func (f *Folder) asIndexed(fi *pb.FileInfo) bool {
	st, err := f.fs.Lstat(fi.Name)
	return err == nil && f.describes(fi, st)
}

func (f *Folder) describes(fi *pb.FileInfo, st fs.FileInfo) bool {
	switch fi.Type {
	case pb.FileType_DIRECTORY:
		return st.IsDir()
	case pb.FileType_SYMLINK:
		return st.Mode()&fs.ModeSymlink != 0
	}
	return st.Mode().IsRegular() && st.Size() == fi.Size &&
		f.sameDate(fi.ModifiedNs, modified(st))
}

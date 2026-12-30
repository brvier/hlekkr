package engine

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"crypto/sha256"

	"hlekkr/core/fsys"
	"hlekkr/core/protocol/pb"
)

// This file is how a name goes from one content to another. Whatever the
// user does meanwhile, and wherever the power is cut:
//
//   - what leaves a name goes to the trash or to a conflict copy, and nothing
//     is ever renamed over an existing file;
//   - only what the pull looked at is moved: a file written since then goes
//     back under its name and waits for a scan;
//   - a name that held something still holds something: missing, the next
//     scan would take it for a deletion of the user's and spread it.

// diskState is what the disk holds under a name.
type diskState struct {
	exists bool
	st     fs.FileInfo
	target string // of a symlink
}

func (f *Folder) diskState(name string) (diskState, error) {
	st, err := f.fs.Lstat(name)
	if fsys.IsNotExist(err) {
		return diskState{}, nil
	}
	if err != nil {
		return diskState{}, err
	}
	ds := diskState{exists: true, st: st}
	if st.Mode()&fs.ModeSymlink != 0 {
		ds.target, err = f.fs.Readlink(name)
		if err != nil {
			return diskState{}, err
		}
	}
	return ds, nil
}

// unchanged reports whether two looks at an entry, before and after it was
// renamed, saw the same content. The change time is left out: renaming
// changes it.
func (f *Folder) unchanged(a, b diskState) bool {
	if !a.exists || !b.exists {
		return a.exists == b.exists
	}
	return a.st.Mode().Type() == b.st.Mode().Type() && a.st.Size() == b.st.Size() && a.target == b.target &&
		sameMtime(modified(a.st), modified(b.st), f.modTimeWindow())
}

// moveAway renames name, which holds what was describes, to dst, a free name.
// What is found at dst afterwards is something else when the user wrote the
// file at that very moment: it goes back.
func (f *Folder) moveAway(name, dst string, was diskState) error {
	if err := f.fs.RenameNoReplace(name, dst); err != nil {
		if _, lerr := f.fs.Lstat(name); fsys.IsNotExist(lerr) {
			f.requestRescan() // the user has just removed it
			return errDeferred
		}
		return err
	}
	if now, err := f.diskState(dst); err == nil && f.unchanged(was, now) {
		return nil
	}
	f.requestRescan()
	if err := f.fs.RenameNoReplace(dst, name); err != nil && !fsys.IsExist(err) {
		return fmt.Errorf("changed while it was replaced, now in %s: %w", dst, err)
	}
	return errDeferred
}

// trash moves a file or symlink, which holds what was describes, to
// .hlekkr/trash/<timestamp>/<name>.
func (f *Folder) trash(name, stamp string, was diskState) error {
	dst, err := f.trashPath(name, stamp)
	if err != nil {
		return err
	}
	if err := f.moveAway(name, dst, was); err != nil {
		return err
	}
	return f.fs.SyncDir(parentOf(name))
}

// stampLayout is how the trash and the conflict copies write a date (UTC).
const stampLayout = "20060102-150405"

// trashStamp returns the timestamp of what goes to the trash from now on. It
// has no directory yet: what is in one is deleted together, by the age of the
// first of it, and a computer that starts at the same date each time would come
// back to an old one.
func (f *Folder) trashStamp() string {
	for t := f.now().UTC(); ; t = t.Add(time.Second) {
		stamp := t.Format(stampLayout)
		if _, err := f.fs.Lstat(trashDir + "/" + stamp); err != nil {
			return stamp
		}
	}
}

// maxTrashDirs bounds the directories tried for one timestamp.
const maxTrashDirs = 1000

// trashPath returns a free path in the trash for name, and makes the
// directories above it. Everything a pull replaces shares its timestamp; a
// second entry of the same name, or one whose parent directory is taken by a
// file (a file replaced by a directory whose own files are deleted in turn),
// goes to a directory of its own.
func (f *Folder) trashPath(name, stamp string) (string, error) {
	err := errors.New("no free name in the trash")
	for i := range maxTrashDirs {
		dir := trashDir + "/" + stamp
		if i > 0 {
			dir += fmt.Sprintf("~%d", i)
		}
		dst := dir + "/" + name
		if merr := f.makeReserved(parentOf(dst)); merr != nil {
			if !strings.HasPrefix(f.inPlaceOf(parentOf(dst)), dir) {
				return "", merr // no other directory changes anything to it
			}
			err = merr
			continue
		}
		_, lerr := f.fs.Lstat(dst)
		if fsys.IsNotExist(lerr) {
			return dst, nil
		}
		if lerr != nil {
			return "", lerr
		}
	}
	return "", err
}

// makeReserved makes dir, a directory of the trash or of the temporary files,
// with those above it, out of reach of the other users (closeReserved).
func (f *Folder) makeReserved(dir string) error {
	err := f.fs.MkdirAll(dir, 0o700)
	if err != nil {
		if there := f.inPlaceOf(dir); there != "" {
			return fmt.Errorf("%s is a link or a file, not a directory: rename it or remove it, and the directory is made again", there)
		}
	}
	return err
}

// inPlaceOf returns what is where dir goes, or a directory above it, and is
// none: a file or a link. Empty: nothing of the kind.
func (f *Folder) inPlaceOf(dir string) string {
	for ; dir != "."; dir = parentOf(dir) {
		if st, err := f.fs.Lstat(dir); err == nil {
			if st.IsDir() {
				return ""
			}
			return dir
		}
	}
	return ""
}

// replace puts the entry made at tmp under name; what name holds, described
// by was, goes to dst, a free name in the trash or beside it.
func (p *puller) replace(tmp, name, dst string, was diskState) error {
	f := p.f
	made, err := f.diskState(tmp)
	if err != nil {
		return err
	}
	p.syncDirs[parentOf(name)], p.syncDirs[parentOf(dst)] = true, true
	// The new entry waits where the old one goes, then the two are swapped
	// in one step. Cut in between, the new one is at dst: a useless copy.
	if err := f.fs.RenameNoReplace(tmp, dst); err != nil {
		if fsys.IsExist(err) {
			f.requestRescan() // taken since it was chosen
			return errDeferred
		}
		return err
	}
	if err := f.fs.Exchange(dst, name); err != nil {
		if err := f.fs.RenameNoReplace(dst, tmp); err != nil {
			return err
		}
		return p.replaceInTurn(tmp, name, dst, was)
	}
	if now, err := f.diskState(dst); err == nil && f.unchanged(was, now) {
		return nil
	}
	// The user wrote the file just before the swap: it goes back, or stays
	// at dst if the disk fails.
	f.requestRescan()
	f.fs.Exchange(dst, name)
	return p.takeBack(dst, tmp, name, made)
}

// takeBack takes what this pull made, described by made, away from at, where
// it is after two swaps: it serves the next attempt under tmp. What is there
// may be the user's instead, who wrote it while it was under name, or whose
// file the disk did not give back: it stays beside name, as a conflict copy.
func (p *puller) takeBack(at, tmp, name string, made diskState) error {
	f := p.f
	now, err := f.diskState(at)
	switch {
	case err != nil:
		return err
	case !now.exists:
		return errDeferred
	case f.unchanged(made, now):
		if at != tmp {
			f.fs.RenameNoReplace(at, tmp)
		}
		return errDeferred
	}
	his := &pb.FileInfo{ModifiedBy: f.short, ModifiedNs: modified(now.st)}
	for i := range maxCopyNames {
		cname := conflictNameN(name, his, i)
		if err = f.fs.RenameNoReplace(at, cname); err == nil {
			p.syncDirs[parentOf(name)], p.syncDirs[parentOf(at)] = true, true
			p.announceCopy(cname, name)
			return errDeferred
		}
		if !fsys.IsExist(err) {
			break
		}
	}
	return fmt.Errorf("changed while it was replaced, now in %s: %w", at, err)
}

// choose puts a conflict copy in place of the file it is a copy of, which held
// what was describes and goes to dst in the trash. Neither is ever missing: the
// next scan would spread the deletion of the one the user has chosen.
func (p *puller) choose(cname, name, dst string, was diskState) error {
	f := p.f
	p.syncDirs[parentOf(name)], p.syncDirs[parentOf(dst)] = true, true
	if err := f.fs.Exchange(cname, name); err != nil {
		return p.replaceInTurn(cname, name, dst, was)
	}
	if now, err := f.diskState(cname); err != nil || !f.unchanged(was, now) {
		// Written just before the swap: each goes back to its name.
		f.requestRescan()
		return cmp.Or(f.fs.Exchange(cname, name), errDeferred)
	}
	return f.moveAway(cname, dst, was)
}

// replaceInTurn is replace where the filesystem cannot swap two entries: the
// old one leaves, the new one comes. A note on the disk covers the moment
// when the name is missing (settleMoves).
func (p *puller) replaceInTurn(tmp, name, dst string, was diskState) error {
	f := p.f
	note, err := f.noteMove(name, dst)
	if err != nil {
		return err
	}
	p.notes = append(p.notes, note)
	if err := f.moveAway(name, dst, was); err != nil {
		return err
	}
	err = f.fs.RenameNoReplace(tmp, name)
	if err == nil {
		return nil
	}
	if fsys.IsExist(err) {
		f.requestRescan() // the user has just made another one
		return errDeferred
	}
	if back := f.fs.RenameNoReplace(dst, name); back != nil {
		return fmt.Errorf("cannot create file, what it replaces is in %s: %w", dst, err)
	}
	return fmt.Errorf("cannot create file: %w", err)
}

// moveNote says that the entry of Name was about to be replaced and that what
// it held is, or may be, at To.
type moveNote struct {
	Name string `json:"name"`
	To   string `json:"to"`
}

const noteExt = ".move"

func (f *Folder) noteMove(name, to string) (string, error) {
	h := sha256.Sum256([]byte(name))
	note := tmpDir + "/" + hex.EncodeToString(h[:8]) + noteExt
	b, err := json.Marshal(moveNote{name, to})
	if err != nil {
		return "", err
	}
	if err := f.makeReserved(tmpDir); err != nil {
		return "", err
	}
	w, err := f.fs.OpenFile(note, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	_, err = w.Write(b)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = f.fs.SyncDir(tmpDir)
	}
	return note, err
}

// listReserved lists one of the reserved directories, empty if it is not there.
// What the disk cannot describe in it is left out, and named in damaged: a
// temporary file that is lost does not stop the whole folder.
func (f *Folder) listReserved(dir string) (entries []fs.FileInfo, damaged *fsys.EntryError, err error) {
	entries, err = f.fs.ReadDir(dir)
	if fsys.IsNotExist(err) || errors.As(err, &damaged) {
		err = nil
	}
	return entries, damaged, err
}

// unsettledMoves returns the notes a crash left, by file name. One that
// cannot be read was cut before anything moved: it is returned empty. One that
// the disk cannot describe may be whole: nothing goes on without it.
func (f *Folder) unsettledMoves() (map[string]moveNote, error) {
	entries, damaged, err := f.listReserved(tmpDir)
	if err != nil {
		return nil, err
	}
	if damaged != nil {
		for _, name := range damaged.Names {
			if strings.HasSuffix(name, noteExt) {
				return nil, fmt.Errorf("%s/%s, the note of a file that was being replaced, cannot be read: %w", tmpDir, name, damaged)
			}
		}
	}
	var out map[string]moveNote
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), noteExt) || !e.Mode().IsRegular() {
			continue
		}
		note := tmpDir + "/" + e.Name()
		r, err := f.fs.Open(note)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(r, 1<<20))
		r.Close()
		if err != nil {
			return nil, err
		}
		var n moveNote
		if json.Unmarshal(b, &n) != nil || !fsys.ValidName(n.Name) || !fsys.ValidName(n.To) {
			n = moveNote{}
		}
		if out == nil {
			out = map[string]moveNote{}
		}
		out[note] = n
	}
	return out, nil
}

// settleMoves gives back their name to the files a crash left in the middle
// of replaceInTurn, and empties the temporary directory of the directories it
// left there. It comes before anything else writes to the folder; a scan that
// finds notes only leaves their names alone.
func (f *Folder) settleMoves() error {
	if err := f.settleDirs(); err != nil {
		return err
	}
	notes, err := f.unsettledMoves()
	if err != nil || len(notes) == 0 {
		return err
	}
	for note, n := range notes {
		if n.Name != "" {
			_, err := f.fs.Lstat(n.Name)
			if err != nil && !fsys.IsNotExist(err) {
				return err
			}
			if err != nil {
				switch err := f.fs.RenameNoReplace(n.To, n.Name); {
				case err == nil:
					if err := f.fs.SyncDir(parentOf(n.Name)); err != nil {
						return err
					}
				case !fsys.IsNotExist(err) && !fsys.IsExist(err):
					return err
				}
			}
		}
		if err := f.fs.Remove(note); err != nil && !fsys.IsNotExist(err) {
			return err
		}
	}
	f.requestRescan() // these names were left out of the scans so far
	return nil
}

// settleDirs deals with the directories a crash left under a temporary name:
// one about to be received, or one that a file had just replaced (replaceDir).
// It was empty then, but a power cut may have given back what had left it: it
// goes to the trash if it holds anything. One that the disk refuses to move is
// tried again the next time.
func (f *Folder) settleDirs() error {
	entries, _, err := f.listReserved(tmpDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := tmpDir + "/" + e.Name()
		if f.fs.Rmdir(name) == nil {
			continue
		}
		f.fs.Chmod(name, writable) // or it may not change parents
		if dst, err := f.trashPath(e.Name(), f.trashStamp()); err == nil {
			f.fs.RenameNoReplace(name, dst)
		}
	}
	return nil
}

// storageError reports whether err comes from the disk itself, full, failing
// or read-only, rather than from one file.
func storageError(err error) bool {
	for _, e := range []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EFBIG, syscall.EIO, syscall.EROFS} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

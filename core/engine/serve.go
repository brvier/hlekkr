package engine

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

var (
	// ErrBlockNotFound means the requested block is not (or no longer) here.
	ErrBlockNotFound = errors.New("block not found")
	// ErrOutdated is ErrBlockNotFound for a file that has changed since the
	// last scan without anything noticing it: a scan is needed (RescanNeeded).
	ErrOutdated = fmt.Errorf("%w: the file has changed since the last scan", ErrBlockNotFound)
)

// ReadBlock serves a block to a peer: it reads name at offset and checks the
// data still has the requested hash.
func (f *Folder) ReadBlock(name string, offset int64, size uint32, hash []byte) ([]byte, error) {
	if !fsys.ValidName(name) || name == "." || f.ignored(name) ||
		offset < 0 || offset%index.BlockSize != 0 || size == 0 || size > index.BlockSize {
		return nil, ErrBlockNotFound
	}
	data, err := f.readVerified(name, offset, size, hash)
	if errors.Is(err, ErrOutdated) {
		f.requestRescan()
	}
	return data, err
}

// readVerified returns the block of name at offset if it still has that hash.
func (f *Folder) readVerified(name string, offset int64, size uint32, hash []byte) ([]byte, error) {
	buf := make([]byte, size)
	st, err := f.readAt(name, buf, offset)
	if err == nil {
		if h := sha256.Sum256(buf); string(h[:]) == string(hash) {
			f.readWell(name, offset)
			return buf, nil
		}
		err = errLost
	} else {
		err = notRead(err)
	}
	return nil, f.whyNot(name, offset, hash, st, err)
}

// readAt fills buf with what name holds at offset, and returns the state of
// the file it has read, nil if there is none.
func (f *Folder) readAt(name string, buf []byte, offset int64) (fs.FileInfo, error) {
	r, err := f.fs.Open(name)
	if err != nil {
		st, serr := f.fs.Lstat(name)
		if serr != nil {
			return nil, err
		}
		return st, err
	}
	defer r.Close()
	n, err := r.ReadAt(buf, offset)
	if n == len(buf) && err == io.EOF {
		err = nil
	}
	st, serr := r.Stat()
	return st, cmp.Or(err, serr)
}

func notRead(err error) error { return fmt.Errorf("cannot be read on this disk: %w", cause(err)) }

// cause is the error of the system in err, without the name of the file.
func cause(err error) error {
	if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// whyNot finds out why a block of name could not be read as asked, st being
// the file that was read and err what is wrong with it. The index may be
// behind the disk, which is the next scan's business. If the file is still as
// it was recorded, the disk has lost what it held. A scan, which does not read
// it again, would never see it, and the device that asks only sees one more
// that does not have the block: the user is told here, while there may still
// be another copy somewhere.
func (f *Folder) whyNot(name string, offset int64, hash []byte, st fs.FileInfo, err error) error {
	fi, ctime, dberr := f.db.LocalCtime(name)
	i := int(offset / index.BlockSize)
	if dberr != nil || fi == nil || fi.Deleted || i >= len(fi.Blocks) || string(fi.Blocks[i].Hash) != string(hash) {
		return ErrBlockNotFound // that is of another version
	}
	if st != nil && st.Mode().IsRegular() && st.Size() == fi.Size &&
		f.sameDate(fi.ModifiedNs, modified(st)) &&
		(ctime == 0 || fsys.ChangeTime(st) == ctime) {
		f.unreadable(fi, ctime, offset, err)
		return ErrBlockNotFound
	}
	// Changes are noticed within a minute, unless nothing tells of them here.
	f.stMu.Lock()
	scanned, now := f.lastScan, f.now()
	f.stMu.Unlock()
	if now.Sub(scanned) < time.Minute {
		return ErrBlockNotFound
	}
	if st != nil {
		changed := st.ModTime()
		if c := time.Unix(0, fsys.ChangeTime(st)); c.After(changed) {
			changed = c
		}
		if !changed.After(scanned) || now.Sub(changed) < time.Minute {
			return ErrBlockNotFound // the last scan has seen it, or the next one is about to
		}
	}
	return ErrOutdated
}

// ValidateRemote checks an entry received from a peer before it is stored.
func ValidateRemote(fi *pb.FileInfo) error {
	if fi == nil {
		return errors.New("nil entry")
	}
	name := fi.Name
	switch {
	case !fsys.ValidName(name) || name == ".":
		return fmt.Errorf("invalid name %q", name)
	case isReserved(name):
		return fmt.Errorf("reserved name %q", name)
	case !utf8.ValidString(name) || !norm.NFC.IsNormalString(name):
		return fmt.Errorf("name %q is not NFC", name)
	case fi.Type < pb.FileType_FILE || fi.Type > pb.FileType_SYMLINK:
		return fmt.Errorf("unknown type %d", fi.Type)
	case len(fi.GetVersion().GetCounters()) == 0 && !fi.Invalid:
		return errors.New("empty version")
	case len(fi.Ancestors) > maxAncestorsAccepted:
		return fmt.Errorf("%d ancestors", len(fi.Ancestors))
	}
	if err := index.ValidateVector(fi.GetVersion()); err != nil {
		return err
	}
	for _, a := range fi.Ancestors {
		if len(a) != sha256.Size {
			return errors.New("invalid ancestor digest")
		}
	}
	if fi.Deleted || fi.Type != pb.FileType_FILE {
		if len(fi.Blocks) != 0 {
			return errors.New("blocks on a non-file entry")
		}
		if fi.Type == pb.FileType_SYMLINK && !fi.Deleted && (fi.SymlinkTarget == "" || !utf8.ValidString(fi.SymlinkTarget) || strings.ContainsRune(fi.SymlinkTarget, 0)) {
			return errors.New("invalid symlink target")
		}
		return nil
	}
	if fi.Size < 0 {
		return errors.New("negative size")
	}
	want := (fi.Size + index.BlockSize - 1) / index.BlockSize
	if int64(len(fi.Blocks)) != want {
		return fmt.Errorf("%d blocks for %d bytes", len(fi.Blocks), fi.Size)
	}
	for i, b := range fi.Blocks {
		exp := uint32(index.BlockSize)
		if int64(i) == want-1 {
			exp = uint32(fi.Size - int64(i)*index.BlockSize)
		}
		if len(b.Hash) != sha256.Size || b.Size != exp {
			return fmt.Errorf("invalid block %d", i)
		}
	}
	return nil
}

// ApplyRemote stores index entries announced by dev and recomputes what is
// needed. Invalid entries are kept as "invalid" so that sequence tracking
// stays exact, but they are never pulled. It reports whether an earlier
// batch was missed (index.Tx.PutRemote).
func (f *Folder) ApplyRemote(dev identity.DeviceID, b index.Batch) (missed bool, err error) {
	for _, fi := range b.Files {
		if err := ValidateRemote(fi); err != nil {
			f.event(EventRemoteRejected, fi.Name, fmt.Sprintf("from %s: %v", dev.Short(), err), 0)
			fi.Invalid = true
			fi.Blocks = nil
			if !fsys.ValidName(fi.Name) || isReserved(fi.Name) {
				fi.Name = fmt.Sprintf("\x00invalid/%d", fi.Sequence)
			}
		}
	}
	err = f.db.Update(func(tx *index.Tx) (err error) {
		missed, err = tx.PutRemote(dev, b)
		return err
	})
	if err != nil {
		return false, err
	}
	return missed, f.refreshNeedsLocked()
}

// ApplyRemoteSealed is ApplyRemote for entries read from an untrusted node,
// stored in one transaction with their sealed references and with the note
// of everything the node presented (docs/CRYPTO.md §6.4 and §6.6). The
// entries must already be valid (ValidateRemote) and stripped of encrypted
// IDs.
func (f *Folder) ApplyRemoteSealed(dev identity.DeviceID, b index.Batch, refs []index.SealedRef, held []index.NodeEntry) (missed bool, err error) {
	err = f.db.Update(func(tx *index.Tx) (err error) {
		if missed, err = tx.PutRemote(dev, b); err != nil {
			return err
		}
		if err := tx.PutSealedRefs(dev, refs); err != nil {
			return err
		}
		return tx.PutNodeEntries(dev, held)
	})
	if err != nil {
		return false, err
	}
	return missed, f.refreshNeedsLocked()
}

// DropRemote forgets a device's entries for this folder (device removed or
// folder unshared).
func (f *Folder) DropRemote(dev identity.DeviceID) error {
	if err := f.db.Update(func(tx *index.Tx) error { return tx.DropRemote(dev) }); err != nil {
		return err
	}
	return f.refreshNeedsLocked()
}

// ResetRemote forgets the entries of a device that reset its index. What an
// untrusted node presented before is still held against it.
func (f *Folder) ResetRemote(dev identity.DeviceID) error {
	if err := f.db.Update(func(tx *index.Tx) error { return tx.ResetRemote(dev) }); err != nil {
		return err
	}
	return f.refreshNeedsLocked()
}

// tmpRetention is how long an unfinished download is kept with nothing added
// to it: its device may only be away for a while.
const tmpRetention = 7 * 24 * time.Hour

// CleanReserved removes what has been in the trash for longer than the
// retention and stale temporary files, after settling what a crash left in the
// middle. It is the only place where the engine deletes data. The time is
// counted by the clock of the index, not by the computer's (index.Clock).
func (f *Folder) CleanReserved() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.checkRoot(); err != nil {
		return err
	}
	if err := f.settleMoves(); err != nil {
		return err
	}
	f.closeReserved()
	trash, _, err := f.listReserved(trashDir)
	if err != nil {
		return err
	}
	unfinished, _, err := f.listReserved(tmpDir)
	if err != nil {
		return err
	}
	var kept []index.Kept
	for _, e := range trash {
		// A second directory of the same time has a number (trashPath).
		stamp, _, _ := strings.Cut(e.Name(), "~")
		if t, err := time.Parse(stampLayout, stamp); err == nil && f.cfg.TrashRetention > 0 {
			kept = append(kept, index.Kept{Name: trashDir + "/" + e.Name(), Date: t, For: f.cfg.TrashRetention})
		}
	}
	for _, e := range unfinished {
		kept = append(kept, index.Kept{Name: tmpDir + "/" + e.Name(), Changed: max(modified(e), fsys.ChangeTime(e)), For: tmpRetention})
	}
	expired, err := f.db.Expired(f.now(), kept)
	var gone []string
	for _, name := range expired {
		remove := f.fs.RemoveAll
		if strings.HasPrefix(name, tmpDir+"/") {
			remove = f.fs.Remove // not what a directory there may hold (settleDirs)
		}
		if rerr := remove(name); rerr != nil {
			err = errors.Join(err, rerr) // the others go all the same
			continue
		}
		gone = append(gone, name)
	}
	return errors.Join(err, f.db.Update(func(tx *index.Tx) error {
		for _, name := range gone {
			if err := tx.ForgetKept(name); err != nil {
				return err
			}
		}
		return nil
	}))
}

// closeReserved keeps the other users of this computer out of the reserved
// directory: the trash holds files whose own directories they may not read.
// A filesystem without permissions refuses, and has nothing to protect.
func (f *Folder) closeReserved() {
	for _, dir := range []string{brand.ReservedDir, trashDir, tmpDir} {
		if st, err := f.fs.Lstat(dir); err == nil && st.IsDir() && st.Mode().Perm()&0o077 != 0 {
			f.fs.Chmod(dir, 0o700)
		}
	}
}

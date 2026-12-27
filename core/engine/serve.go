package engine

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// ErrBlockNotFound means the requested block is not (or no longer) here.
var ErrBlockNotFound = errors.New("block not found")

// ReadBlock serves a block to a peer: it reads name at offset and checks the
// data still has the requested hash.
func (f *Folder) ReadBlock(name string, offset int64, size uint32, hash []byte) ([]byte, error) {
	if !fsys.ValidName(name) || name == "." || f.ignored(name) ||
		offset < 0 || offset%index.BlockSize != 0 || size == 0 || size > index.BlockSize {
		return nil, ErrBlockNotFound
	}
	return f.readVerified(name, offset, size, hash)
}

func (f *Folder) readVerified(name string, offset int64, size uint32, hash []byte) ([]byte, error) {
	r, err := f.fs.Open(name)
	if err != nil {
		return nil, ErrBlockNotFound
	}
	defer r.Close()
	buf := make([]byte, size)
	n, err := r.ReadAt(buf, offset)
	if n != int(size) || (err != nil && err != io.EOF) {
		return nil, ErrBlockNotFound
	}
	if h := sha256.Sum256(buf); string(h[:]) != string(hash) {
		return nil, ErrBlockNotFound
	}
	return buf, nil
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
// stays exact, but they are never pulled.
func (f *Folder) ApplyRemote(dev identity.DeviceID, indexID []byte, files []*pb.FileInfo) error {
	for _, fi := range files {
		if err := ValidateRemote(fi); err != nil {
			f.event(EventRemoteRejected, fi.Name, fmt.Sprintf("from %s: %v", dev.Short(), err), 0)
			fi.Invalid = true
			fi.Blocks = nil
			if !fsys.ValidName(fi.Name) || isReserved(fi.Name) {
				fi.Name = fmt.Sprintf("\x00invalid/%d", fi.Sequence)
			}
		}
	}
	if err := f.db.Update(func(tx *index.Tx) error { return tx.PutRemote(dev, indexID, files) }); err != nil {
		return err
	}
	return f.refreshNeedsLocked()
}

// ApplyRemoteSealed stores entries read from an untrusted node with their
// sealed references (docs/CRYPTO.md §6.4), in one transaction. The entries
// must already be valid (ValidateRemote) and stripped of encrypted IDs.
func (f *Folder) ApplyRemoteSealed(dev identity.DeviceID, indexID []byte, files []*pb.FileInfo, refs []index.SealedRef) error {
	err := f.db.Update(func(tx *index.Tx) error {
		if err := tx.PutRemote(dev, indexID, files); err != nil {
			return err
		}
		return tx.PutSealedRefs(dev, refs)
	})
	if err != nil {
		return err
	}
	return f.refreshNeedsLocked()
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

// CleanReserved removes trash entries older than the retention and stale
// temporary files. It is the only place where the engine deletes data.
func (f *Folder) CleanReserved() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.checkRoot(); err != nil {
		return err
	}
	now := f.now()
	if entries, err := f.fs.ReadDir(trashDir); err == nil {
		for _, e := range entries {
			t, err := time.Parse("20060102-150405", e.Name())
			if err != nil || now.Sub(t) < f.cfg.TrashRetention {
				continue
			}
			if err := f.fs.RemoveAll(trashDir + "/" + e.Name()); err != nil {
				return err
			}
		}
	}
	if entries, err := f.fs.ReadDir(tmpDir); err == nil {
		for _, e := range entries {
			if now.Sub(e.ModTime()) > 7*24*time.Hour {
				f.fs.Remove(tmpDir + "/" + e.Name())
			}
		}
	}
	return nil
}

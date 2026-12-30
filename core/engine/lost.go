package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// This file is about what a disk has lost of the files that the index knows.
// What is left of them is no version of their user's: it must not replace the
// good copies of the other devices. Their entry stays as it was, and the user
// is told, after a restart too, until they are written or received again.

// lostBlock is a block that the disk does not give back, of the file its error
// names, which was recorded as Of. Offset is anyBlock if nobody knows which.
type lostBlock struct {
	FileError
	Offset int64     `json:"offset"`
	Of     fileState `json:"of"`

	tried time.Time // when the disk was last asked for it
}

const anyBlock = -1

// lostMeta is where the index keeps them, by file name.
const lostMeta = "lost/"

var errLost = errors.New("no longer holds what was recorded: is the disk damaged?")

// recordedState is the state of the file of fi, recorded with the change time
// ctime. Recorded again as it is, for a new version of its name, it stays the
// same file.
func recordedState(fi *pb.FileInfo, ctime int64) fileState {
	return fileState{fi.Size, fi.ModifiedNs, ctime}
}

func (f *Folder) lostBlock(fi *pb.FileInfo, ctime, offset int64, err error) lostBlock {
	now := f.now()
	return lostBlock{FileError{Name: fi.Name, Message: err.Error(), Time: now}, offset, recordedState(fi, ctime), now}
}

func (b lostBlock) keep(tx *index.Tx) error {
	value, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return tx.SetMeta(lostMeta+b.Name, value)
}

// lostBefore returns what was known to be lost when the folder was last open.
// What the index does not tell is found again once it is read.
func lostBefore(db *index.DB) map[string]lostBlock {
	lost := map[string]lostBlock{}
	kept, _ := db.MetaUnder(lostMeta)
	for name, value := range kept {
		var b lostBlock
		if json.Unmarshal(value, &b) == nil && b.Name == name {
			lost[name] = b
		}
	}
	return lost
}

// unreadable tells the user that the disk does not give back what the file of
// fi holds, recorded with the change time ctime. There is one error for each
// file, whatever the number of blocks. It lasts until that block reads well
// (readLostAgain), or the file is recorded as another one (lostFiles).
func (f *Folder) unreadable(fi *pb.FileInfo, ctime, offset int64, err error) {
	if b := f.lostBlock(fi, ctime, offset, err); f.tell(b) {
		f.db.Update(b.keep) // without it, only a restart forgets
	}
}

// tell shows b, unless its file has an error already. It reports whether it
// does.
func (f *Folder) tell(b lostBlock) bool {
	f.stMu.Lock()
	known, ok := f.lost[b.Name]
	if ok = ok && known.Of == b.Of; !ok {
		f.lost[b.Name] = b
	}
	f.stMu.Unlock()
	if !ok {
		f.event(EventFileError, b.Name, b.Message, 0)
	}
	return !ok
}

// spoil notes, along with their entries, the files that were recorded although
// the disk has refused a part of what they hold; the caller tells of them once
// that is done. Such a file still reads well from memory, for a time: the
// other devices receive it meanwhile. Left out of the index, it would be new
// to the first scan of the next start, which would send what the disk has
// instead.
func (f *Folder) spoil(tx *index.Tx, spoiled map[string]error) (lost []lostBlock, err error) {
	for _, name := range slices.Sorted(maps.Keys(spoiled)) {
		fi, ctime, err := tx.LocalCtime(name)
		if err != nil {
			return nil, err
		}
		if fi == nil {
			continue
		}
		b := f.lostBlock(fi, ctime, anyBlock, notTaken(cause(spoiled[name])))
		if err := b.keep(tx); err != nil {
			return nil, err
		}
		lost = append(lost, b)
	}
	return lost, nil
}

// isLost reports whether the disk is known to have lost a part of the file of
// fi, recorded with the change time ctime.
func (f *Folder) isLost(fi *pb.FileInfo, ctime int64) bool {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	b, ok := f.lost[fi.Name]
	return ok && b.Of == recordedState(fi, ctime)
}

// cutShort reports whether the disk has changed the size of the file of fi,
// which it now describes as st, while nothing happened to it since it was
// recorded with the change time ctime: Btrfs does after a power cut, for what
// it could not write, and a repair of the filesystem. A program can too,
// writing twice within one step of the clock: only what was recorded before
// this start is judged so, unless the file is known to be damaged. Nor is a
// file that has grown: a scan during a long write records what is there so far,
// and the whole file has the same times (D242).
func (f *Folder) cutShort(fi *pb.FileInfo, ctime int64, st fs.FileInfo) bool {
	if fi.Type != pb.FileType_FILE || fi.Size == st.Size() ||
		fsys.ChangeTime(st) != ctime || !f.sameDate(fi.ModifiedNs, modified(st)) {
		return false
	}
	if f.isLost(fi, ctime) {
		return true
	}
	if st.Size() > fi.Size {
		return false
	}
	s := f.storage.Load()
	f.stMu.Lock()
	defer f.stMu.Unlock()
	return s != nil && s.tellsChanges && f.lastScan.IsZero()
}

// readWell takes back an error about the block of name at offset.
func (f *Folder) readWell(name string, offset int64) {
	f.stMu.Lock()
	b, ok := f.lost[name]
	f.stMu.Unlock()
	if ok && b.Offset == offset {
		f.found(b)
	}
}

// readLostAgain asks the disk for the blocks that it did not give back. The
// other devices may never do so again: they have the file by now, or want
// another version of it.
func (f *Folder) readLostAgain(ctx context.Context) {
	var again []lostBlock
	f.stMu.Lock()
	for name, b := range f.lost {
		if now := f.now(); b.Offset != anyBlock && now.Sub(b.tried) >= lostRetry {
			b.tried = now
			f.lost[name] = b
			again = append(again, b)
		}
	}
	f.stMu.Unlock()
	for _, b := range again {
		fi, ctime, err := f.db.LocalCtime(b.Name)
		i := int(b.Offset / index.BlockSize)
		if ctx.Err() == nil && err == nil && fi != nil && b.Of == recordedState(fi, ctime) && i < len(fi.Blocks) {
			f.readVerified(b.Name, b.Offset, fi.Blocks[i].Size, fi.Blocks[i].Hash)
		}
	}
}

// lostRetry spares a failing disk, which may take seconds to answer.
const lostRetry = time.Minute

// found forgets b: the disk gives it back, or its file is another one.
func (f *Folder) found(b lostBlock) {
	f.stMu.Lock()
	now, known := f.lost[b.Name]
	if known = known && now.Of == b.Of && now.Offset == b.Offset; known {
		delete(f.lost, b.Name)
	}
	f.stMu.Unlock()
	if known {
		f.db.SetMeta(lostMeta+b.Name, nil) // left there, it is found again
	}
}

// replaced says that name holds another file now, which looks the same where
// the disk has no change times.
func (f *Folder) replaced(name string) {
	f.stMu.Lock()
	b, ok := f.lost[name]
	f.stMu.Unlock()
	if ok {
		f.found(b)
	}
}

// lostFiles returns the errors of unreadable that still hold.
func (f *Folder) lostFiles() ([]FileError, error) {
	f.stMu.Lock()
	lost := slices.Collect(maps.Values(f.lost))
	f.stMu.Unlock()
	var errs []FileError
	for _, b := range lost {
		fi, ctime, err := f.db.LocalCtime(b.Name)
		if err != nil {
			return nil, err
		}
		if fi == nil || fi.Deleted || f.ignored(b.Name) || b.Of != recordedState(fi, ctime) {
			f.found(b)
			continue
		}
		errs = append(errs, b.FileError)
	}
	return errs, nil
}

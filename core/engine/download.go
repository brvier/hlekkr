package engine

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sync"
	"sync/atomic"
	"syscall"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// This file is how the content of a file is received: put together in a
// temporary file out of blocks that are checked one by one, then checked as a
// whole and synced, before it takes a name of the folder (replace.go).

// tmpName is the temporary file of what name must hold. It says nothing of
// the version: what was received of a file that has changed since serves the
// next version too, and there is never more than one such file for a name.
func tmpName(name string) string {
	h := sha256.Sum256([]byte(name))
	return tmpDir + "/" + hex.EncodeToString(h[:8]) + ".tmp"
}

// tmpEntry matches what a pull names in tmpDir, notes of moves excepted
// (noteMove): a content, or a directory or a symlink made before it takes its
// place. Up to 0.14.4 the name also said which version it was.
var tmpEntry = regexp.MustCompile(`^[0-9a-f]{16}(-[0-9a-f]{16})?\.(tmp|new)$`)

// dropUnused removes the temporary files that serve none of needs, nor the
// conflict copies whose own are in copies. An index on its way may still say
// that they serve.
func (f *Folder) dropUnused(needs []index.Need, copies map[string]bool) {
	entries, _, err := f.listReserved(tmpDir)
	if err != nil || f.indexOnItsWay() {
		return
	}
	unused := map[string]bool{}
	for _, e := range entries {
		if tmp := tmpDir + "/" + e.Name(); tmpEntry.MatchString(e.Name()) && !copies[tmp] {
			unused[tmp] = true
		}
	}
	if len(unused) == 0 {
		return
	}
	for _, n := range needs {
		delete(unused, tmpName(n.Name))
	}
	for tmp := range unused {
		delete(f.partials, tmp)
		f.fs.Remove(tmp)
	}
}

// errInterrupted: the pull gives way in the middle of a file.
var errInterrupted = errors.New("interrupted")

// blockBuffers are buffers of one block. A new one for each file read would
// cost more than most files do.
var blockBuffers = sync.Pool{New: func() any { return new([index.BlockSize]byte) }}

// partial is what is known of a temporary file, true as long as the file is
// as it was left.
type partial struct {
	was  fileState
	sums []string     // the SHA-256 of what the place of each block holds, empty if not known
	file *pb.FileInfo // what the file is, once complete, checked and synced; nil until then
}

// knownPartial returns what is still true of what is remembered of tmp.
func (f *Folder) knownPartial(tmp string) partial {
	if k, ok := f.partials[tmp]; ok && k.was == f.stateOf(tmp) {
		return k
	}
	return partial{}
}

// incoming is a temporary file being filled.
type incoming struct {
	f    *Folder
	name string
	size int64 // when it was opened

	mu    sync.Mutex // guards the rest while blocks arrive
	file  fsys.File  // nil until there is something to put in it
	sums  []string   // see partial
	wrote bool       // since the last sync
	bad   error      // why the file is worth nothing, whatever it seems to hold
}

// resume opens what a former download may have left for name, and finds out
// what it holds of version fi. What is not remembered is read, which may take
// long after a restart: stopped, it goes on from there the next time.
func (p *puller) resume(name string, fi *pb.FileInfo) (*incoming, error) {
	f := p.f
	t := &incoming{f: f, name: tmpName(name), sums: make([]string, len(fi.Blocks))}
	st, err := f.fs.Lstat(t.name)
	if fsys.IsNotExist(err) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	known := f.knownPartial(t.name)
	if st.Mode().Perm() != 0o600 {
		// It was complete, with permissions of its own, and not put in place
		// then. Some storages refuse: they have no permissions.
		f.fs.Chmod(t.name, 0o600)
	}
	t.file, err = f.fs.OpenFile(t.name, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrPermission) {
		return t, f.fs.Remove(t.name) // left by another user of this computer
	}
	if err != nil {
		return nil, err
	}
	t.size = st.Size()
	copy(t.sums, known.sums)
	buf, read := blockBuffers.Get().(*[index.BlockSize]byte), false
	defer blockBuffers.Put(buf)
	for i, b := range fi.Blocks {
		off := int64(i) * index.BlockSize
		if t.sums[i] != "" || off+int64(b.Size) > t.size {
			continue
		}
		if err := p.mustStop(read); err != nil {
			return nil, cmp.Or(t.close(nil), err)
		}
		if n, err := t.file.ReadAt(buf[:b.Size], off); n == int(b.Size) && (err == nil || err == io.EOF) {
			h := sha256.Sum256(buf[:n])
			t.sums[i] = string(h[:])
		}
		read = true
		f.activity.Add(1)
	}
	return t, nil
}

// open returns the file, made if there is none yet.
func (t *incoming) open() (fsys.File, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		return t.file, nil
	}
	if err := t.f.makeReserved(tmpDir); err != nil {
		return nil, err
	}
	var err error
	t.file, err = t.f.fs.OpenFile(t.name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	return t.file, err
}

// put writes the i-th block, whose SHA-256 is sum, in its place. The file is
// made for the first one: a version that no connected device has costs no
// more than looking for its first blocks.
func (t *incoming) put(i int, data, sum []byte) error {
	file, err := t.open()
	if err != nil {
		return err
	}
	_, err = file.WriteAt(data, int64(i)*index.BlockSize)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.wrote = true
	if err != nil {
		t.sums[i] = ""
		return t.refused(err)
	}
	t.sums[i] = string(sum)
	return nil
}

// refused notes that the disk did not take what it was given. A file too
// large for it is no reason to receive again what it holds at each attempt:
// it says so again for the first block that is missing.
func (t *incoming) refused(err error) error {
	if !errors.Is(err, syscall.EFBIG) {
		t.bad = cmp.Or(t.bad, err)
	}
	return err
}

func (t *incoming) sync() error {
	if err := t.file.Sync(); err != nil {
		return t.refused(err)
	}
	t.wrote = false
	return nil
}

// close leaves the file for the folder, complete if it now is what done
// describes, or for another download, which goes on from there.
//
// What a disk has refused still reads well from memory, and the disk answers
// that all is well when it is asked again: such a file would pass every
// check, and hold zeros once the memory has forgotten it. It is thrown away.
//
// What is remembered is about the file that was open, not about its name: a
// disk that has left and come back may have another one there, older.
func (t *incoming) close(done *pb.FileInfo) error {
	if t.file == nil {
		return nil
	}
	var err error
	if t.wrote && t.bad == nil {
		err = t.sync()
	}
	st, serr := t.file.Stat()
	if cerr := t.file.Close(); cerr != nil {
		err = cmp.Or(err, t.refused(cerr))
	}
	if t.bad != nil {
		delete(t.f.partials, t.name)
		t.f.fs.Remove(t.name)
		return t.bad
	}
	if len(t.f.partials) >= 100 {
		clear(t.f.partials) // downloads given up since: read again if they resume
	}
	if serr == nil {
		t.f.partials[t.name] = partial{was: stateOf(st), sums: t.sums, file: done}
	}
	return err
}

// sameFile reports whether two entries make the same file, dates and
// permissions included.
func sameFile(a, b *pb.FileInfo) bool {
	return a.ModifiedNs == b.ModifiedNs && a.Permissions == b.Permissions && sameContent(a, b)
}

// download puts together version fi of a file, out of blocks that are already
// in the temporary file of name, in another file of the folder or on one of
// devices, and returns that temporary file, complete and synced.
func (p *puller) download(name string, fi *pb.FileInfo, devices []identity.DeviceID) (string, error) {
	tmp := tmpName(name)
	if k := p.f.knownPartial(tmp); k.file != nil && sameFile(k.file, fi) {
		return tmp, nil
	}
	t, err := p.resume(name, fi)
	if err != nil {
		return "", err
	}
	if err = p.fill(t, fi, devices); err == nil {
		err = p.complete(t, fi)
	}
	if err != nil {
		return "", cmp.Or(t.close(nil), err)
	}
	return tmp, t.close(fi)
}

// fill gives t the blocks of fi that it does not hold.
func (p *puller) fill(t *incoming, fi *pb.FileInfo, devices []identity.DeviceID) error {
	var missing []int
	var room int64 // to write what is missing, beyond what is written over
	for i, b := range fi.Blocks {
		off := int64(i) * index.BlockSize
		if isZeros(b) && off >= t.size {
			t.sums[i] = string(b.Hash) // a hole: nothing was ever written there
		}
		if t.sums[i] == string(b.Hash) {
			continue
		}
		missing = append(missing, i)
		if off+int64(b.Size) > t.size {
			room += int64(b.Size)
		}
	}
	// Devices that have this version but exchange nothing that large for
	// now (or this device does not) are not asked; if that leaves none, the
	// file waits for another network rather than for a device.
	allowed := p.f.allowedSources(devices, fi.Size)
	held := len(allowed) == 0 && len(devices) > 0
	if err := p.f.checkRoom(room); err != nil {
		if held && !p.allHere(fi, missing) {
			return ErrHeld
		}
		return err
	}
	return p.fetchAll(missing, func(i int) error {
		b, data := fi.Blocks[i], zeroBlock[:]
		if !isZeros(b) {
			var err error
			data, err = p.blockData(fi.Name, int64(i)*index.BlockSize, b, allowed)
			if errors.Is(err, ErrNoSource) && held {
				return ErrHeld
			}
			if err != nil {
				return err
			}
		}
		if err := t.put(i, data, b.Hash); err != nil {
			return err
		}
		// A file of many gigabytes takes longer than any stall delay: each
		// block it gains counts, not only the file once applied. Blocks
		// found in a partial download are not gained again: a download that
		// fails over and over at the same block does stall.
		p.f.progressed()
		return nil
	})
}

// allHere reports whether the index knows a place in the folder for each of the
// missing blocks of fi: the file was only moved or copied, and nothing has to be
// sent for it.
func (p *puller) allHere(fi *pb.FileInfo, missing []int) bool {
	for _, i := range missing {
		if isZeros(fi.Blocks[i]) {
			continue
		}
		if places, err := p.f.db.BlockLocations(fi.Blocks[i].Hash); err != nil || len(places) == 0 {
			return false
		}
	}
	return true
}

// zeroBlock is a block of zeros, most of what a disk image holds, and zeroSum
// its SHA-256: no device has to send it.
var (
	zeroBlock [index.BlockSize]byte
	zeroSum   = sync.OnceValue(func() string {
		h := sha256.Sum256(zeroBlock[:])
		return string(h[:])
	})
)

func isZeros(b *pb.BlockInfo) bool {
	return b.Size == index.BlockSize && string(b.Hash) == zeroSum()
}

// leastRoom is what is left free on a disk whatever its size.
const leastRoom = 16 << 20

// checkRoom refuses what the disk has no room for, before anything is asked of
// the other devices. A part of the disk is left to its other uses: full to the
// last byte, no program can write to it any more, the index of this folder
// included. A file that takes next to nothing of what is free still comes: a
// phone full of photos goes on receiving notes.
func (f *Folder) checkRoom(need int64) error {
	free, total, err := f.fs.Space()
	if need == 0 || err != nil {
		return nil // where the system does not tell, the first write that fails does
	}
	kept := min(max(total/100, leastRoom), 1<<30)
	room := max(free-kept, 0)
	if need <= room || need <= free/100 && need <= free-leastRoom {
		return nil
	}
	// The first figure is enough, for a number that changes all the time: the
	// same problem reads the same at each attempt.
	unit := int64(1)
	for room/unit >= 10 {
		unit *= 10
	}
	return fmt.Errorf("%s to receive, the disk has room for %s beside the %s left to its other uses: %w",
		sizeText(need), sizeText(room-room%unit), sizeText(kept), syscall.ENOSPC)
}

func sizeText(n int64) string {
	size, unit := float64(n), 0
	units := []string{"B", "kB", "MB", "GB", "TB", "PB"}
	for size >= 999.5 && unit < len(units)-1 {
		size, unit = size/1000, unit+1
	}
	return fmt.Sprintf("%.3g %s", size, units[unit])
}

// complete gives t, which holds every block of fi, its size, its permissions
// and its date, syncs it and checks it as a whole.
func (p *puller) complete(t *incoming, fi *pb.FileInfo) error {
	file, err := t.open() // nothing was put in it if it is empty, or all zeros
	if err != nil {
		return err
	}
	t.wrote = true
	if err := file.Truncate(fi.Size); err != nil {
		return t.refused(err)
	}
	// Synced with the content, they need no sync of their own. Neither does
	// the temporary name: the rename and the sync of its directory follow.
	if err := p.setMetadata(t.name, fi, nil); err != nil {
		return err
	}
	if err := t.sync(); err != nil {
		return err
	}
	// Everything has been received: this last reading is progress, for as long
	// as it takes.
	got, n, err := hashBlocks(p.ctx, tellingReader{io.NewSectionReader(file, 0, fi.Size+1), p.f.progressed})
	if err == nil && (n != fi.Size || !sameBlocks(got, fi.Blocks)) {
		err = errors.New("downloaded file does not match its block list")
	}
	if p.ctx.Err() == nil {
		t.bad = err
	}
	return err
}

// tellingReader calls tell for each read.
type tellingReader struct {
	io.Reader
	tell func()
}

func (r tellingReader) Read(b []byte) (int, error) {
	r.tell()
	return r.Reader.Read(b)
}

// fetchAll calls fetch for every missing block, several at a time, until all
// are there, one fails or the pull must stop.
func (p *puller) fetchAll(missing []int, fetch func(i int) error) error {
	workers := min(p.f.cfg.MaxBlockParallelism, len(missing))
	if workers <= 1 {
		for n, i := range missing {
			if err := p.mustStop(n > 0); err != nil {
				return err
			}
			if err := fetch(i); err != nil {
				return err
			}
		}
		return nil
	}
	var firstErr atomic.Pointer[error]
	var wg sync.WaitGroup
	ch := make(chan int)
	for range workers {
		wg.Go(func() {
			for i := range ch {
				if err := fetch(i); err != nil {
					firstErr.CompareAndSwap(nil, &err)
				}
			}
		})
	}
	for n, i := range missing {
		if err := p.mustStop(n > 0); err != nil {
			firstErr.CompareAndSwap(nil, &err)
		}
		if firstErr.Load() != nil {
			break
		}
		ch <- i
	}
	close(ch)
	wg.Wait()
	if err := firstErr.Load(); err != nil {
		return *err
	}
	return nil
}

// blockData returns a verified block, from a local file if possible.
func (p *puller) blockData(name string, off int64, b *pb.BlockInfo, devices []identity.DeviceID) ([]byte, error) {
	locs, err := p.f.db.BlockLocations(b.Hash)
	if err != nil {
		return nil, err
	}
	for _, l := range locs {
		if data, err := p.f.readVerified(l.Name, int64(l.Index)*index.BlockSize, b.Size, b.Hash); err == nil {
			return data, nil
		}
	}
	if p.src == nil || len(devices) == 0 {
		return nil, ErrNoSource
	}
	data, err := p.src.Fetch(p.ctx, devices, p.f.cfg.ID, name, off, b.Size, b.Hash)
	if err != nil {
		return nil, err
	}
	if h := sha256.Sum256(data); len(data) != int(b.Size) || string(h[:]) != string(b.Hash) {
		return nil, errors.New("block received from a peer failed verification")
	}
	return data, nil
}

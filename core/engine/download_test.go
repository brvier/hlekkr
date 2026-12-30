package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
)

// numbered is a content of n blocks, all different, and a few bytes more.
func numbered(n int) []byte {
	out := bytes.Repeat([]byte("0123456789abcdef"), n*index.BlockSize/16)
	for i := range out {
		out[i] ^= byte(1 + i/index.BlockSize)
	}
	return append(out, "the end"...)
}

// limitedSource gives so many blocks, then no device has any.
type limitedSource struct {
	*source
	left int
}

func (s *limitedSource) Fetch(ctx context.Context, devs []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
	if s.left == 0 {
		return nil, ErrNoSource
	}
	s.left--
	return s.source.Fetch(ctx, devs, folder, name, off, size, hash)
}

// weakDisk refuses, when told to, what a temporary file was given since its
// last sync. Like Linux it says so once: what is lost still reads well from
// memory, and the next sync answers that all is well.
type weakDisk struct {
	*fsys.MemFS
	refuse  bool                 // the next sync of a temporary file
	written map[string][]int64   // offsets, by temporary file, since its last sync
	lost    map[string]lostParts // by file
}

type lostParts map[int64]int // offset -> length

type weakFile struct {
	fsys.File
	disk *weakDisk
	name string
}

func newWeakDisk(m *fsys.MemFS) *weakDisk {
	return &weakDisk{MemFS: m, written: map[string][]int64{}, lost: map[string]lostParts{}}
}

func (d *weakDisk) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	f, err := d.MemFS.OpenFile(name, flag, perm)
	if err != nil || !strings.HasSuffix(name, ".tmp") {
		return f, err
	}
	if d.lost[name] == nil {
		d.lost[name] = lostParts{}
	}
	return &weakFile{f, d, name}, nil
}

func (f *weakFile) WriteAt(b []byte, off int64) (int, error) {
	f.disk.written[f.name] = append(f.disk.written[f.name], off)
	delete(f.disk.lost[f.name], off)
	return f.File.WriteAt(b, off)
}

func (f *weakFile) Sync() error {
	written := f.disk.written[f.name]
	delete(f.disk.written, f.name)
	if !f.disk.refuse {
		return f.File.Sync()
	}
	f.disk.refuse = false
	for _, off := range written {
		f.disk.lost[f.name][off] = index.BlockSize
	}
	return &fs.PathError{Op: "sync", Path: f.name, Err: syscall.EIO}
}

func (d *weakDisk) Remove(name string) error {
	delete(d.lost, name)
	return d.MemFS.Remove(name)
}

func (d *weakDisk) RenameNoReplace(from, to string) error {
	err := d.MemFS.RenameNoReplace(from, to)
	if err == nil {
		d.lost[to] = d.lost[from]
		delete(d.lost, from)
	}
	return err
}

// readAgain returns what the disk itself holds of a file, once the memory has
// forgotten it.
func (d *weakDisk) readAgain(t *testing.T, name string) []byte {
	t.Helper()
	data, err := d.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for off, n := range d.lost[name] {
		clear(data[off:min(off+int64(n), int64(len(data)))])
	}
	return data
}

// TestDiskRefusesPartOfADownload: what the disk has refused once is written
// again, although it reads well from memory and the next sync says that all
// is well.
func TestDiskRefusesPartOfADownload(t *testing.T) {
	big := numbered(5)
	for _, c := range []struct {
		name   string
		blocks int // given before the source goes away, and the disk fails
	}{
		{"complete", 6},
		{"in the middle", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.fs.WriteFile("video.mp4", big, clock.now())
			a.scan()
			send(t, a, b)
			disk := newWeakDisk(b.fs)
			b.use(func(fsys.FS) fsys.FS { return disk })

			disk.refuse = true
			if st := b.pull(&limitedSource{newSource(a), c.blocks}); st.Failed != 1 {
				t.Errorf("the failure of the disk is not reported: %+v", st)
			}
			if s, _ := b.f.Status(); len(s.Errors) != 1 || !strings.Contains(s.Errors[0].Message, "input/output error") {
				t.Errorf("errors: %+v", s.Errors)
			}
			if st := b.pull(newSource(a)); st.Applied != 1 {
				t.Fatalf("second pull: %+v", st)
			}
			if !bytes.Equal(disk.readAgain(t, "video.mp4"), big) {
				t.Error("the disk does not hold what the index says")
			}
		})
	}
}

// tmpNames are the files of n's temporary directory.
func tmpNames(t *testing.T, n *tnode) []string {
	t.Helper()
	entries, err := n.fs.ReadDir(tmpDir)
	if err != nil && !fsys.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestChangedWhileReceiving: a file that changes elsewhere faster than it
// comes arrives all the same. What was received of a version serves the next
// one, and there is never more than one unfinished copy of the file.
func TestChangedWhileReceiving(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	const blocks = 8
	box := numbered(blocks)
	save := func() { clock.tick(); a.fs.WriteFile("mail.mbox", box, clock.now()) }
	save()
	a.scan()
	send(t, a, b)
	src := &hookSource{source: newSource(a)}
	for round := range 4 {
		asked := 0
		src.hook = func() {
			if asked++; asked == 2 {
				copy(box[(4+round)*index.BlockSize:], fmt.Sprintf("message %d", round))
				if round == 2 {
					box = box[:len(box)-5] // shorter
				}
				save()
			}
		}
		b.pull(src)
		a.scan()
		send(t, a, b)
		if left := tmpNames(t, b); len(left) > 1 {
			t.Fatalf("round %d: %d unfinished copies of one file: %v", round, len(left), left)
		}
	}
	src.hook = func() {}
	if st := b.pull(src); st.Applied != 1 || !bytes.Equal([]byte(b.read("mail.mbox")), box) {
		t.Fatalf("pull: %+v", st)
	}
	// Each block once, and again those that have changed since.
	if src.calls > blocks+1+2*4 {
		t.Errorf("%d blocks asked for a file of %d", src.calls, blocks+1)
	}
	if left := tmpNames(t, b); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// TestUnfinishedConflict: the winner of a conflict and the version that
// becomes a copy are received apart, each going on from where it was.
func TestUnfinishedConflict(t *testing.T) {
	defer func(d time.Duration) { pullSlice = d }(pullSlice)
	pullSlice = 0
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b, c := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}), newNode(t, "c", clock, Config{})
	one := numbered(3)
	other := bytes.ToUpper(one)
	a.fs.WriteFile("disk.img", one, clock.now())
	clock.tick()
	c.fs.WriteFile("disk.img", other, clock.now())
	a.scan()
	c.scan()
	send(t, a, b)
	send(t, c, b)
	src := newSource(a, c)
	for i := 0; ; i++ {
		b.f.Interrupt()
		if st := b.pull(src); !st.Interrupted {
			break
		}
		if i > 20 {
			t.Fatal("no end")
		}
	}
	if src.calls != 2*4 {
		t.Errorf("%d blocks asked for two files of 4", src.calls)
	}
	tree := liveTree(b)
	if len(tree) != 2 || tree["disk.img"] != string(other) {
		t.Fatalf("%d files", len(tree))
	}
	for name, content := range tree {
		if IsConflictName(name) && content != string(one) {
			t.Error("the copy holds something else than the other version")
		}
	}
	if left := tmpNames(t, b); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// TestUselessTemporaryFiles: what an interrupted download has left goes away
// once no device has that file to give, and what earlier versions named
// otherwise with it; nothing else does.
func TestUselessTemporaryFiles(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	pending := false
	b.f.SetIndexPending(func() bool { return pending })
	a.fs.WriteFile("video.mp4", numbered(4), clock.now())
	a.fs.WriteFile("other.mp4", bytes.ToUpper(numbered(4)), clock.now())
	a.scan()
	send(t, a, b)
	// Of 0.14.4, and what nothing here knows.
	const oldOnes = "0123456789abcdef-0123456789abcdef"
	for _, name := range []string{oldOnes + ".tmp", oldOnes + ".new", "0123456789abcdef.move.old", "notes.tmp"} {
		b.fs.WriteFile(tmpDir+"/"+name, []byte("{}"), clock.now())
	}
	src := &limitedSource{newSource(a), 2}
	b.pull(src)
	src.left = 2
	src.nodes = map[identity.DeviceID]*tnode{} // a is away
	b.pull(src)
	left := tmpNames(t, b)
	if len(left) != 3 || slices.Contains(left, oldOnes+".tmp") || slices.Contains(left, oldOnes+".new") {
		t.Fatalf("after a pull without a device: %v", left)
	}

	// The user has thought better of it: nobody has these files any more.
	a.fs.Remove("video.mp4")
	a.fs.Remove("other.mp4")
	clock.tick()
	a.scan()
	send(t, a, b)
	pending = true // an index is on its way: it may still say otherwise
	b.pull(newSource(a))
	if got := tmpNames(t, b); len(got) != 3 {
		t.Fatalf("while an index is on its way: %v", got)
	}
	pending = false
	b.pull(newSource(a))
	if got := tmpNames(t, b); len(got) != 2 {
		t.Fatalf("left behind: %v", got)
	}
}

// TestTemporaryFileOfAnotherVersion: a file received whole that could not be
// put in place serves the version that comes after, which gets its own
// content, permissions and date.
func TestTemporaryFileOfAnotherVersion(t *testing.T) {
	a, da := onDisk(t, "a", Config{SyncPermissions: true})
	b, db := onDisk(t, "b", Config{SyncPermissions: true})
	in, out := filepath.Join(da, "object"), filepath.Join(db, "object")
	content := numbered(2)
	save := func(perm fs.FileMode, date time.Time) {
		os.Remove(in)
		if err := os.WriteFile(in, content, perm); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(in, date, date)
		a.scan()
		send(t, a, b)
	}
	save(0o444, time.Unix(1600000000, 0))
	src := newSource(a)
	st := b.pull(&hookSource{source: src, hook: func() { os.WriteFile(out, []byte("mine"), 0o644) }})
	if st.Deferred != 1 {
		t.Fatalf("pull: %+v", st)
	}
	// Whatever its date, it has just been received: it is not an old one.
	if err := b.f.CleanReserved(); err != nil {
		t.Fatal(err)
	}
	os.Remove(out)

	content = content[:index.BlockSize+10]
	date := time.Unix(1700000000, 0)
	save(0o640, date)
	if st := b.pull(src); st.Applied != 1 {
		t.Fatalf("second pull: %+v", st)
	}
	fi, err := os.Stat(out)
	if err != nil || fi.Mode().Perm() != 0o640 || !fi.ModTime().Equal(date) {
		t.Errorf("%v %v, %v", fi.Mode(), fi.ModTime(), err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
		t.Error("wrong content")
	}
	if src.calls != 4 {
		t.Errorf("%d blocks asked for, 3 and the one that changed are enough", src.calls)
	}
}

// sizedDisk is a disk that says how large it is.
type sizedDisk struct {
	*fsys.MemFS
	free, total int64
}

func (d sizedDisk) Space() (free, total int64, err error) { return d.free, d.total, nil }

// TestRoomLeftOnTheDisk: a hundredth of the disk is left to its other uses,
// which does not stop a file that takes next to nothing of what is free.
func TestRoomLeftOnTheDisk(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	const mib = 1 << 20
	for _, c := range []struct {
		free, total, need int64
		fits              bool
	}{
		{free: 20 * mib, total: 100 * mib, need: 4 * mib, fits: true},
		{free: 20 * mib, total: 100 * mib, need: 4*mib + 1},
		{free: 3000 * mib, total: 500000 * mib, need: 1976 * mib, fits: true},
		{free: 3000 * mib, total: 500000 * mib, need: 1977 * mib},
		{free: 900 * mib, total: 500000 * mib, need: 9 * mib, fits: true},
		{free: 900 * mib, total: 500000 * mib, need: 10 * mib},
		{free: 17 * mib, total: 500000 * mib, need: 1000, fits: true},
		{free: 16 * mib, total: 500000 * mib, need: 1000},
		{free: 0, total: 500000 * mib, need: 0, fits: true},
	} {
		n.use(func(fsys.FS) fsys.FS { return sizedDisk{n.fs, c.free, c.total} })
		if err := n.f.checkRoom(c.need); (err == nil) != c.fits || err != nil && !storageError(err) {
			t.Errorf("%d bytes free of %d, %d to receive: %v", c.free, c.total, c.need, err)
		}
	}
}

// smallDisk has room for so many bytes, and says how many: the temporary
// files take them, a block at a time.
type smallDisk struct {
	*fsys.MemFS
	free   int64
	eaten  int64 // of these, what another program is about to take
	writes int   // blocks that were given room
	blocks map[string]map[int64]bool
}

func (d *smallDisk) Space() (free, total int64, err error) { return d.free, 100e6, nil }

func (d *smallDisk) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	f, err := d.MemFS.OpenFile(name, flag, perm)
	if err != nil || !strings.HasPrefix(name, tmpDir) {
		return f, err
	}
	if d.blocks[name] == nil {
		d.blocks[name] = map[int64]bool{}
	}
	return &smallFile{f, d, name}, nil
}

func (d *smallDisk) Remove(name string) error {
	d.free += int64(len(d.blocks[name])) * index.BlockSize
	delete(d.blocks, name)
	return d.MemFS.Remove(name)
}

type smallFile struct {
	fsys.File
	disk *smallDisk
	name string
}

func (f *smallFile) WriteAt(b []byte, off int64) (int, error) {
	if !f.disk.blocks[f.name][off] {
		if f.disk.free-f.disk.eaten < index.BlockSize {
			return 0, &fs.PathError{Op: "write", Path: f.name, Err: syscall.ENOSPC}
		}
		f.disk.free -= index.BlockSize
		f.disk.writes++
		f.disk.blocks[f.name][off] = true
	}
	return f.File.WriteAt(b, off)
}

// TestNoRoomForAFile: a file larger than the room left is refused before
// anything is asked for or written, with an error that says how much is
// missing; the disk keeps some room for its other uses, and what is small goes
// on arriving, as deletions do.
func TestNoRoomForAFile(t *testing.T) {
	const reserve = 16 << 20 // of a disk this small
	clock := &testClock{t: time.Unix(1700000000, 0)}
	setup := func(t *testing.T, free int64) (a, b *tnode, disk *smallDisk) {
		a, b = newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		disk = &smallDisk{MemFS: b.fs, free: free, blocks: map[string]map[int64]bool{}}
		b.use(func(fsys.FS) fsys.FS { return disk })
		return a, b, disk
	}
	big := numbered(5)
	save := func(a, b *tnode, content []byte) {
		clock.tick()
		a.fs.WriteFile("video.mp4", content, clock.now())
		a.scan()
		send(t, a, b)
	}

	t.Run("refused", func(t *testing.T) {
		a, b, disk := setup(t, reserve+4<<20) // of which the two small files take one each
		a.write("old.txt", "old")
		syncAll(t, a, b)
		a.fs.Remove("old.txt")
		a.write("a small one.txt", "small")
		save(a, b, big)
		src := newSource(a)
		if st := b.pull(src); st.Failed != 1 || st.Applied != 2 || st.Deferred != 0 {
			t.Errorf("pull: %+v", st)
		}
		if src.calls != 1 || len(tmpNames(t, b)) != 0 || !b.exists("a small one.txt") || b.exists("old.txt") {
			t.Errorf("%d blocks asked for, %v, %v", src.calls, tmpNames(t, b), slices.Collect(maps.Keys(liveTree(b))))
		}
		s, _ := b.f.Status()
		if len(s.Errors) != 1 || !strings.Contains(s.Errors[0].Message, "5.24 MB to receive") || !strings.Contains(s.Errors[0].Message, "2 MB") {
			t.Errorf("errors: %+v", s.Errors)
		}
		disk.free += 5 << 20 // the user has made room
		if st := b.pull(src); st.Applied != 1 || b.read("video.mp4") != string(big) {
			t.Errorf("with enough room: %+v", st)
		}
	})
	t.Run("what is already there", func(t *testing.T) {
		a, b, disk := setup(t, reserve+6<<20)
		save(a, b, big)
		b.pull(&limitedSource{newSource(a), 4})
		disk.free = reserve + 2<<20
		if st := b.pull(newSource(a)); st.Applied != 1 {
			t.Errorf("one block is missing, two fit: %+v", st)
		}
	})
	t.Run("written over", func(t *testing.T) {
		a, b, disk := setup(t, reserve+6<<20)
		save(a, b, big)
		b.pull(&limitedSource{newSource(a), 5})
		save(a, b, bytes.ToUpper(big))
		disk.free = reserve + 1<<20
		if st := b.pull(newSource(a)); st.Applied != 1 {
			t.Errorf("another version takes the place of the first: %+v", st)
		}
	})
	t.Run("full all the same", func(t *testing.T) {
		a, b, disk := setup(t, reserve+6<<20)
		disk.eaten = reserve + 3<<20
		save(a, b, big)
		if st := b.pull(newSource(a)); st.Failed != 1 {
			t.Errorf("pull: %+v", st)
		}
		if len(tmpNames(t, b)) != 0 || disk.free != reserve+6<<20 {
			t.Errorf("left on a full disk: %v", tmpNames(t, b))
		}
	})
	t.Run("not on this network", func(t *testing.T) {
		a, b, _ := setup(t, reserve)
		b.f.SetSourceFilter(func(identity.DeviceID, int64) bool { return false })
		save(a, b, big)
		if st := b.pull(newSource(a)); st.Held != 1 || st.Failed != 0 {
			t.Errorf("a file that waits for another network: %+v", st)
		}
	})
	t.Run("only moved, not on this network", func(t *testing.T) {
		a, b, disk := setup(t, reserve+6<<20)
		save(a, b, big)
		b.pull(newSource(a))
		b.f.SetSourceFilter(func(identity.DeviceID, int64) bool { return false })
		a.rename("video.mp4", "film.mp4")
		a.scan()
		send(t, a, b)
		// Nothing has to be sent, but a second copy does not fit.
		written := disk.writes
		if st := b.pull(newSource(a)); st.Failed != 1 || st.Held != 0 || disk.writes != written {
			t.Errorf("%+v, %d blocks written on a disk without room for them", st, disk.writes-written)
		}
		if !b.exists("video.mp4") {
			t.Error("deleted, although it has no other name here")
		}
		disk.free += 6 << 20
		if st := b.pull(newSource(a)); st.Failed != 0 || b.read("film.mp4") != string(big) || b.exists("video.mp4") {
			t.Errorf("with enough room: %+v, %v", st, slices.Collect(maps.Keys(liveTree(b))))
		}
	})
}

// TestZerosAreNotReceived: the zeros of a file, most of a disk image, are
// neither asked for nor written, and take no room; they are written where
// another version has left something else.
func TestZerosAreNotReceived(t *testing.T) {
	const blocks = 6
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	disk := &smallDisk{MemFS: b.fs, free: 16<<20 + 5<<20, blocks: map[string]map[int64]bool{}}
	b.use(func(fsys.FS) fsys.FS { return disk })
	src := newSource(a)
	save := func(name string, content []byte) {
		clock.tick()
		a.fs.WriteFile(name, content, clock.now())
		a.scan()
		send(t, a, b)
	}
	image := make([]byte, blocks*index.BlockSize+100)
	copy(image[2*index.BlockSize:], "a sector")
	save("disk.img", image)
	if st := b.pull(src); st.Applied != 1 || b.read("disk.img") != string(image) {
		t.Fatalf("pull: %+v", st)
	}
	if src.calls > 2 || disk.free < 16<<20+3<<20 {
		t.Errorf("%d blocks asked for and %d bytes left for a file that holds one block, and an end of a few zeros", src.calls, disk.free)
	}
	empty := make([]byte, blocks*index.BlockSize)
	save("empty.img", empty)
	if st := b.pull(src); st.Applied != 1 || b.read("empty.img") != string(empty) {
		t.Fatalf("pull of zeros only: %+v", st)
	}

	// Of a version full of data, only the zeros of the next one remain to be
	// written.
	disk.free = 16<<20 + 7<<20
	data := numbered(blocks)
	save("raw.img", data)
	src.calls = 0
	b.pull(&limitedSource{src, blocks})
	clear(data[index.BlockSize : 3*index.BlockSize])
	clear(data[blocks*index.BlockSize:])
	save("raw.img", data)
	if st := b.pull(src); st.Applied != 1 || b.read("raw.img") != string(data) {
		t.Fatalf("pull over another version: %+v", st)
	}
	if src.calls > blocks+1 {
		t.Errorf("%d blocks asked for", src.calls)
	}
}

// slowDisk calls read with its name for each block it reads of a temporary
// file, or of a file of the user's.
type slowDisk struct {
	*fsys.MemFS
	read func(name string)
}

type slowFile struct {
	fsys.File
	name string
	read func(name string)
}

func (d *slowDisk) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	f, err := d.MemFS.OpenFile(name, flag, perm)
	if err != nil || !strings.HasSuffix(name, ".tmp") {
		return f, err
	}
	return &slowFile{f, name, d.read}, nil
}

func (d *slowDisk) Open(name string) (fsys.File, error) {
	f, err := d.MemFS.Open(name)
	if err != nil || isReserved(name) {
		return f, err
	}
	return &slowFile{f, name, d.read}, nil
}

func (f *slowFile) Read(b []byte) (int, error) {
	n, err := f.File.Read(b)
	if n > 0 {
		f.read(f.name)
	}
	return n, err
}

func (f *slowFile) ReadAt(b []byte, off int64) (int, error) {
	n, err := f.File.ReadAt(b, off)
	if n > 0 {
		f.read(f.name)
	}
	return n, err
}

// TestCheckingALargeFileIsProgress: a file that has been received whole is
// read once more, for as long as its size takes, and so is one that is already
// here and only gets a date: that is no stall.
func TestCheckingALargeFileIsProgress(t *testing.T) {
	const blocks = 12
	for name, before := range map[string]func(a, b *tnode){
		"received": func(a, b *tnode) {},
		"another date": func(a, b *tnode) {
			syncAll(t, a, b)
			a.fs.Chtimes("video.mp4", a.clock.now())
		},
		"already here": func(a, b *tnode) { b.fs.WriteFile("video.mp4", numbered(blocks), b.clock.now()) },
	} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.fs.WriteFile("video.mp4", numbered(blocks), clock.now())
			clock.t = clock.t.Add(time.Hour)
			before(a, b)
			a.scan()
			send(t, a, b)
			reads, longest := 0, time.Duration(0)
			b.use(func(fsys.FS) fsys.FS {
				return &slowDisk{b.fs, func(string) {
					reads++
					clock.t = clock.t.Add(time.Minute)
					longest = max(longest, clock.now().Sub(b.f.LastProgress()))
				}}
			})
			b.f.progressed()
			if st := b.pull(newSource(a)); st.Applied != 1 || reads < blocks {
				t.Fatalf("pull: %+v, %d reads", st, reads)
			}
			if longest > 2*time.Minute {
				t.Errorf("%v without progress while the file is read at a minute a block", longest)
			}
		})
	}
}

// TestStoppedWhileComparingALargeFile: what the user asks for does not wait
// until a large file, already here or already kept as a conflict copy, has
// been read whole. Nothing is deduced from the part that was.
func TestStoppedWhileComparingALargeFile(t *testing.T) {
	const blocks = 12
	content, other := numbered(blocks), append([]byte("another "), numbered(blocks)...)
	for name, put := range map[string]func(b *tnode) string{ // returns the name of the file that is read
		"already here": func(b *tnode) string {
			b.fs.WriteFile("video.mp4", content, b.clock.now())
			return "video.mp4"
		},
		"already kept": func(b *tnode) string {
			b.fs.WriteFile("video.mp4", other, b.clock.now().Add(-time.Hour))
			b.scan()
			copyName := ConflictName("video.mp4", b.entry("video.mp4"))
			b.fs.WriteFile(copyName, other, b.clock.now())
			return copyName
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.fs.WriteFile("video.mp4", content, clock.now())
			a.scan()
			compared := put(b)
			send(t, a, b)
			before := treeNames(b)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := 0
			b.use(func(fsys.FS) fsys.FS {
				return &slowDisk{b.fs, func(name string) {
					if name != compared {
						return
					}
					if reads++; reads == 2 {
						cancel()
					}
				}}
			})
			if _, err := b.f.Pull(ctx, newSource(a)); !errors.Is(err, context.Canceled) || reads > 3 {
				t.Fatalf("stopped after %d blocks: %v", reads, err)
			}
			if after := treeNames(b); !slices.Equal(after, before) {
				t.Errorf("the folder holds %v, was %v", after, before)
			}
			if st := b.pull(newSource(a)); st.Applied != 1 || b.read("video.mp4") != string(content) {
				t.Fatalf("pull: %+v", st)
			}
			if after := treeNames(b); !slices.Equal(after, before) {
				t.Errorf("the folder holds %v, was %v", after, before)
			}
		})
	}
}

// TestReadingAnUnfinishedDownloadAgain: after a restart, what a download has
// left is read again before the first block is asked for. That stops when the
// pull must, goes on from there the next time, and shows as work under way,
// but not as progress: nothing more has been received.
func TestReadingAnUnfinishedDownloadAgain(t *testing.T) {
	defer func(d time.Duration) { pullSlice = d }(pullSlice)
	const blocks = 6
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	content := numbered(blocks)
	a.fs.WriteFile("video.mp4", content, clock.now())
	a.scan()
	send(t, a, b)
	b.pull(&limitedSource{newSource(a), blocks})
	reads := 0
	b.use(func(fsys.FS) fsys.FS { return &slowDisk{b.fs, func(string) { reads++ }} }) // as after a restart

	clock.t = clock.t.Add(time.Hour)
	before := b.f.LastProgress()
	pullSlice = 0
	src := newSource(a)
	for i := 1; i < blocks; i++ {
		work := b.f.Activity()
		b.f.Interrupt()
		st := b.pull(src)
		if !st.Interrupted || reads != i || src.calls != 0 {
			t.Fatalf("pull %d: %+v, %d blocks read again, %d asked for", i, st, reads, src.calls)
		}
		if b.f.Activity() == work {
			t.Fatalf("pull %d: looks idle", i)
		}
	}
	if got := b.f.LastProgress(); !got.Equal(before) {
		t.Errorf("reading again counts as progress: %v, was %v", got, before)
	}

	// The user acts during the last check, twice: what it reads again is not
	// read a second time to know what is missing.
	for range 2 {
		ctx, cancel := context.WithCancel(context.Background())
		reads = 0
		b.f.fs.(*slowDisk).read = func(string) {
			if reads++; reads == 2 {
				cancel()
			}
		}
		if _, err := b.f.Pull(ctx, src); !errors.Is(err, context.Canceled) || reads > 3 {
			t.Fatalf("stopped after %d blocks: %v", reads, err)
		}
	}
	reads = 0
	if st := b.pull(src); st.Applied != 1 || b.read("video.mp4") != string(content) {
		t.Fatalf("pull: %+v", st)
	}
	if src.calls != 1 || reads != blocks+1 {
		t.Errorf("%d blocks asked for, %d read", src.calls, reads)
	}
}

// TestDiskComesBackDuringADownload: a disk leaves and comes back while the rest
// of a file arrives. The temporary file that was open is completed, and what is
// under its name, on the disk that is back, still lacks these blocks: it must
// not be taken for the other one, and put in place.
func TestDiskComesBackDuringADownload(t *testing.T) {
	const blocks = 6
	for back := 1; back < blocks; back++ {
		t.Run(fmt.Sprintf("at block %d", back), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			content := numbered(blocks - 1)
			a.fs.WriteFile("video.mp4", content, clock.now())
			a.scan()
			send(t, a, b)
			b.pull(&limitedSource{newSource(a), 1})
			disk := b.fs.Copy()
			src := &hookSource{source: newSource(a)}
			src.hook = func() {
				if src.calls == back-1 {
					b.fs.Restore(disk)
				}
			}
			if st, err := b.f.Pull(context.Background(), src); !errors.Is(err, ErrRootMissing) {
				t.Errorf("without its disk: %+v, %v", st, err)
			}
			if b.exists("video.mp4") {
				t.Error("put in place on the disk that is back")
			}
			for range 2 {
				b.scan()
				b.pull(newSource(a))
			}
			if got := b.read("video.mp4"); got != string(content) {
				t.Errorf("in the end %d bytes, the same: %v", len(got), got == string(content))
			}
		})
	}
}

// TestSmallFilesCostLittleMemory: reading a file takes a buffer the size of a
// block, a thousand times what most files hold. It serves the next ones too.
func TestSmallFilesCostLittleMemory(t *testing.T) {
	const files = 300
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	for i := range files {
		a.fs.WriteFile(fmt.Sprintf("f%d.txt", i), []byte(fmt.Sprintf("a small file %d", i)), clock.now())
	}
	perFile := func(what string, fn func()) {
		t.Helper()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		// The race detector has a pool drop a buffer out of four.
		if n := (after.TotalAlloc - before.TotalAlloc) / files; n > index.BlockSize*3/4 {
			t.Errorf("%s allocates %d KiB for a file of a few bytes", what, n>>10)
		}
	}
	perFile("a scan", func() { a.scan() })
	send(t, a, b)
	perFile("a pull", func() { b.pull(newSource(a)) })
}

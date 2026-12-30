package engine

import (
	"fmt"
	"io/fs"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
)

// damaged gives n a disk that has lost what name holds: it reads as zeros, or
// the file is empty. Nothing else tells, the dates of the file are the same.
func damaged(n *tnode, name string, empty bool) *refusingDisk {
	return &refusingDisk{FS: n.fs, name: name, told: true, toldAll: true, forgotten: true, empty: empty}
}

func (n *tnode) startWith(disk fsys.FS) {
	n.t.Helper()
	n.db.Close()
	n.open()
	n.use(func(fsys.FS) fsys.FS { return disk })
}

// TestFileCutShortByTheDisk: after a power cut, or a repair of the disk, a file
// is shorter than it was, while nothing happened to it since it was recorded.
// That is no change of its user's: he is told, and the others keep their copy.
func TestFileCutShortByTheDisk(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	b.write("photo.jpg", "a photo")
	b.write("note.txt", "a note")
	syncAll(t, a, b)
	disk := damaged(b, "photo.jpg", true)
	for range 2 { // starts
		b.startWith(disk)
		for range 2 {
			if st := b.scan(); st.Changed+st.Deleted != 0 {
				t.Fatalf("taken for a change: %+v", st)
			}
			if errs := b.fileErrors(); len(errs) != 1 || errs[0].Name != "photo.jpg" || errs[0].Message != errLost.Error() {
				t.Fatalf("errors %+v", errs)
			}
			clock.t = clock.t.Add(time.Hour)
		}
	}
	syncAll(t, a, b)
	if got := a.read("photo.jpg"); got != "a photo" {
		t.Fatalf("the other device has %q", got)
	}
	a.fs.Remove("photo.jpg") // which is a change like any other
	syncAll(t, a, b)
	assertSame(t, a, b)
	if errs := b.fileErrors(); len(errs) != 0 {
		t.Fatalf("deleted, errors %+v", errs)
	}
}

// otherTimes is a disk that has change times of its own.
type otherTimes struct {
	fsys.FS
	of func(fs.FileInfo) int64
}

type changedAt struct {
	fs.FileInfo
	at int64
}

func (c changedAt) ChangeTime() int64 { return c.at }

func (d otherTimes) Lstat(name string) (fs.FileInfo, error) {
	st, err := d.FS.Lstat(name)
	if err != nil {
		return nil, err
	}
	return changedAt{st, d.of(st)}, nil
}

func (d otherTimes) ReadDir(name string) ([]fs.FileInfo, error) {
	list, err := d.FS.ReadDir(name)
	for i, st := range list {
		list[i] = changedAt{st, d.of(st)}
	}
	return list, err
}

func (d otherTimes) Open(name string) (fsys.File, error) {
	f, err := d.FS.Open(name)
	return timedFile{f, d.of}, err
}

type timedFile struct {
	fsys.File
	of func(fs.FileInfo) int64
}

func (f timedFile) Stat() (fs.FileInfo, error) {
	st, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return changedAt{st, f.of(st)}, nil
}

// TestAnotherSizeAtTheSameDate: a file has another size, and nothing else
// tells that it changed. That is the doing of a program all the same where it
// wrote the file twice within one step of the clock, a scan having read it in
// between, and where the disk has no change times: it may have kept the date.
func TestAnotherSizeAtTheSameDate(t *testing.T) {
	for _, c := range []struct {
		name    string
		of      func(fs.FileInfo) int64
		stopped bool
	}{
		{"written twice at once", func(fs.FileInfo) int64 { return 1700000000e9 }, false},
		{"no change times", func(st fs.FileInfo) int64 { return st.ModTime().UnixNano() }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			n := newNode(t, "n", clock, Config{})
			disk := otherTimes{n.fs, c.of}
			n.startWith(disk)
			date := clock.now()
			n.fs.WriteFile("photo.jpg", []byte("a large photo"), date)
			n.scan()
			clock.t = clock.t.Add(time.Hour)
			if c.stopped {
				n.startWith(disk)
			}
			n.fs.WriteFile("photo.jpg", []byte("a photo"), date)
			if st := n.scan(); st.Changed != 1 || len(n.fileErrors()) != 0 || n.entry("photo.jpg").Size != 7 {
				t.Fatalf("scan %+v, errors %+v, recorded %v", st, n.fileErrors(), n.entry("photo.jpg"))
			}
		})
	}
}

// TestFileRecordedWhileWritten: a scan saw a part of a file during its write,
// at the end of which it has the same times, and the folder was opened again
// before the next scan. The other devices receive the whole file.
func TestFileRecordedWhileWritten(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	disk := otherTimes{b.fs, func(fs.FileInfo) int64 { return 1700000000e9 }}
	b.startWith(disk)
	date, whole := clock.now(), numbered(3)
	b.fs.WriteFile("video.mp4", whole[:len(whole)/2], date)
	b.scan()
	clock.t = clock.t.Add(time.Hour)
	b.startWith(disk)
	b.fs.WriteFile("video.mp4", whole, date)
	if st := b.scan(); st.Changed != 1 || len(b.fileErrors()) != 0 {
		t.Fatalf("scan %+v, errors %+v", st, b.fileErrors())
	}
	syncAll(t, a, b)
	if got := a.read("video.mp4"); got != string(whole) {
		t.Fatalf("the other device has %d bytes of %d", len(got), len(whole))
	}
}

// TestDateOfADamagedFile: another device gives a date or permissions to a file
// of which this disk has lost the content, and nobody knows. The next scan
// would read it again and send what is left of it. It is received again.
func TestDateOfADamagedFile(t *testing.T) {
	for what, change := range map[string]func(a *tnode){
		"date":        func(a *tnode) { a.fs.Chtimes("photo.jpg", a.clock.now()) },
		"permissions": func(a *tnode) { a.fs.Chmod("photo.jpg", 0o600) },
	} {
		for _, known := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/known %v", what, known), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true})
				a.fs.WriteFile("photo.jpg", numbered(2), clock.now())
				syncAll(t, a, b)
				b.startWith(damaged(b, "photo.jpg", false))
				b.scan()
				if known {
					block := b.entry("photo.jpg").Blocks[0]
					if _, err := b.f.ReadBlock("photo.jpg", 0, block.Size, block.Hash); err == nil || len(b.fileErrors()) != 1 {
						t.Fatalf("read: %v, errors %+v", err, b.fileErrors())
					}
				}
				clock.t = clock.t.Add(time.Hour)
				change(a)
				a.scan()
				send(t, a, b)
				b.pull(newSource(a))
				if st := b.scan(); st.Changed != 0 {
					t.Errorf("what is left of it is taken for a change: %+v", st)
				}
				syncAll(t, a, b)
				assertSame(t, a, b)
				if got := b.read("photo.jpg"); got != string(numbered(2)) || a.read("photo.jpg") != got {
					t.Fatalf("%d bytes here, %d there", len(got), len(a.read("photo.jpg")))
				}
				if errs := b.fileErrors(); len(errs) != 0 {
					t.Fatalf("errors %+v", errs)
				}
			})
		}
	}
}

// readings counts how many times each file is opened to be read.
type readings struct {
	fsys.FS
	of map[string]int
}

func (r readings) Open(name string) (fsys.File, error) {
	r.of[name]++
	return r.FS.Open(name)
}

// TestDateOnAPhone: where the disk has no change times, no scan reads again a
// file that another device gave a date to. The photos of a phone are not read
// one after the other for a date either.
func TestDateOnAPhone(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	count := readings{of: map[string]int{}}
	b.use(func(f fsys.FS) fsys.FS {
		count.FS = otherTimes{f, func(fs.FileInfo) int64 { return 0 }}
		return count
	})
	a.write("photo.jpg", "a photo")
	syncAll(t, a, b)
	clear(count.of)
	clock.tick()
	a.fs.Chtimes("photo.jpg", clock.now())
	syncAll(t, a, b)
	assertSame(t, a, b)
	if count.of["photo.jpg"] != 0 || !sameDates(a, b, "photo.jpg") {
		t.Fatalf("read %d times, same date %v", count.of["photo.jpg"], sameDates(a, b, "photo.jpg"))
	}
}

func sameDates(a, b *tnode, name string) bool {
	x, err := a.fs.Lstat(name)
	y, err2 := b.fs.Lstat(name)
	return err == nil && err2 == nil && x.ModTime().Equal(y.ModTime())
}

// TestDateOfARefusedFile: the content that this disk has refused still reads
// well from memory when another device gives the file a date. It is written
// again rather than believed, and is there once the memory has gone.
func TestDateOfARefusedFile(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	b.write("note.txt", "a note")
	syncAll(t, a, b)
	disk := &refusingDisk{FS: b.fs, name: "photo.jpg"}
	b.use(func(fsys.FS) fsys.FS { return disk })
	b.write("photo.jpg", "a photo")
	syncAll(t, a, b)
	if errs := b.fileErrors(); len(errs) != 1 || a.read("photo.jpg") != "a photo" {
		t.Fatalf("the other device has %q, errors %+v", a.read("photo.jpg"), errs)
	}
	clock.tick()
	a.fs.Chtimes("photo.jpg", clock.now())
	syncAll(t, a, b)
	disk.forgotten = true
	b.startWith(disk)
	syncAll(t, a, b)
	if errs := b.fileErrors(); len(errs) != 0 {
		t.Errorf("errors %+v", errs)
	}
	assertIndexOnDisk(t, b)
}

// TestPermissionsOfADamagedFile: the user gives permissions to a file that is
// known to be damaged. What the disk has left of it is still no new version.
func TestPermissionsOfADamagedFile(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true})
	b.write("photo.jpg", "a photo")
	syncAll(t, a, b)
	disk := damaged(b, "photo.jpg", false)
	b.startWith(disk)
	b.scan()
	block := b.entry("photo.jpg").Blocks[0]
	b.f.ReadBlock("photo.jpg", 0, block.Size, block.Hash)
	b.fs.Chmod("photo.jpg", 0o600)
	syncAll(t, a, b)
	if errs := b.fileErrors(); len(errs) != 1 || a.read("photo.jpg") != "a photo" {
		t.Fatalf("the other device has %q, errors %+v", a.read("photo.jpg"), errs)
	}
	// Put back from a backup, date included, it is whole again.
	disk.name = ""
	b.fs.WriteFile("photo.jpg", []byte("a photo"), time.Unix(0, b.entry("photo.jpg").ModifiedNs))
	b.fs.Chmod("photo.jpg", 0o600)
	syncAll(t, a, b)
	if errs := b.fileErrors(); len(errs) != 0 || a.entry("photo.jpg").Permissions != 0o600 {
		t.Fatalf("restored: %v, errors %+v", a.entry("photo.jpg"), errs)
	}
}

// TestDamagedFileInAConflict: the version of a damaged file loses against
// another one. Its conflict copy comes from the device that has it whole, and
// is not made of what is left of it here.
func TestDamagedFileInAConflict(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b, c := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}), newNode(t, "c", clock, Config{})
	b.write("photo.jpg", "a photo")
	syncAll(t, b, c)
	a.write("photo.jpg", "a better one")
	b.startWith(damaged(b, "photo.jpg", false))
	b.scan()
	block := b.entry("photo.jpg").Blocks[0]
	b.f.ReadBlock("photo.jpg", 0, block.Size, block.Hash)
	for range 2 { // c is away the first time
		if a.scan(); len(b.fileErrors()) != 1 {
			t.Fatalf("errors %+v", b.fileErrors())
		}
		send(t, a, b)
		if st := b.pull(newSource(a)); st.Applied != 0 || len(conflictCopies(b)) != 0 {
			t.Fatalf("pull %+v: %v", st, liveTree(b))
		}
	}
	syncAll(t, a, b, c)
	assertSame(t, a, b)
	assertSame(t, a, c)
	copies := conflictCopies(a)
	if a.read("photo.jpg") != "a better one" || len(copies) != 1 || a.read(copies[0]) != "a photo" {
		t.Fatalf("in the end: %v", liveTree(a))
	}
	if errs := b.fileErrors(); len(errs) != 0 {
		t.Fatalf("errors %+v", errs)
	}
}

// TestLostFilesAfterARestart: the error of a file that the disk does not give
// back lasts as long as the damage, not as long as the daemon runs.
func TestLostFilesAfterARestart(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	n.fs.WriteFile("photo.raw", numbered(2), clock.now())
	n.scan()
	disk := &badDisk{FS: n.fs, offsets: map[int64]bool{index.BlockSize: true}}
	n.startWith(disk)
	block := n.entry("photo.raw").Blocks[1]
	n.f.ReadBlock("photo.raw", index.BlockSize, block.Size, block.Hash)
	before := n.fileErrors()
	if len(before) != 1 {
		t.Fatalf("errors %+v", before)
	}
	clock.t = clock.t.Add(time.Hour)
	n.startWith(disk)
	n.scan()
	if errs := n.fileErrors(); len(errs) != 1 || errs[0].Message != before[0].Message || !errs[0].Time.Equal(before[0].Time) {
		t.Fatalf("after a restart %+v, before %+v", errs, before)
	}
	disk.offsets = nil
	clock.t = clock.t.Add(time.Hour)
	n.scan() // nobody else asks for it
	for range 2 {
		if errs := n.fileErrors(); len(errs) != 0 {
			t.Fatalf("it reads well, errors %+v", errs)
		}
		n.startWith(disk)
	}
}

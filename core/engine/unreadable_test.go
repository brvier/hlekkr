package engine

import (
	"errors"
	"io/fs"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// badDisk does not give back the blocks of photo.raw at the given offsets:
// it returns err, or something else than what was written if err is nil.
type badDisk struct {
	fsys.FS
	offsets map[int64]bool
	err     error
}

type badFile struct {
	fsys.File
	disk *badDisk
}

func (d *badDisk) Open(name string) (fsys.File, error) {
	f, err := d.FS.Open(name)
	if err != nil || name != "photo.raw" {
		return f, err
	}
	return &badFile{f, d}, nil
}

func (f *badFile) ReadAt(b []byte, off int64) (int, error) {
	n, err := f.File.ReadAt(b, off)
	if !f.disk.offsets[off] {
		return n, err
	}
	if f.disk.err != nil {
		return 0, &fs.PathError{Op: "read", Path: "photo.raw", Err: f.disk.err}
	}
	b[0] ^= 1
	return n, err
}

func (n *tnode) local(name string) *pb.FileInfo {
	n.t.Helper()
	fi, err := n.db.Local(name)
	if err != nil {
		n.t.Fatal(err)
	}
	return fi
}

func countEvents(n *tnode, typ EventType) (count int) {
	for _, e := range n.events {
		if e.Type == typ {
			count++
		}
	}
	return count
}

// TestUnreadableFile: a disk does not give back what this device has recorded.
// The others only see a device without that block: its own user is told, once,
// and as long as it lasts, which file it is.
func TestUnreadableFile(t *testing.T) {
	for _, c := range []struct {
		name    string
		err     error
		message string
	}{
		{"the disk says so", syscall.EIO, "cannot be read on this disk: input/output error"},
		{"the disk says nothing", nil, "no longer holds what was recorded: is the disk damaged?"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a := newNode(t, "a", clock, Config{})
			a.fs.WriteFile("photo.raw", numbered(4), clock.now())
			a.write("note.txt", "fine")
			a.scan()
			photo := a.local("photo.raw")
			disk := &badDisk{FS: a.fs, err: c.err}
			a.use(func(fsys.FS) fsys.FS { return disk })
			ask := func(blocks ...int) {
				t.Helper()
				for _, i := range blocks {
					b, off := photo.Blocks[i], int64(i)*index.BlockSize
					_, err := a.f.ReadBlock("photo.raw", off, b.Size, b.Hash)
					if disk.offsets[off] != errors.Is(err, ErrBlockNotFound) || !disk.offsets[off] && err != nil {
						t.Fatalf("block %d: %v", i, err)
					}
				}
			}
			told := func(want bool) {
				t.Helper()
				errs := a.fileErrors()
				if !want && len(errs) != 0 || want && (len(errs) != 1 || errs[0].Name != "photo.raw" || errs[0].Message != c.message) {
					t.Fatalf("errors %+v, one expected: %v", errs, want)
				}
			}
			clock.t = clock.t.Add(time.Hour)
			a.scan()
			ask(0, 1, 2, 3)
			told(false)

			disk.offsets = map[int64]bool{index.BlockSize: true, 3 * index.BlockSize: true}
			a.events = nil
			ask(0, 1, 2, 3)
			told(true)
			since := a.fileErrors()[0].Time
			clock.t = clock.t.Add(time.Hour)
			a.scan() // which does not read a file that has not changed
			ask(0, 1, 2, 3)
			told(true)
			if n := countEvents(a, EventFileError); n != 1 || !a.fileErrors()[0].Time.Equal(since) || a.f.RescanNeeded() {
				t.Errorf("told %d times, %v then %v", n, since, a.fileErrors()[0].Time)
			}
			disk.offsets = nil
			ask(1)
			told(false)

			for what, mend := range map[string]func(){
				"replaced": func() { a.fs.WriteFile("photo.raw", numbered(5), clock.now()) },
				"restored": func() { a.fs.WriteFile("photo.raw", numbered(4), clock.now()) },
				"deleted":  func() { a.fs.Remove("photo.raw") },
			} {
				a.fs.WriteFile("photo.raw", numbered(4), clock.now())
				a.scan()
				disk.offsets = map[int64]bool{index.BlockSize: true}
				ask(1)
				told(true)
				disk.offsets = nil
				clock.t = clock.t.Add(time.Minute)
				mend()
				a.scan()
				if errs := a.fileErrors(); len(errs) != 0 {
					t.Errorf("%s: %+v", what, errs)
				}
			}
		})
	}
}

// TestBlockOfAChangedFile: a file that is no longer what the index says is no
// damaged one. If its change is not a recent one, nothing has noticed it: a
// scan is asked for, once.
func TestBlockOfAChangedFile(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	for _, c := range []struct {
		name string
		do   func(n *tnode)
		scan bool
	}{
		{"changed a while ago", func(n *tnode) {
			n.fs.WriteFile("f.txt", []byte("two"), clock.now())
			clock.t = clock.t.Add(time.Hour)
		}, true},
		{"longer now", func(n *tnode) {
			n.fs.WriteFile("f.txt", []byte("shorter, then longer"), clock.now())
			clock.t = clock.t.Add(time.Hour)
		}, true},
		{"changed just now", func(n *tnode) {
			clock.t = clock.t.Add(time.Hour)
			n.fs.WriteFile("f.txt", []byte("two"), clock.now())
		}, false},
		{"replaced by one of the same date", func(n *tnode) {
			clock.t = clock.t.Add(time.Hour)
			st, _ := n.fs.Lstat("f.txt")
			n.fs.WriteFile("f.txt", []byte("two"), st.ModTime())
		}, false},
		{"gone", func(n *tnode) {
			n.fs.Remove("f.txt")
			clock.t = clock.t.Add(time.Hour)
		}, true},
		{"a directory now", func(n *tnode) {
			n.fs.Remove("f.txt")
			n.fs.Mkdir("f.txt", 0o755)
			clock.t = clock.t.Add(time.Hour)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newNode(t, "a", clock, Config{})
			a.write("f.txt", "one")
			a.scan()
			a.f.RescanNeeded()
			b := a.local("f.txt").Blocks[0]
			clock.tick()
			c.do(a)
			for i := range 2 {
				_, err := a.f.ReadBlock("f.txt", 0, b.Size, b.Hash)
				if !errors.Is(err, ErrBlockNotFound) || errors.Is(err, ErrOutdated) != (c.scan && i == 0) {
					t.Errorf("request %d: %v", i+1, err)
				}
				if got := a.f.RescanNeeded(); got != (c.scan && i == 0) {
					t.Errorf("request %d: scan asked for: %v", i+1, got)
				}
				a.scan()
			}
			if errs := a.fileErrors(); len(errs) != 0 {
				t.Errorf("errors %+v", errs)
			}
		})
	}
	t.Run("another version asked for", func(t *testing.T) {
		a := newNode(t, "a", clock, Config{})
		a.write("f.txt", "one")
		a.scan()
		clock.t = clock.t.Add(time.Hour)
		if _, err := a.f.ReadBlock("f.txt", 0, 3, make([]byte, 32)); !errors.Is(err, ErrBlockNotFound) || a.f.RescanNeeded() || len(a.fileErrors()) != 0 {
			t.Errorf("%v, errors %+v", err, a.fileErrors())
		}
	})
}

// TestReceivingFromADamagedFile: what a device receives is first looked for in
// its own files. One that the disk does not give back is noticed there too,
// and one that this pull has just replaced is not taken for damaged.
func TestReceivingFromADamagedFile(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	content := numbered(2)
	a.fs.WriteFile("photo.raw", content, clock.now())
	syncAll(t, a, b)
	a.fs.WriteFile("z copy.raw", content, clock.now())
	a.scan()
	send(t, a, b)
	b.use(func(fsys.FS) fsys.FS {
		return &badDisk{FS: b.fs, err: syscall.EIO, offsets: map[int64]bool{0: true}}
	})
	src := newSource(a)
	if st := b.pull(src); st.Applied != 1 || src.calls != 1 || b.read("z copy.raw") != string(content) {
		t.Fatalf("pull: %+v, %d blocks asked for", st, src.calls)
	}
	if errs := b.fileErrors(); len(errs) != 1 || errs[0].Name != "photo.raw" {
		t.Errorf("errors %+v", errs)
	}

	c := newNode(t, "c", clock, Config{})
	syncAll(t, a, c)
	a.fs.WriteFile("photo.raw", []byte("something else"), clock.now())
	a.fs.WriteFile("z other copy.raw", content, clock.now())
	a.scan()
	send(t, a, c)
	c.f.RescanNeeded()
	if st := c.pull(newSource(a)); st.Applied != 2 {
		t.Fatalf("pull: %+v", st)
	}
	if errs := c.fileErrors(); len(errs) != 0 || c.f.RescanNeeded() {
		t.Errorf("errors %+v", errs)
	}
}

package engine

import (
	"os"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
)

// writtenFS is a disk where a program goes on writing to a file while it is
// read.
type writtenFS struct {
	fsys.FS
	name  string
	write func() // nil once the program is done
	read  int64  // how much of the file was read
}

type writtenFile struct {
	fsys.File
	disk *writtenFS
}

func (w *writtenFS) Open(name string) (fsys.File, error) {
	f, err := w.FS.Open(name)
	if err != nil || name != w.name {
		return f, err
	}
	return &writtenFile{f, w}, nil
}

func (f *writtenFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	f.disk.read += int64(n)
	if f.disk.write != nil {
		f.disk.write()
	}
	return n, err
}

// writes puts on n a file of some blocks that a program writes to, at each
// read and whenever write is called.
func (n *tnode) writes(name string, blocks int) *writtenFS {
	n.t.Helper()
	n.write(name, string(make([]byte, blocks*index.BlockSize)))
	w := &writtenFS{FS: n.fs, name: name}
	w.write = func() {
		f, err := n.fs.OpenFile(name, os.O_WRONLY, 0)
		if err == nil {
			_, err = f.Write([]byte(n.clock.now().String()))
		}
		if err != nil {
			n.t.Fatal(err)
		}
		f.Close()
	}
	n.on(w)
	return w
}

// indexed reports whether n's index has name as it is on the disk.
func (n *tnode) indexed(name string) bool {
	n.t.Helper()
	fi, err := n.db.Local(name)
	if err != nil {
		n.t.Fatal(err)
	}
	st, err := n.fs.Lstat(name)
	if err != nil {
		n.t.Fatal(err)
	}
	return fi != nil && !fi.Deleted && fi.Size == st.Size() && fi.ModifiedNs == st.ModTime().UnixNano()
}

// TestFileWrittenForLong: a file that a program writes without a pause (a
// virtual machine, a recording) is not read over and over: the scans, which
// each change of the file starts, leave it alone for longer and longer. It is
// an error once that has lasted, told once, and leaves soon after the last
// write, with its error.
func TestFileWrittenForLong(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("small.txt", "small")
	w := n.writes("disk.img", 4)
	began := n.clock.t
	for n.clock.t.Sub(began) < time.Hour {
		w.write()
		st := n.scan()
		if st.Busy != 1 || st.RetryAfter <= 0 || st.RetryAfter > 5*time.Minute {
			t.Fatalf("scan: %+v", st)
		}
		if n.f.RescanNeeded() {
			t.Fatal("a file that is still being written is not to be scanned again at once")
		}
		lasted := n.clock.t.Sub(began)
		switch errs := n.fileErrors(); {
		case lasted < 9*time.Minute && len(errs) != 0:
			t.Fatalf("an error after %v: %v", lasted, errs)
		case lasted > 11*time.Minute && (len(errs) != 1 || errs[0].Name != "disk.img"):
			t.Fatalf("errors after %v: %v", lasted, errs)
		}
		n.clock.t = n.clock.t.Add(7 * time.Second)
	}
	if limit := int64(25 * 2 * index.BlockSize); w.read > limit {
		t.Fatalf("%d MiB read in an hour, want %d at most", w.read>>20, limit>>20)
	}
	if got := n.errorEvents(); got != 1 {
		t.Fatalf("told %d times", got)
	}
	if !n.indexed("small.txt") {
		t.Fatal("the other files wait for this one")
	}

	w.write()
	w.write = nil
	ended := n.clock.t
	for st := n.scan(); !n.indexed("disk.img"); st = n.scan() {
		if n.clock.t = n.clock.t.Add(st.RetryAfter); st.RetryAfter <= 0 || n.clock.t.Sub(ended) > time.Minute {
			t.Fatalf("not indexed %v after the last write: %+v", n.clock.t.Sub(ended), st)
		}
	}
	if errs := n.fileErrors(); len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
}

// TestFileWrittenForAMoment: a download or a copy leaves a few seconds after
// its end.
func TestFileWrittenForAMoment(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	w := n.writes("film.mkv", 4)
	for range 20 {
		w.write()
		n.scan()
		n.clock.t = n.clock.t.Add(time.Second)
	}
	w.write()
	w.write = nil
	ended := n.clock.t
	st := n.scan()
	for !n.indexed("film.mkv") && st.RetryAfter > 0 {
		n.clock.t = n.clock.t.Add(st.RetryAfter)
		st = n.scan()
	}
	if waited := n.clock.t.Sub(ended); !n.indexed("film.mkv") || waited > 5*time.Second {
		t.Fatalf("indexed %v, %v after the last write", n.indexed("film.mkv"), waited)
	}
	if n.errorEvents() != 0 || st.Busy != 0 || st.RetryAfter != 0 {
		t.Fatalf("errors %v, %+v", n.fileErrors(), st)
	}
}

// TestReceivedWhileWrittenHere: a new version comes for a file that a program
// is writing here. It waits for the scan that will read the file, without
// asking for one after the other, and both are kept.
func TestReceivedWhileWrittenHere(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("journal", "one")
	syncAll(t, a, b)
	a.write("journal", "two, from a")
	a.scan()
	send(t, a, b)
	w := b.writes("journal", 4)
	for range 5 {
		w.write()
		if st := b.scan(); st.Busy != 1 {
			t.Fatalf("scan: %+v", st)
		}
		if st := b.pull(newSource(a)); st.Applied != 0 || st.Deferred != 1 || b.f.RescanNeeded() {
			t.Fatalf("pull: %+v", st)
		}
		clock.tick()
	}
	w.write = nil
	written := b.read("journal")
	clock.t = clock.t.Add(time.Minute)
	syncAll(t, a, b)
	assertSame(t, a, b)
	if !has(a, written) || !has(a, "two, from a") {
		t.Fatal("one of the two versions is missing")
	}
}

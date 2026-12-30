package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// powerCuts are what a power cut leaves of the changes of names and of
// attributes that nothing synced: the first keep(n) of n. The contents that
// nothing synced are always lost.
var powerCuts = []struct {
	name string
	keep func(n int) int
}{
	{"nothing kept", func(int) int { return 0 }},            // btrfs, back to its last transaction
	{"names kept", func(n int) int { return n }},            // ext4, the new files are empty
	{"first changes", func(n int) int { return n * 2 / 3 }}, // in between
}

// oneByOne is a filesystem that cannot be synced as a whole.
type oneByOne struct{ fsys.FS }

func (oneByOne) SyncAll() error { return errors.ErrUnsupported }

// syncModes are the two ways a filesystem is synced.
var syncModes = []struct {
	name string
	wrap func(fsys.FS) fsys.FS
}{
	{"whole", func(f fsys.FS) fsys.FS { return f }},
	{"one by one", func(f fsys.FS) fsys.FS { return oneByOne{f} }},
}

// use gives n's engine the filesystem that wrap makes of its own.
func (n *tnode) use(wrap func(fsys.FS) fsys.FS) {
	n.t.Helper()
	n.f = New(n.f.Config(), wrap(n.fs), n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
}

// powerCut stops n at once, and starts it again with what its disk held.
func (n *tnode) powerCut() {
	n.t.Helper()
	n.fs.Crash()
	n.db.Close()
	n.open()
}

// assertIndexOnDisk checks that n's disk holds what its index says.
func assertIndexOnDisk(t *testing.T, n *tnode) {
	t.Helper()
	err := n.db.LocalAll(func(fi *pb.FileInfo) error {
		st, err := n.fs.Lstat(fi.Name)
		switch {
		case fi.Deleted:
			if err == nil {
				t.Errorf("%s: deleted in the index, on the disk", fi.Name)
			}
			return nil
		case err != nil:
			t.Errorf("%s: in the index, not on the disk: %v", fi.Name, err)
			return nil
		case fi.Permissions != 0 && permOf(st.Mode()) != fi.Permissions:
			t.Errorf("%s: %o in the index, %o on the disk", fi.Name, fi.Permissions, permOf(st.Mode()))
		}
		if fi.Type != pb.FileType_FILE {
			return nil
		}
		if !st.ModTime().Equal(time.Unix(0, fi.ModifiedNs)) {
			t.Errorf("%s: of %v in the index, %v on the disk", fi.Name, time.Unix(0, fi.ModifiedNs), st.ModTime())
		}
		if st.Size() != fi.Size || !n.f.fileMatchesBlocks(context.Background(), fi.Name, fi.Size, fi.Blocks) {
			t.Errorf("%s: another content on the disk than in the index", fi.Name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if t.Failed() {
		t.FailNow()
	}
}

// TestPowerCutAfterScan: what a user has just written may be nowhere but in
// memory when a scan announces it. After a power cut the disk must not hold
// anything older: the next scan would take it for a change of the user's and
// spread it, over the good copies of the other devices.
func TestPowerCutAfterScan(t *testing.T) {
	for _, mode := range syncModes {
		for _, cut := range powerCuts {
			for _, files := range []int{1, 5} { // synced one by one, then as a whole
				t.Run(fmt.Sprintf("%s/%s/%d", mode.name, cut.name, files), func(t *testing.T) {
					clock := &testClock{t: time.Unix(1700000000, 0)}
					all := Config{SyncPermissions: true, MassDeleteRatio: 2} // everything may go
					a, b := newNode(t, "a", clock, all), newNode(t, "b", clock, all)
					for i := range files {
						b.write(fmt.Sprintf("thesis%d.odt", i), "version 1")
						b.write(fmt.Sprintf("gone%d.txt", i), "to be deleted")
						b.write(fmt.Sprintf("from/moved%d.txt", i), fmt.Sprintf("moved %d", i))
					}
					b.write("private.txt", "keys")
					syncAll(t, a, b)

					b.fs.PowerCuts(cut.keep)
					b.use(mode.wrap)
					b.fs.Rename("from", "to")
					for i := range files {
						b.write(fmt.Sprintf("thesis%d.odt", i), "version 2, three hours of work")
						b.write(fmt.Sprintf("project/src/new%d.go", i), fmt.Sprintf("package new // %d", i))
						b.fs.Remove(fmt.Sprintf("gone%d.txt", i))
					}
					b.fs.Mkdir("empty", 0o700)
					b.fs.Symlink("thesis0.odt", "last")
					b.fs.Chmod("private.txt", 0o600)
					want := liveTree(b)
					b.scan()
					send(t, b, a)
					a.pull(newSource(b))

					b.powerCut()
					assertIndexOnDisk(t, b)
					if st := b.scan(); st.Changed+st.Deleted != 0 {
						t.Errorf("the power cut looks like changes of the user: %+v", st)
					}
					syncAll(t, a, b)
					assertSame(t, a, b)
					if got := liveTree(a); fmt.Sprint(got) != fmt.Sprint(want) {
						t.Fatalf("the other device has\n%v\nwant\n%v", got, want)
					}
				})
			}
		}
	}
}

// TestPowerCutAfterPull is the same for what a device receives, directories,
// permissions and dates included.
func TestPowerCutAfterPull(t *testing.T) {
	for _, mode := range syncModes {
		for _, cut := range powerCuts {
			for _, files := range []int{1, 5} { // synced one by one, then as a whole
				t.Run(fmt.Sprintf("%s/%s/%d", mode.name, cut.name, files), func(t *testing.T) {
					clock := &testClock{t: time.Unix(1700000000, 0)}
					a, b := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true})
					for i := range files {
						a.write(fmt.Sprintf("changed%d.txt", i), "version 1")
						a.write(fmt.Sprintf("dated%d.txt", i), "a date")
						a.write(fmt.Sprintf("closed%d.txt", i), "keys")
						a.write(fmt.Sprintf("dir%d/gone.txt", i), "to be deleted")
					}
					syncAll(t, a, b)

					b.fs.PowerCuts(cut.keep)
					b.use(mode.wrap)
					for i := range files {
						a.write(fmt.Sprintf("changed%d.txt", i), "version 2")
						a.fs.Chtimes(fmt.Sprintf("dated%d.txt", i), clock.now().Add(-time.Hour))
						a.fs.Chmod(fmt.Sprintf("closed%d.txt", i), 0o600)
						a.fs.Remove(fmt.Sprintf("dir%d/gone.txt", i))
						a.fs.Chmod(fmt.Sprintf("dir%d", i), 0o500)
						a.fs.Mkdir(fmt.Sprintf("empty%d", i), 0o700)
						a.write(fmt.Sprintf("new%d/x/y.txt", i), fmt.Sprint(i))
						a.fs.Symlink("target", fmt.Sprintf("link%d", i))
					}
					want := liveTree(a)
					a.scan()
					send(t, a, b)
					if st := b.pull(newSource(a)); st.Failed+st.Deferred != 0 {
						t.Fatalf("pull: %+v", st)
					}

					b.powerCut()
					assertIndexOnDisk(t, b)
					if st := b.scan(); st.Changed+st.Deleted != 0 {
						t.Errorf("the power cut looks like changes of the user: %+v", st)
					}
					syncAll(t, a, b)
					assertSame(t, a, b)
					if got := liveTree(a); fmt.Sprint(got) != fmt.Sprint(want) {
						t.Fatalf("the other device has\n%v\nwant\n%v", got, want)
					}
				})
			}
		}
	}
}

// TestPowerCutAfterAReturn: what left its name and came back is nothing new
// for the index, but the disk may have received only the first half. A power
// cut would take away a directory with all that it holds, and the next scan
// would delete that everywhere.
func TestPowerCutAfterAReturn(t *testing.T) {
	for _, c := range []struct {
		name         string
		leave, enter func(m *fsys.MemFS) error
	}{
		{"directory moved away and back",
			func(m *fsys.MemFS) error { return m.Rename("project", "aside/project") },
			func(m *fsys.MemFS) error { return m.Rename("aside/project", "project") }},
		{"directory below moved away and back",
			func(m *fsys.MemFS) error { return m.Rename("project/src", "aside/src") },
			func(m *fsys.MemFS) error { return m.Rename("aside/src", "project/src") }},
		{"file moved away and back",
			func(m *fsys.MemFS) error { return m.Rename("project/plan.txt", "aside/plan.txt") },
			func(m *fsys.MemFS) error { return m.Rename("aside/plan.txt", "project/plan.txt") }},
		{"directory made again",
			func(m *fsys.MemFS) error { return m.Remove("empty") },
			func(m *fsys.MemFS) error { return m.Mkdir("empty", 0o755) }},
		{"link made again",
			func(m *fsys.MemFS) error { return m.Remove("link") },
			func(m *fsys.MemFS) error { return m.Symlink("project", "link") }},
	} {
		for _, mode := range syncModes {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				all := Config{MassDeleteRatio: 2, Ignores: []string{"/aside"}}
				a, b := newNode(t, "a", clock, all), newNode(t, "b", clock, all)
				b.write("project/src/main.go", "package main")
				b.write("project/plan.txt", "the plan")
				b.fs.Mkdir("empty", 0o755)
				b.fs.Mkdir("aside", 0o755)
				b.fs.Symlink("project", "link")
				syncAll(t, a, b)
				want := liveTree(a)

				b.fs.PowerCuts(func(int) int { return 0 })
				b.use(mode.wrap)
				left := c.leave(b.fs)
				clock.t = clock.t.Add(time.Minute) // the kernel has written that
				if err := cmp.Or(left, c.enter(b.fs)); err != nil {
					t.Fatal(err)
				}
				if st := b.scan(); st.Changed+st.Deleted != 0 {
					t.Errorf("came back: %+v", st)
				}
				b.powerCut()
				if st := b.scan(); st.Changed+st.Deleted != 0 {
					t.Errorf("the power cut looks like changes of the user: %+v", st)
				}
				syncAll(t, a, b)
				if got := liveTree(a); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("the other device has\n%v\nwant\n%v", got, want)
				}
			})
		}
	}
}

// TestPowerCutDuringScan: wherever the cut falls, the index holds nothing
// that the disk has lost.
func TestPowerCutDuringScan(t *testing.T) {
	for _, mode := range syncModes {
		t.Run(mode.name, func(t *testing.T) {
			for cut := 1; ; cut++ {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				n := newNode(t, "n", clock, Config{SyncPermissions: true})
				n.write("old.txt", "version 1")
				n.write("gone.txt", "to be deleted")
				n.scan()
				n.fs.PowerCuts(func(int) int { return 0 })
				n.use(mode.wrap)
				n.write("old.txt", "version 2")
				n.fs.Remove("gone.txt")
				for i := range fewEntries {
					n.write(fmt.Sprintf("new/f%d.txt", i), fmt.Sprint(i))
				}
				n.fs.CrashAfter(cut)
				crashed := crashes(t, func() { n.scan() })
				seq := n.db.Sequence()
				n.powerCut()
				if !crashed {
					if cut == 1 || seq == 0 {
						t.Fatal("nothing to cut")
					}
					assertIndexOnDisk(t, n)
					return
				}
				n.db.LocalAll(func(fi *pb.FileInfo) error {
					if !fi.Deleted && strings.HasPrefix(fi.Name, "new") {
						t.Fatalf("cut %d: %s recorded before it was on the disk", cut, fi.Name)
					}
					return nil
				})
			}
		})
	}
}

// refusingDisk refuses the content of one file as Linux tells it: once to
// whoever syncs everything first, once to whoever asks about that file first,
// and never again. Once the memory has forgotten it, the file has the dates it
// had, and holds zeros (Ext4) or nothing (Btrfs).
type refusingDisk struct {
	fsys.FS
	name             string
	told, toldAll    bool
	forgotten, empty bool
}

func (d *refusingDisk) Lstat(name string) (fs.FileInfo, error) {
	st, err := d.FS.Lstat(name)
	if err == nil && name == d.name && d.forgotten && d.empty {
		st = emptied{st}
	}
	return st, err
}

func (d *refusingDisk) ReadDir(name string) ([]fs.FileInfo, error) {
	list, err := d.FS.ReadDir(name)
	for i, st := range list {
		if path.Join(name, st.Name()) == d.name && d.forgotten && d.empty {
			list[i] = emptied{st}
		}
	}
	return list, err
}

// What is left of the file goes where the engine moves it.
func (d *refusingDisk) RenameNoReplace(from, to string) error {
	err := d.FS.RenameNoReplace(from, to)
	if err == nil && d.name == from {
		d.name = to
	}
	return err
}

func (d *refusingDisk) Exchange(a, b string) error {
	err := d.FS.Exchange(a, b)
	if err == nil && d.name == b {
		d.name = a
	}
	return err
}

type emptied struct{ fs.FileInfo }

func (emptied) Size() int64         { return 0 }
func (e emptied) ChangeTime() int64 { return fsys.ChangeTime(e.FileInfo) }

func (d *refusingDisk) WriteError(name string) error {
	if name == d.name && !d.told {
		d.told = true
		return &fs.PathError{Op: "sync", Path: name, Err: syscall.EIO}
	}
	return nil
}

func (d *refusingDisk) SyncFile(name string) error {
	return cmp.Or(d.WriteError(name), d.FS.SyncFile(name))
}

func (d *refusingDisk) SyncAll() error {
	if !d.toldAll {
		d.toldAll = true
		return syscall.EIO
	}
	return d.FS.SyncAll()
}

func (d *refusingDisk) Open(name string) (fsys.File, error) {
	f, err := d.FS.Open(name)
	if err != nil || name != d.name || !d.forgotten {
		return f, err
	}
	return lostFile{f, d.empty}, nil
}

type lostFile struct {
	fsys.File
	empty bool
}

func (f lostFile) Read(b []byte) (int, error) {
	if f.empty {
		return 0, io.EOF
	}
	n, err := f.File.Read(b)
	clear(b[:n])
	return n, err
}

func (f lostFile) ReadAt(b []byte, off int64) (int, error) {
	if f.empty {
		return 0, io.EOF
	}
	n, err := f.File.ReadAt(b, off)
	clear(b[:n])
	return n, err
}

func (f lostFile) Stat() (fs.FileInfo, error) {
	st, err := f.File.Stat()
	if err == nil && f.empty {
		st = emptied{st}
	}
	return st, err
}

// TestRefusedContentIsNotLost: the disk did not take what the user has just
// saved. The others receive it as long as the memory holds it, and what the
// disk gives back later is no change of the user's: it replaces nothing.
func TestRefusedContentIsNotLost(t *testing.T) {
	const saved = "version 2, that the disk refuses"
	for _, c := range []struct {
		before string
		more   int
		empty  bool
	}{{"", 0, false}, {"version 1", 2 * fewEntries, false}, {"", 2 * fewEntries, true}, {"version 1", 0, true}} {
		for _, mend := range []string{"here", "elsewhere"} {
			before, more := c.before, c.more
			t.Run(fmt.Sprintf("%+v, saved again %s", c, mend), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				b.write("other.txt", "other")
				if before != "" {
					b.write("f.txt", before)
				}
				syncAll(t, a, b)
				disk := &refusingDisk{FS: b.fs, name: "f.txt", empty: c.empty}
				b.use(func(fsys.FS) fsys.FS { return disk })
				b.write("f.txt", saved)
				for i := range more {
					b.write(fmt.Sprintf("more/%d.txt", i), fmt.Sprint(i))
				}
				syncAll(t, b, a)
				if got := a.read("f.txt"); got != saved {
					t.Errorf("the other device has %q", got)
				}
				for range 2 {
					if errs := b.fileErrors(); len(errs) != 1 || errs[0].Name != "f.txt" || !strings.Contains(errs[0].Message, syscall.EIO.Error()) {
						t.Errorf("errors %+v", errs)
					}
					clock.t = clock.t.Add(time.Hour)
					b.scan()
				}

				disk.forgotten = true
				b.db.Close()
				b.open()
				b.use(func(fsys.FS) fsys.FS { return disk })
				if stats := b.scan(); stats.Changed != 0 {
					t.Errorf("after a restart: %+v", stats)
				}
				syncAll(t, b, a)
				if got := a.read("f.txt"); got != saved {
					t.Errorf("after a restart, the other device has %q", got)
				}
				if errs := b.fileErrors(); c.empty && (len(errs) != 1 || errs[0].Name != "f.txt") {
					t.Errorf("after a restart, errors %+v", errs) // it shows without being read
				}
				if mend == "here" {
					b.write("f.txt", "saved again")
					disk.name = ""
				} else {
					a.write("f.txt", "saved again")
				}
				syncAll(t, b, a)
				if errs := b.fileErrors(); len(errs) != 0 || a.read("f.txt") != "saved again" || b.read("f.txt") != "saved again" {
					t.Errorf("saved again: %q and %q, errors %+v", a.read("f.txt"), b.read("f.txt"), errs)
				}
			})
		}
	}
}

// TestRefusedCopyOfWhatAnotherDeviceHas: the user has put a copy of the folder
// here, and the disk has refused a part of it. The entry of the other device
// is taken over: what this disk gives back later is not a version of its own.
func TestRefusedCopyOfWhatAnotherDeviceHas(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("f.txt", "the same on both")
	b.write("f.txt", "the same on both")
	disk := &refusingDisk{FS: b.fs, name: "f.txt"}
	b.use(func(fsys.FS) fsys.FS { return disk })
	a.scan()
	send(t, a, b)
	b.pull(newSource(a))
	refusedOnly(t, b, "f.txt")
	b.scan()
	refusedOnly(t, b, "f.txt")
	version := a.entry("f.txt").Version

	disk.forgotten = true
	b.db.Close()
	b.open()
	b.use(func(fsys.FS) fsys.FS { return disk })
	syncAll(t, b, a)
	if index.Compare(a.entry("f.txt").Version, version) != index.Equal || a.read("f.txt") != "the same on both" {
		t.Errorf("the other device has %q", a.read("f.txt"))
	}
}

// refusedOnly checks that every file of n is recorded, and that name is the
// only one in error, for the content the disk did not take.
func refusedOnly(t *testing.T, n *tnode, name string) {
	t.Helper()
	if errs := n.fileErrors(); len(errs) != 1 || errs[0].Name != name || errs[0].Message != "the disk did not take it: input/output error" {
		t.Fatalf("errors %+v", errs)
	}
	assertIndexOnDisk(t, n)
	for file := range n.fs.Snapshot(".hlekkr") {
		if n.entry(file) == nil {
			t.Fatalf("%s is not recorded", file)
		}
	}
}

// TestDiskRefusesAFile: the system tells once that the disk has refused what
// a file holds, and says that all is well when it is asked again. The error is
// told once too, and stays until the file changes.
func TestDiskRefusesAFile(t *testing.T) {
	for _, files := range []int{2, fewEntries + 1} {
		t.Run(fmt.Sprint(files), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			n := newNode(t, "n", clock, Config{})
			n.use(func(own fsys.FS) fsys.FS { return &refusingDisk{FS: own, name: "f1.txt"} })
			for i := range files {
				n.write(fmt.Sprintf("f%d.txt", i), fmt.Sprint(i))
			}
			for range 3 {
				n.scan()
				refusedOnly(t, n, "f1.txt")
			}
			if got := n.count(EventFileError); got != 1 {
				t.Fatalf("the error was told %d times", got)
			}
			n.write("f1.txt", "saved again")
			n.scan()
			if errs := n.fileErrors(); len(errs) != 0 {
				t.Fatalf("errors %+v", errs)
			}
			assertIndexOnDisk(t, n)
		})
	}
}

// TestDiskRefusesAFileOfTheNextBatch: when everything is synced at once, the
// system tells the first who asks that a write was refused, not which file it
// was for, and says afterwards that all is well.
func TestDiskRefusesAFileOfTheNextBatch(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	name := func(i int) string { return fmt.Sprintf("f%04d.txt", i) }
	const refused = 2*scanBatch + fewEntries // in the third batch
	n.use(func(own fsys.FS) fsys.FS { return &refusingDisk{FS: own, name: name(refused)} })
	for i := range refused + 1 {
		n.write(name(i), fmt.Sprint(i))
	}
	n.scan()
	refusedOnly(t, n, name(refused))
}

// TestDiskRefusesAFileBeingWritten: what is written during a refused sync may
// be only a part of the file: the rest is still missing on the disk.
func TestDiskRefusesAFileBeingWritten(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	told := false
	n.failWhen(func(op, name string) error {
		if op == "sync" && name == "f.txt" && !told {
			told = true
			n.write("f.txt", "partly written again")
			return syscall.EIO
		}
		return nil
	})
	n.write("f.txt", "content")
	n.scan()
	n.scan()
	refusedOnly(t, n, "f.txt")
	n.write("f.txt", "saved again")
	n.scan()
	if errs := n.fileErrors(); len(errs) != 0 {
		t.Fatalf("errors %+v", errs)
	}
	assertIndexOnDisk(t, n)
}

// TestNothingOfAFileIsSafe: the disk refuses what a file holds, then its name
// and its date. After a power cut it would be behind the index: nothing is
// recorded. Once it answers again, the content is still the one it refused.
func TestNothingOfAFileIsSafe(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	answers := 0
	n.failWhen(func(op, name string) error {
		if op == "sync" && name == "f.txt" {
			if answers++; answers <= 2 {
				return syscall.EIO
			}
		}
		return nil
	})
	n.write("f.txt", "content")
	n.scan()
	if errs := n.fileErrors(); len(errs) != 1 || errs[0].Name != "f.txt" || n.entry("f.txt") != nil {
		t.Fatalf("recorded %v, errors %+v", n.entry("f.txt"), errs)
	}
	n.scan()
	refusedOnly(t, n, "f.txt")
}

// TestDiskAnswersAgain: a file that could not even be looked at or opened, on
// a network share gone for a moment, has not been asked of the disk, and an
// error met while everything was synced may come from any other file. Nothing
// is lost, and the next scan or the next pull records it.
func TestDiskAnswersAgain(t *testing.T) {
	works := map[string]func(a, b *tnode){
		"scan": func(_, b *tnode) { b.scan() },
		"pull": func(a, b *tnode) { b.pull(newSource(a)) },
	}
	for what, work := range works {
		for _, failing := range []string{"lstat", "open to sync", "sync all"} {
			t.Run(what+"/"+failing, func(t *testing.T) {
				for nth := 1; ; nth++ {
					clock := &testClock{t: time.Unix(1700000000, 0)}
					a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
					calls := 0
					b.failWhen(func(op, name string) error {
						if failing == "sync all" && op == "open to sync" && name == "f.txt" {
							return syscall.EACCES // closed to its owner: everything is synced instead
						}
						if op == failing && (name == "f.txt" || name == "") {
							if calls++; calls == nth {
								return syscall.EIO
							}
						}
						return nil
					})
					b.write("f.txt", "content")
					if what == "pull" { // which finds it there already
						a.write("f.txt", "content")
						a.scan()
						send(t, a, b)
					}
					work(a, b)
					if calls < nth {
						if nth == 1 {
							t.Fatal("nothing failed")
						}
						return
					}
					work(a, b)
					fi, err := b.db.Local("f.txt")
					if s, _ := b.f.Status(); fi == nil || len(s.Errors) != 0 {
						t.Fatalf("%s %d failed once: recorded %v (%v), errors %v", failing, nth, fi, err, s.Errors)
					}
				}
			})
		}
	}
}

// count returns how many events of a type n's engine sent.
func (n *tnode) count(typ EventType) (c int) {
	for _, e := range n.events {
		if e.Type == typ {
			c++
		}
	}
	return c
}

// TestDirectoryRefused: what a pull puts in a directory the disk does not
// take is not recorded, and the deletions wait: it may be their new place.
func TestDirectoryRefused(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("before/photo.jpg", "pixels")
	a.write("other.txt", "v1")
	syncAll(t, a, b)
	a.fs.Mkdir("after", 0o755)
	a.fs.Rename("before/photo.jpg", "after/photo.jpg")
	a.write("other.txt", "v2")
	a.scan()
	send(t, a, b)
	b.failWhen(func(op, name string) error {
		if op == "sync" && name == "after" {
			return syscall.EIO
		}
		return nil
	})
	st := b.pull(newSource(a))
	if st.Failed != 2 || st.Applied != 1 || st.Deferred != 1 || b.read("before/photo.jpg") != "pixels" {
		t.Fatalf("pull %+v, %v", st, liveTree(b))
	}
	for name, want := range map[string]bool{"after": false, "after/photo.jpg": false, "other.txt": true} {
		if fi, err := b.db.Local(name); err != nil || (fi != nil && fi.GetSize() == 2 || name == "after" && fi != nil) != want {
			t.Errorf("%s: %v %v", name, fi, err)
		}
	}
	b.open()
	syncAll(t, a, b)
	assertSame(t, a, b)
}

// TestGoneBeforeItIsRecorded: a file that leaves between its reading and its
// recording is neither an error nor announced.
func TestGoneBeforeItIsRecorded(t *testing.T) {
	for _, files := range []int{2, fewEntries + 1} {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		n := newNode(t, "n", clock, Config{})
		for i := range files {
			n.write(fmt.Sprintf("f%d.txt", i), fmt.Sprint(i))
		}
		n.failWhen(func(op, name string) error {
			if strings.HasPrefix(op, "sync") {
				n.fs.Remove("f1.txt")
			}
			return nil
		})
		n.scan()
		if s, _ := n.f.Status(); len(s.Errors) != 0 || !n.f.RescanNeeded() {
			t.Fatalf("errors %v", s.Errors)
		}
		assertIndexOnDisk(t, n)
	}
}

// TestDeletedAsSoonAsReceived: the same for a file a pull has just put in
// place, which was received all the same: deleting it is a change of the
// user's, and it does not come back.
func TestDeletedAsSoonAsReceived(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	alone := Config{MassDeleteRatio: 2} // the only file may go
	a, b := newNode(t, "a", clock, alone), newNode(t, "b", clock, alone)
	a.write("d/f.txt", "v1")
	syncAll(t, a, b)
	a.write("d/f.txt", "v2")
	a.scan()
	send(t, a, b)
	b.failWhen(func(op, name string) error {
		if op == "sync" {
			b.fs.Remove("d/f.txt")
		}
		return nil
	})
	b.pull(newSource(a))
	if b.exists("d/f.txt") {
		t.Fatal("not deleted")
	}
	b.open()
	syncAll(t, a, b)
	assertSame(t, a, b)
	if a.exists("d/f.txt") {
		t.Fatalf("it came back: %v", liveTree(a))
	}
}

// TestDiskGoneBeforeTheSync: a disk that leaves between the last look at the
// root and the sync. The directory it was mounted on takes the sync, which then
// says nothing of the disk: back without what had not reached it, it would pass
// for one whose user has deleted that.
func TestDiskGoneBeforeTheSync(t *testing.T) {
	for _, c := range []struct {
		name string
		what string
		work func(a, b *tnode) error
	}{
		{"file received", "f.txt", func(a, b *tnode) error {
			_, err := b.f.Pull(context.Background(), newSource(a))
			return err
		}},
		{"link made by the user", "link", func(a, b *tnode) error {
			b.fs.UserDo(func() error { return b.fs.Symlink("target", "link") })
			_, err := b.f.Scan(context.Background())
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.write("f.txt", "received")
			a.scan()
			send(t, a, b)
			b.fs.PowerCuts(func(int) int { return 0 })
			var disk *fsys.MemFS
			b.failWhen(func(op, name string) error {
				if disk == nil && op == "open to sync" {
					b.fs.Crash()
					disk = b.fs.Copy()
					b.fs.Restore(fsys.NewMemFS("mount point", clock.now))
				}
				return nil
			})
			if err := c.work(a, b); disk == nil || !errors.Is(err, ErrRootMissing) {
				t.Errorf("without the disk: %v", err)
			}
			b.fs.Restore(disk)
			b.open()
			if st := b.scan(); st.Deleted != 0 || b.entry(c.what) != nil {
				t.Errorf("scan %+v, %s: %v", st, c.what, b.entry(c.what))
			}
			syncAll(t, a, b)
			if got := a.read("f.txt") + b.read("f.txt"); got != "receivedreceived" {
				t.Errorf("in the end: %q", got)
			}
		})
	}
}

// TestDiskComesBackBeforeAScanRecords: the user has brought here himself the new
// version of another device, which the scan recognizes. The disk leaves and
// comes back with the older one before that is recorded: the next scan would
// take it for his work, and spread it.
func TestDiskComesBackBeforeAScanRecords(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("f.txt", "first version")
	syncAll(t, a, b)
	a.write("f.txt", "second version")
	a.scan()
	send(t, a, b)
	b.fs.PowerCuts(func(int) int { return 0 })
	st, _ := a.fs.Lstat("f.txt")
	b.fs.WriteFile("f.txt", []byte("second version"), st.ModTime())
	left := false
	b.failWhen(func(op, name string) error {
		if !left && op == "open to sync" && name == "f.txt" {
			left = true
			b.fs.Crash()
		}
		return nil
	})
	if st, err := b.f.Scan(context.Background()); !left || !errors.Is(err, ErrRootMissing) {
		t.Errorf("scan: %+v, %v", st, err)
	}
	if st := b.status(); st.State != StateError || !st.RootMissing {
		t.Errorf("after the scan: %+v", st)
	}
	if got := b.read("f.txt"); got != "first version" {
		t.Fatalf("the disk is back with %q", got)
	}
	syncAll(t, b, a)
	if got := []string{a.read("f.txt"), b.read("f.txt")}; got[0] != "second version" || got[1] != got[0] {
		t.Errorf("in the end: %q", got)
	}
	if st := b.status(); st.State != StateIdle || st.Error != "" {
		t.Errorf("in the end: %+v", st)
	}
}

// TestDiskLeavesAndComesBack: a disk that leaves and comes back in the middle
// of a pull has lost what it had not written yet. The next scan would take that
// for the work of its user, and spread it. He is at work there again already.
func TestDiskLeavesAndComesBack(t *testing.T) {
	const before, during, syncing = "before the next one", "during the next one", "during the sync"
	for _, c := range []struct {
		name string
		work func(a *tnode)
		done string // the last change made on the disk before it leaves
	}{
		{"new file", func(a *tnode) { a.write("new.txt", "new") }, "new.txt"},
		{"new version", func(a *tnode) { a.write("old.txt", "second version") }, "old.txt"},
		{"new directory", func(a *tnode) { a.write("dir/1.txt", "one"); a.write("dir/2.txt", "two") }, "dir/1.txt"},
		{"permissions", func(a *tnode) { a.chmod("old.txt", 0o600) }, "old.txt"},
		{"deletion", func(a *tnode) { a.fs.Remove("first.txt"); a.fs.Remove("old.txt") }, "first.txt"},
	} {
		for _, when := range []string{before, during, syncing} {
			if c.name == "deletion" && when == during {
				continue // nothing is received
			}
			t.Run(c.name+" "+when, func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				cfg := Config{SyncPermissions: true}
				a, b := newNode(t, "a", clock, cfg), newNode(t, "b", clock, cfg)
				a.write("first.txt", "older")
				a.write("old.txt", "first version")
				syncAll(t, a, b)
				clock.tick()
				c.work(a)
				a.write("y.txt", "on its way")
				a.write("z.txt", "received afterwards")
				a.scan()
				send(t, a, b)
				want, modes := liveTree(a), a.modes()
				byHand := path.Join(path.Dir(c.done), "by hand.txt")
				want[byHand], modes[byHand] = "saved once the disk is back", 0o644

				b.fs.PowerCuts(func(int) int { return 0 })
				at := map[string]string{before: "lstat .", during: "create " + tmpDir, syncing: "open to sync ."}[when]
				left := false
				b.failWhen(func(op, name string) error {
					done := slices.ContainsFunc(b.events, func(e Event) bool { return e.Type == EventItemSynced && e.Name == c.done })
					if done && !left && strings.HasPrefix(op+" "+name, at) {
						left = true
						b.fs.Crash()
						b.write(byHand, want[byHand])
					}
					return nil
				})
				b.events = nil
				if err := b.f.Init(); err != nil {
					t.Fatal(err)
				}
				if _, err := b.f.Pull(context.Background(), newSource(a)); !left || !errors.Is(err, ErrRootMissing) {
					t.Errorf("pull: %v", err)
				}
				syncAll(t, b, a)
				if got := liveTree(a); !maps.Equal(got, want) || !maps.Equal(a.modes(), modes) || len(trashContents(a)) != 0 {
					t.Errorf("the other device has %v %v, had %v %v", got, a.modes(), want, modes)
				}
				if got := liveTree(b); !maps.Equal(got, want) || !maps.Equal(b.modes(), modes) {
					t.Errorf("in the end %v %v, want %v %v", got, b.modes(), want, modes)
				}
			})
		}
	}
}

// markerWatch tells whether the marker of a folder stays open.
type markerWatch struct {
	fsys.FS
	open int
	held bool // the root was looked at while the marker was open
}

type watchedMarker struct {
	fsys.File
	of *markerWatch
}

func (w *markerWatch) Open(name string) (fsys.File, error) {
	f, err := w.FS.Open(name)
	if err != nil || name != brand.MountMarker {
		return f, err
	}
	w.open++
	return watchedMarker{f, w}, nil
}

func (m watchedMarker) Close() error {
	m.of.open--
	return m.File.Close()
}

func (w *markerWatch) Lstat(name string) (fs.FileInfo, error) {
	w.held = w.held || name == "." && w.open > 0
	return w.FS.Lstat(name)
}

// TestDiskIsHeld: a scan and a pull hold the disk for as long as they last, and
// no longer. On a phone they do not: the system tells nothing of a disk that
// comes back, and stops a program that has a file open on a card that is taken
// out.
func TestDiskIsHeld(t *testing.T) {
	for _, c := range []struct {
		name string
		disk func(fsys.FS) fsys.FS
		held bool
	}{
		{"on a computer", func(f fsys.FS) fsys.FS { return f }, true},
		{"on a phone", func(f fsys.FS) fsys.FS { return otherTimes{f, func(fs.FileInfo) int64 { return 0 }} }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			var w *markerWatch
			b.use(func(f fsys.FS) fsys.FS {
				w = &markerWatch{FS: c.disk(f)}
				return w
			})
			a.write("from-a.txt", "a")
			a.scan()
			send(t, a, b)
			b.write("from-b.txt", "b")
			for what, work := range map[string]func(){
				"scan": func() { b.scan() },
				"pull": func() { b.pull(newSource(a)) },
			} {
				w.held = false
				if work(); w.held != c.held || w.open != 0 {
					t.Errorf("%s: held %v, %d markers left open", what, w.held, w.open)
				}
			}
			if b.read("from-a.txt") != "a" {
				t.Error("nothing received")
			}
		})
	}
}

// TestDiskComesBackWithADirectoryOpen: a directory that even its owner cannot
// read is opened for the time of a pull, and the disk had already written that
// before it left. It is closed again all the same: it would stay open on every
// device.
func TestDiskComesBackWithADirectoryOpen(t *testing.T) {
	const closed = 0o300
	clock := &testClock{t: time.Unix(1700000000, 0)}
	cfg := Config{SyncPermissions: true}
	a, b := newNode(t, "a", clock, cfg), newNode(t, "b", clock, cfg)
	a.write("d/1.txt", "one")
	a.write("d/2.txt", "two")
	a.chmod("d", closed)
	syncAll(t, a, b)
	a.write("d/1.txt", "one, changed")
	a.write("d/2.txt", "two, changed")
	a.scan()
	send(t, a, b)
	want := liveTree(a)

	b.fs.PowerCuts(func(n int) int { return n - 1 })
	var back []fs.FileMode
	b.failWhen(func(op, name string) error {
		if op == "create" && back == nil && b.read("d/1.txt") == "one, changed" {
			b.fs.Crash()
			back = append(back, b.mode("d"))
		}
		return nil
	})
	if err := b.f.Init(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.f.Pull(context.Background(), newSource(a)); !errors.Is(err, ErrRootMissing) || !slices.Equal(back, []fs.FileMode{0o700}) {
		t.Errorf("pull: %v, the directory was back with %v", err, back)
	}
	if got := b.mode("d"); got != closed {
		t.Errorf("after the pull: %v", got)
	}
	syncAll(t, b, a)
	for _, n := range []*tnode{a, b} {
		if got := liveTree(n); !maps.Equal(got, want) || n.mode("d") != closed {
			t.Errorf("%s has %v, want %v, and the directory is %v", n.fs.Root(), got, want, n.mode("d"))
		}
	}
}

// TestDiskComesBackWithoutAConflictCopy: this device made the copy that keeps
// the version of another one, which gives it up once the conflict is settled
// here. Nobody would have that version any more.
func TestDiskComesBackWithoutAConflictCopy(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b, c := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}), newNode(t, "c", clock, Config{})
	a.write("f.txt", "first version")
	syncAll(t, a, b, c)
	for _, n := range []*tnode{a, c} {
		clock.tick()
		n.write("f.txt", "changed on "+n.fs.Root())
		n.scan()
		send(t, n, b)
	}
	b.fs.PowerCuts(func(int) int { return 0 })
	left := false
	b.failWhen(func(op, name string) error {
		if !left && op == "lstat" && name == "f.txt" && len(liveTree(b)) == 2 {
			left = true
			b.fs.Crash()
		}
		return nil
	})
	if _, err := b.f.Pull(context.Background(), newSource(a, c)); !left || !errors.Is(err, ErrRootMissing) {
		t.Errorf("pull: %v", err)
	}
	syncAll(t, b, a, c)
	for _, n := range []*tnode{a, b, c} {
		got := slices.Sorted(maps.Values(liveTree(n)))
		if want := []string{"changed on " + a.fs.Root(), "changed on " + c.fs.Root()}; !slices.Equal(got, want) {
			t.Errorf("%s has %q, want %q", n.fs.Root(), got, want)
		}
	}
}

// mountedFS is a folder with another disk mounted at mount: syncing the whole
// filesystem of the folder leaves that one as it is.
type mountedFS struct {
	fsys.FS
	mount  string
	synced []string
}

type mountedInfo struct {
	fs.FileInfo
	device uint64
}

func (i mountedInfo) Device() uint64    { return i.device }
func (i mountedInfo) ChangeTime() int64 { return fsys.ChangeTime(i.FileInfo) }

func (m *mountedFS) Lstat(name string) (fs.FileInfo, error) {
	st, err := m.FS.Lstat(name)
	if err != nil {
		return nil, err
	}
	if name == m.mount || strings.HasPrefix(name, m.mount+"/") {
		return mountedInfo{st, 2}, nil
	}
	return mountedInfo{st, 1}, nil
}

func (m *mountedFS) SyncAll() error { return nil }

func (m *mountedFS) SyncFile(name string) error {
	m.synced = append(m.synced, name)
	return m.FS.SyncFile(name)
}

// TestDiskMountedInTheFolder: a sync of the folder's filesystem does not
// reach a disk mounted inside it, whose files are synced by themselves.
func TestDiskMountedInTheFolder(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	for i := range fewEntries {
		n.write(fmt.Sprintf("f%d.txt", i), fmt.Sprint(i))
	}
	n.write("usb/photo.jpg", "pixels")
	m := &mountedFS{mount: "usb"}
	n.use(func(f fsys.FS) fsys.FS { m.FS = f; return m })
	n.scan()
	if !slices.Equal(m.synced, []string{"usb/photo.jpg", "usb"}) {
		t.Fatalf("synced by themselves: %v", m.synced)
	}
}

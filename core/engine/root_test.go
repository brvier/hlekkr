package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// diskFS is a folder whose disk comes and goes: FS is what is there now, and
// before is told of everything that is about to be read.
type diskFS struct {
	fsys.FS
	before func(op, name string)
}

func (d *diskFS) Lstat(name string) (fs.FileInfo, error) {
	d.before("lstat", name)
	return d.FS.Lstat(name)
}

func (d *diskFS) ReadDir(name string) ([]fs.FileInfo, error) {
	d.before("readdir", name)
	return d.FS.ReadDir(name)
}

func (d *diskFS) Open(name string) (fsys.File, error) {
	d.before("open", name)
	return d.FS.Open(name)
}

// through gives n's engine another view of its folder.
func (n *tnode) through(view fsys.FS) {
	n.f = New(n.f.Config(), view, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
}

// bareMount is the directory a disk is mounted on: empty, or with the marker
// of the folder, which was set up there one day without the disk, and a file
// that came then.
func bareMount(t *testing.T, clock *testClock, used bool) *fsys.MemFS {
	bare := newNode(t, "bare", clock, Config{})
	if !used {
		return fsys.NewMemFS("mount point", clock.now)
	}
	bare.write("stray.txt", "stray")
	return bare.fs
}

// TestDiskGoneDuringPullOverAnotherMarker: the directory under the disk has a
// marker too: only the token tells them apart.
func TestDiskGoneDuringPullOverAnotherMarker(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("kept.txt", "kept")
	for i := range 4 {
		a.write(fmt.Sprintf("old%d.txt", i), "x")
	}
	syncAll(t, a, b)
	a.write("big.bin", strings.Repeat("0123456789", index.BlockSize/4))
	a.write("new.txt", "new")
	a.remove("old0.txt")
	a.scan()
	send(t, a, b)

	bare := bareMount(t, clock, true)
	view := &diskFS{FS: b.fs, before: func(string, string) {}}
	b.through(view)
	seq := b.db.Sequence()
	src := &hookSource{source: newSource(a), hook: func() { view.FS = bare }}
	if _, err := b.f.Pull(context.Background(), src); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("pull: %v", err)
	}
	if b.db.Sequence() != seq {
		t.Fatal("recorded")
	}
	if st := b.status(); len(st.Errors) != 0 || !st.RootMissing {
		t.Fatalf("status %+v", st)
	}
	for name := range bare.Snapshot(brand.ReservedDir) {
		if name != "stray.txt" {
			t.Fatalf("%s written under the disk", name)
		}
	}
	view.FS = b.fs
	syncAll(t, a, b)
	assertSame(t, a, b)
}

func (n *tnode) marker() string {
	n.t.Helper()
	return n.read(brand.MountMarker)
}

func (n *tnode) setMarker(content string) {
	n.t.Helper()
	if err := n.fs.WriteFile(brand.MountMarker, []byte(content), n.clock.now()); err != nil {
		n.t.Fatal(err)
	}
}

// TestAnotherDirectoryInPlace: a directory with the marker of another one is
// not the folder, and the reason is given.
func TestAnotherDirectoryInPlace(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	b.write("mine.txt", "mine")
	syncAll(t, a, b)
	right := b.marker()
	a.write("new.txt", "new")
	b.remove("mine.txt")
	a.scan()
	send(t, a, b)
	seq := b.db.Sequence()
	for name, tc := range map[string]struct{ marker, why string }{
		"another folder":         {"folder photos\ntoken 0123456789abcdef0123456789abcdef\n", `another folder, "photos"`},
		"another folder, old":    {"folder photos\n", `another folder, "photos"`},
		"the same, another disk": {"folder f\ntoken 0123456789abcdef0123456789abcdef\n", "not the one that was synchronized"},
		"the same, never bound":  {"folder f\n", "not the one that was synchronized"},
		"damaged":                {"", "not the one that was synchronized"},
	} {
		b.setMarker(tc.marker)
		check := func(what string, err error) {
			t.Helper()
			if !errors.Is(err, ErrRootMissing) || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("%s: %s: %v", name, what, err)
			}
			if st := b.status(); st.State != StateError || !st.RootMissing || st.Error != err.Error() || !b.f.RootMissing() {
				t.Fatalf("%s: %s: status %+v", name, what, st)
			}
		}
		_, err := b.f.Scan(context.Background())
		check("scan", err)
		_, err = b.f.Pull(context.Background(), newSource(a))
		check("pull", err)
		check("init", b.f.Init())
		b.open()
		check("start", b.f.Init())
		if b.db.Sequence() != seq || b.exists("new.txt") || b.marker() != tc.marker {
			t.Fatalf("%s: touched: %v", name, liveTree(b))
		}
	}
	b.setMarker(right)
	syncAll(t, a, b)
	assertSame(t, a, b)
	if a.exists("mine.txt") || !b.exists("new.txt") {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// asBefore puts n's folder in the state version 0.14.4 leaves it in: a marker
// that says only the name of a folder, and an index that knows no token, and
// the change times of files alone.
func (n *tnode) asBefore(folder string) {
	n.t.Helper()
	n.setMarker("folder " + folder + "\n")
	if err := n.db.SetMeta(tokenMeta, nil); err != nil {
		n.t.Fatal(err)
	}
	var others []string
	if err := n.db.LocalAll(func(fi *pb.FileInfo) error {
		if fi.Type != pb.FileType_FILE {
			others = append(others, fi.Name)
		}
		return nil
	}); err != nil {
		n.t.Fatal(err)
	}
	n.setCtimes(func(string) int64 { return 0 }, others...)
	n.db.Close()
	n.open()
}

// setCtimes has the index of n know other change times for these files.
func (n *tnode) setCtimes(ctime func(name string) int64, names ...string) {
	n.t.Helper()
	if err := n.db.Update(func(tx *index.Tx) error {
		for _, name := range names {
			if err := tx.SetCtime(name, ctime(name)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		n.t.Fatal(err)
	}
}

// TestFolderOfEarlierVersion: a folder set up by an earlier version gets its
// token when it is opened, whatever the moment a crash cuts it short, and is
// told from the directory under its disk from then on.
func TestFolderOfEarlierVersion(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	n.write("a.txt", "a")
	n.write("d/b.txt", "b")
	n.scan()
	seq := n.db.Sequence()
	for step := 1; ; step++ {
		n.asBefore("f")
		n.fs.CrashAfter(step)
		crashed := crashes(t, func() { n.f.Init() })
		n.fs.Crash()
		n.db.Close()
		n.open()
		if err := n.f.Init(); err != nil {
			t.Fatalf("crash %d: %v", step, err)
		}
		token, err := n.db.Meta(tokenMeta)
		if err != nil || len(token) != 32 || n.marker() != "folder f\ntoken "+string(token)+"\n" {
			t.Fatalf("crash %d: marker %q, token %q, %v", step, n.marker(), token, err)
		}
		if st := n.scan(); st != (ScanStats{}) || n.db.Sequence() != seq {
			t.Fatalf("crash %d: scan %+v", step, st)
		}
		if !crashed {
			break
		}
	}

	// The marker of a folder that lost its content in a crash is as good.
	n.asBefore("f")
	n.setMarker("")
	if err := n.f.Init(); err != nil || !strings.HasPrefix(n.marker(), "folder f\ntoken ") {
		t.Fatalf("%v, marker %q", err, n.marker())
	}
}

// TestMarkerThatCannotBeWritten: a folder on a full or read-only disk goes on
// after an update as it did before it, and gets its token when it can.
func TestMarkerThatCannotBeWritten(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("a.txt", "a")
	n.scan()
	n.asBefore("f")
	refuse := true
	n.failWhen(func(op, name string) error {
		if refuse && op == "create" {
			return syscall.EROFS
		}
		return nil
	})
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
	n.write("b.txt", "b")
	if st := n.scan(); st.Changed != 1 {
		t.Fatalf("scan: %+v", st)
	}
	n.setMarker("folder photos\n")
	if _, err := n.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("scan of another folder: %v", err)
	}
	n.setMarker("folder f\n")
	refuse = false
	if err := n.f.Init(); err != nil || !strings.HasPrefix(n.marker(), "folder f\ntoken ") {
		t.Fatalf("%v, marker %q", err, n.marker())
	}
	n.scan()
	n.setMarker("folder f\n")
	if _, err := n.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("scan without the token: %v", err)
	}
}

// lockedFS is a folder whose marker cannot be read.
type lockedFS struct{ fsys.FS }

func (l lockedFS) Open(name string) (fsys.File, error) {
	if name == brand.MountMarker {
		return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EACCES}
	}
	return l.FS.Open(name)
}

// TestMarkerThatCannotBeRead: a folder that was set up waits for its disk to
// answer; a new one cannot be set up there, and it is said at once.
func TestMarkerThatCannotBeRead(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("a.txt", "a")
	n.scan()
	n.through(lockedFS{n.fs})
	if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("a folder that was set up: %v", err)
	}
	n.newIndex()
	n.through(lockedFS{n.fs})
	if err := n.f.Init(); !errors.Is(err, syscall.EACCES) || errors.Is(err, ErrRootMissing) {
		t.Fatalf("a new folder: %v", err)
	}
}

// TestEarlierVersionWithoutItsDisk: the first start after an update, without
// the disk of the folder: what is there instead does not become the folder.
func TestEarlierVersionWithoutItsDisk(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	for name, tc := range map[string]struct {
		marker string
		files  map[string]string
		why    string
	}{
		"mount point, no marker":            {"", nil, "marker missing"},
		"mount point":                       {"folder f\n", nil, "none of the files"},
		"mount point, files received there": {"folder f\n", map[string]string{".DS_Store": "x", "stray.txt": "x"}, "none of the files"},
		"disk of another folder":            {"folder photos\n", map[string]string{"a.txt": "another a"}, `another folder, "photos"`},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, "n", clock, Config{})
			n.write("a.txt", "a")
			n.write("b.txt", "b")
			n.scan()
			seq := n.db.Sequence()
			n.asBefore("f")
			disk := n.fs
			n.fs = fsys.NewMemFS("instead", clock.now)
			if tc.marker != "" {
				n.setMarker(tc.marker)
			}
			for file, content := range tc.files {
				n.write(file, content)
			}
			n.open()
			for range 2 {
				if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || !strings.Contains(err.Error(), tc.why) {
					t.Fatalf("init: %v", err)
				}
				if _, err := n.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) {
					t.Fatalf("scan: %v", err)
				}
			}
			_, err := n.fs.Lstat(brand.MountMarker)
			if marked := err == nil; marked != (tc.marker != "") || marked && n.marker() != tc.marker || n.db.Sequence() != seq {
				t.Fatal("touched")
			}
			n.fs = disk
			n.open()
			if err := n.f.Init(); err != nil {
				t.Fatal(err)
			}
			if st := n.scan(); st != (ScanStats{}) {
				t.Fatalf("with the disk back: %+v", st)
			}
		})
	}
}

// TestEarlierVersionChangedMeanwhile: what the user changes and deletes while
// the update is made is no reason to refuse the directory, as long as one of
// its files is as it was.
func TestEarlierVersionChangedMeanwhile(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("a.txt", "a")
	n.write("b.txt", "b")
	n.write("c.txt", "c")
	n.write("d.txt", "d")
	n.scan()
	n.asBefore("f")
	n.remove("a.txt")
	n.remove("b.txt")
	n.write("c.txt", "changed")
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
	if st := n.scan(); st.Changed != 1 || st.Deleted != 2 {
		t.Fatalf("scan: %+v", st)
	}
	n.asBefore("f")
	n.remove("c.txt", "d.txt")
	if err := n.f.Init(); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("init of an empty directory: %v", err)
	}
	n.newIndex() // removed and added again
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
}

// TestDirectoryUnderAnotherName: earlier versions left the marker of a
// directory as it was when the folder was added again under another name: its
// files tell that it is the right one.
func TestDirectoryUnderAnotherName(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("a.txt", "a")
	n.write("b.txt", "b")
	n.scan()
	n.asBefore("former")
	n.remove("a.txt")
	if err := n.f.Init(); err != nil || !strings.HasPrefix(n.marker(), "folder f\ntoken ") {
		t.Fatalf("%v, marker %q", err, n.marker())
	}
	if st := n.scan(); st.Changed != 0 || st.Deleted != 1 {
		t.Fatalf("scan: %+v", st)
	}

	// Added again with a new index: nothing to compare with, the user has
	// just chosen the directory.
	n.setMarker("folder former\ntoken 0123456789abcdef0123456789abcdef\n")
	n.newIndex()
	if err := n.f.Init(); err != nil || !strings.HasPrefix(n.marker(), "folder f\ntoken ") || strings.Contains(n.marker(), "0123") {
		t.Fatalf("%v, marker %q", err, n.marker())
	}
}

// TestIndexLost: the folder is added again with the index gone, or used by
// another computer through the same disk: the marker stays as it is.
func TestIndexLost(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("a.txt", "a")
	n.scan()
	first, marker := n.f, n.marker()
	n.newIndex()
	if err := n.f.Init(); err != nil || n.marker() != marker {
		t.Fatalf("%v, marker %q, was %q", err, n.marker(), marker)
	}
	for _, f := range []*Folder{n.f, first} {
		if _, err := f.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestEmptyFolderKeepsItsDisk: a folder that holds nothing yet is not set up
// again in the directory under its disk.
func TestEmptyFolderKeepsItsDisk(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	if known, err := Known(n.db); err != nil || !known {
		t.Fatalf("known: %v, %v", known, err)
	}
	n.fs = bareMount(t, clock, false)
	n.db.Close()
	n.open()
	if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || n.exists(brand.ReservedDir) {
		t.Fatalf("init: %v", err)
	}
	if err := n.f.Init(); !strings.Contains(err.Error(), "put a file in it") {
		t.Fatalf("init: %v", err)
	}
	n.newIndex()
	if known, err := Known(n.db); err != nil || known {
		t.Fatalf("known: %v, %v", known, err)
	}
}

// TestFileWhereTheDiskGoes: a folder that has held files is not set up again in
// the directory under its disk because a file came there meanwhile: all that is
// not in it would be deleted on the other devices. Nor does it forget what its
// disk is known by.
func TestFileWhereTheDiskGoes(t *testing.T) {
	for name, earlier := range map[string]bool{"set up by this version": false, "by an earlier one": true} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			n := newNode(t, "n", clock, Config{})
			n.write("a.txt", "a")
			n.scan()
			if earlier {
				n.asBefore("f")
			}
			token, err := n.db.Meta(tokenMeta)
			if err != nil {
				t.Fatal(err)
			}
			seq, disk := n.db.Sequence(), n.fs
			n.fs = bareMount(t, clock, false)
			n.write("stray.txt", "stray")
			n.open()
			if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || n.exists(brand.ReservedDir) {
				t.Errorf("init: %v", err)
			}
			if _, err := n.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) || n.db.Sequence() != seq {
				t.Errorf("scan: %v, deleted %q", err, deletedNames(n))
			}
			if now, err := n.db.Meta(tokenMeta); err != nil || !bytes.Equal(now, token) {
				t.Errorf("token %q, was %q, %v", now, token, err)
			}
			n.startOn(disk)
			if st := n.scan(); st != (ScanStats{}) {
				t.Errorf("with the disk back: %+v", st)
			}
		})
	}
}

// TestNewFolderWhoseDiskFails: a folder that has recorded nothing yet does not
// forget its disk because the disk fails for a moment: it would then be set up
// in the directory under it, and refuse it once it is back.
func TestNewFolderWhoseDiskFails(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	n.write("photo.jpg", "pixels")
	failed := false
	n.through(&failingFS{&trickyFS{MemFS: n.fs, failOpen: map[string]error{brand.MountMarker: syscall.EIO}},
		func(op, name string) error {
			if op == "lstat" && name == "." && !failed {
				failed = true
				return syscall.EIO
			}
			return nil
		}})
	if err := n.f.Init(); !failed || err == nil {
		t.Fatalf("on a disk that fails: %v", err)
	}
	disk := n.fs
	n.fs = bareMount(t, clock, false)
	n.open()
	if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || n.exists(brand.ReservedDir) {
		t.Errorf("without the disk: %v", err)
	}
	n.fs = disk
	n.open()
	if err := n.f.Init(); err != nil {
		t.Fatalf("with the disk back: %v", err)
	}
	if st := n.scan(); st.Changed != 1 {
		t.Fatalf("scan %+v", st)
	}
}

// TestMarkerLeftByAnotherAttempt: the first attempt to set up a folder wrote its
// marker, and gave up when the disk refused to make its name sure. The next one
// does so before the index relies on it: after a power cut, the folder would
// wait for ever for a disk that is there.
func TestMarkerLeftByAnotherAttempt(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.fs = fsys.NewMemFS("disk", n.clock.now)
	n.fs.PowerCuts(func(int) int { return 0 })
	n.newIndex()
	refused := false
	n.failWhen(func(op, name string) error {
		if !refused && op == "sync directory" && name == brand.ReservedDir {
			refused = true
			return syscall.EIO
		}
		return nil
	})
	if err := n.f.Init(); !refused || err == nil {
		t.Fatalf("on a disk that refuses: %v", err)
	}
	if err := n.f.Init(); err != nil {
		t.Fatalf("again: %v", err)
	}
	n.fs.Crash()
	if err := n.f.Init(); err != nil {
		t.Errorf("after a power cut: %v", err)
	}
}

// TestSetUpBeforeItsDisk: a folder set up in the directory its disk is mounted
// on afterwards follows the disk, as long as it has held nothing, and does not
// go back to that directory.
func TestSetUpBeforeItsDisk(t *testing.T) {
	setUpBeforeItsDisk(t, func(*tnode) {})
}

// TestSetUpBeforeItsDiskWithDeletions: what another device has deleted before
// is nothing that the folder has held.
func TestSetUpBeforeItsDiskWithDeletions(t *testing.T) {
	setUpBeforeItsDisk(t, func(n *tnode) {
		a := newNode(t, "a", n.clock, Config{})
		a.write("old.txt", "old")
		a.scan()
		a.remove("old.txt")
		a.scan()
		send(t, a, n)
		n.scan()
		n.pull(newSource(a))
		if s, err := n.f.Status(); err != nil || s.State != StateIdle || s.NeedFiles+s.NeedDeletions != 0 {
			t.Fatalf("status: %+v, %v", s, err)
		}
	})
}

func setUpBeforeItsDisk(t *testing.T, before func(n *tnode)) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	for step := 0; ; step++ {
		n := newNode(t, "n", clock, Config{})
		before(n)
		under := n.fs
		n.fs = fsys.NewMemFS("disk", clock.now)
		n.write("photo.jpg", "pixels")
		n.open()
		crashed := false
		if step > 0 {
			n.fs.CrashAfter(step)
			crashed = crashes(t, func() { n.f.Init() })
			n.fs.Crash()
			n.write("photo.jpg", "pixels")
			n.db.Close()
			n.open()
		}
		if err := n.f.Init(); err != nil {
			t.Fatalf("crash %d: init: %v", step, err)
		}
		if st := n.scan(); st.Changed != 1 {
			t.Fatalf("crash %d: scan: %+v", step, st)
		}
		disk := n.fs
		n.fs = under
		n.write("other.jpg", "x")
		n.open()
		if err := n.f.Init(); !errors.Is(err, ErrRootMissing) {
			t.Fatalf("crash %d: init without the disk: %v", step, err)
		}
		n.fs = disk
		n.open()
		if err := n.f.Init(); err != nil || n.scan() != (ScanStats{}) {
			t.Fatalf("crash %d: with the disk back: %v", step, err)
		}
		if step > 0 && !crashed {
			break
		}
	}
}

package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/fsys"
)

// nestedFS has another disk mounted on one of its directories, or away.
type nestedFS struct {
	fsys.FS
	at    string
	disk  *fsys.MemFS // nil: away
	enter func(dir string)
}

type infoOn struct {
	fs.FileInfo
	name   string
	device uint64
}

func (i infoOn) Name() string { return i.name }

func (i infoOn) Device() uint64 { return i.device }

func (i infoOn) ChangeTime() int64 { return fsys.ChangeTime(i.FileInfo) }

func (n *nestedFS) route(name string) (on fsys.FS, rest string, nested bool) {
	if n.disk != nil {
		if name == n.at {
			return n.disk, ".", true
		}
		if rest, ok := strings.CutPrefix(name, n.at+"/"); ok {
			return n.disk, rest, true
		}
	}
	return n.FS, name, false
}

func (n *nestedFS) Lstat(name string) (fs.FileInfo, error) {
	on, rest, nested := n.route(name)
	st, err := on.Lstat(rest)
	if err != nil {
		return nil, err
	}
	device := fsys.Device(st)
	if nested {
		device += 100 // than the numbers of the other one
	}
	return infoOn{st, filepath.Base(name), device}, nil
}

func (n *nestedFS) ReadDir(name string) ([]fs.FileInfo, error) {
	if n.enter != nil {
		n.enter(name)
	}
	on, rest, _ := n.route(name)
	list, err := on.ReadDir(rest)
	for i, e := range list {
		if list[i], err = n.Lstat(strings.TrimPrefix(name+"/"+e.Name(), "./")); err != nil {
			return nil, err
		}
	}
	return list, err
}

func (n *nestedFS) Open(name string) (fsys.File, error) {
	on, rest, _ := n.route(name)
	return on.Open(rest)
}

func (n *nestedFS) RenameNoReplace(from, to string) error {
	on, f, a := n.route(from)
	_, t, b := n.route(to)
	if a != b {
		return syscall.EXDEV
	}
	return on.RenameNoReplace(f, t)
}

func (n *nestedFS) SyncFile(name string) error {
	on, rest, _ := n.route(name)
	return on.SyncFile(rest)
}

func (n *nestedFS) SyncDir(name string) error {
	on, rest, _ := n.route(name)
	return on.SyncDir(rest)
}

// TestDiskComesBackDuringAScan: once the disk of the folder is mounted again,
// its directories have another number than the root had when the scan began.
// They are not on another disk for that, and the directory of one that has not
// come back with it was not emptied by its user.
func TestDiskComesBackDuringAScan(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("another disk inside %v", nested), func(t *testing.T) {
			a, b, view := withNestedDisk(t)
			if !nested {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b = newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				for _, name := range []string{"one.txt", "two.txt", "three.txt"} {
					b.write("media/disk/sub/"+name, "on the disk of the folder")
				}
				view = &nestedFS{FS: b.fs}
				b.through(view)
				syncAll(t, a, b)
			}
			known, err := b.f.nestedMounts()
			if err != nil || len(known) != 0 != nested {
				t.Fatalf("disks inside: %v, %v", known, err)
			}
			before := liveTree(a)
			view.enter = func(dir string) {
				if dir == "media" {
					view.enter = nil
					view.disk = nil
					b.fs.Restore(b.fs.Copy())
				}
			}
			if st, err := b.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) {
				t.Errorf("scan: %+v, %v", st, err)
			}
			if now, err := b.f.nestedMounts(); err != nil || !maps.EqualFunc(now, known, bytes.Equal) {
				t.Errorf("disks inside: %v, had %v (%v)", now, known, err)
			}
			if !nested {
				b.remove("media/disk/sub/two.txt")
				delete(before, "media/disk/sub/two.txt")
			}
			b.scan()
			send(t, b, a)
			a.pull(newSource(b))
			if got := liveTree(a); !maps.Equal(got, before) {
				t.Errorf("the other device has %v, had %v", got, before)
			}
		})
	}
}

// withNestedDisk gives a and b the files of a disk mounted in b's folder.
func withNestedDisk(t *testing.T) (a, b *tnode, view *nestedFS) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b = newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	disk := fsys.NewMemFS("nested", clock.now)
	for _, name := range []string{"one.txt", "sub/two.txt", "sub/three.txt"} {
		if err := disk.WriteFile(name, []byte("content of "+name), clock.now()); err != nil {
			t.Fatal(err)
		}
	}
	b.write("before.txt", "b")
	b.write("disk.txt", "beside the disk")
	b.write("later.txt", "l")
	b.fs.MkdirAll("media/disk", 0o755)
	view = &nestedFS{FS: b.fs, at: "media/disk", disk: disk}
	b.through(view)
	syncAll(t, a, b)
	if got := liveTree(a); got["media/disk/sub/two.txt"] != "content of sub/two.txt" {
		t.Fatalf("a: %v", got)
	}
	return a, b, view
}

// TestNestedDiskAway: a disk mounted inside the folder is unmounted: its files
// are deleted nowhere, nothing is written on the directory under it, and the
// user is told.
func TestNestedDiskAway(t *testing.T) {
	a, b, view := withNestedDisk(t)
	disk := view.disk
	view.disk = nil
	a.write("media/disk/new.txt", "new")
	a.write("media/disk/one.txt", "changed")
	a.write("ordinary.txt", "ordinary")
	a.scan()
	send(t, a, b)
	b.write("before.txt", "changed too")
	before := liveTree(a)
	b.events = nil
	for range 3 {
		if st := b.scan(); st.Deleted != 0 {
			t.Fatalf("scan: %+v", st)
		}
		b.pull(newSource(a))
	}
	if errs := b.fileErrors(); len(errs) != 1 || errs[0].Name != "media/disk/" || errs[0].Message != errMountAway.Error() {
		t.Fatalf("errors: %+v", errs)
	}
	told := 0
	for _, e := range b.events {
		if e.Type == EventFileError {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("told %d times", told)
	}
	if b.read("ordinary.txt") != "ordinary" {
		t.Fatal("the rest of the folder has stopped")
	}
	if list, err := b.fs.ReadDir("media/disk"); err != nil || len(list) != 0 {
		t.Fatalf("written under the disk: %v, %v", list, err)
	}
	send(t, b, a)
	a.pull(newSource(b))
	before["before.txt"] = "changed too"
	if got := liveTree(a); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("a: %v", got)
	}

	// Back, with a file deleted on it meanwhile: that one is a deletion.
	view.disk = disk
	disk.Remove("sub/three.txt")
	if st := b.scan(); st.Deleted != 1 || len(b.fileErrors()) != 0 {
		t.Fatalf("with the disk back: %+v, %v", st, b.fileErrors())
	}
}

// TestNestedDiskGivenUp: the directory under the disk is deleted, or takes
// its files, or is excluded: the disk is forgotten.
func TestNestedDiskGivenUp(t *testing.T) {
	forgotten := func(b *tnode) {
		t.Helper()
		if m, err := b.f.nestedMounts(); err != nil || len(m) != 0 {
			t.Fatalf("remembered: %v, %v", m, err)
		}
	}
	t.Run("deleted", func(t *testing.T) {
		a, b, view := withNestedDisk(t)
		view.disk = nil
		b.scan()
		b.remove("media/disk")
		if st := b.scan(); st.Deleted != 5 || len(b.fileErrors()) != 0 {
			t.Fatalf("scan: %+v, errors %v", st, b.fileErrors())
		}
		forgotten(b)
		send(t, b, a)
		if st := a.pull(newSource(b)); st.Applied != 5 || a.exists("media/disk") || !a.exists("disk.txt") {
			t.Fatalf("pull: %+v, a: %v", st, liveTree(a))
		}
	})
	t.Run("moved", func(t *testing.T) {
		_, b, view := withNestedDisk(t)
		disk := view.disk
		view.disk = nil
		for _, name := range []string{"sub/two.txt", "sub/three.txt", "one.txt"} {
			if st := b.scan(); st.Deleted+st.Changed != 0 {
				t.Fatalf("before %s: %+v", name, st)
			}
			content, _ := disk.ReadFile(name)
			st, _ := disk.Lstat(name)
			b.fs.WriteFile("media/disk/"+name, content, st.ModTime())
		}
		if st := b.scan(); st.Deleted+st.Changed != 0 || len(b.fileErrors()) != 0 {
			t.Fatalf("scan: %+v, errors %v", st, b.fileErrors())
		}
		forgotten(b)
		b.remove("media/disk/one.txt")
		if st := b.scan(); st.Deleted != 1 {
			t.Fatalf("scan: %+v", st)
		}
	})
	t.Run("excluded", func(t *testing.T) {
		a, b, view := withNestedDisk(t)
		view.disk = nil
		b.f = New(Config{ID: "f", MaxBlockParallelism: 1, Ignores: []string{"/media"}}, view, b.db, b.id, b.clock.now, nil)
		before := liveTree(a)
		if st := b.scan(); st.Deleted != 0 || len(b.fileErrors()) != 0 {
			t.Fatalf("scan: %+v, errors %v", st, b.fileErrors())
		}
		forgotten(b)
		send(t, b, a)
		a.pull(newSource(b))
		if got := liveTree(a); fmt.Sprint(got) != fmt.Sprint(before) {
			t.Fatalf("a: %v", got)
		}
	})
}

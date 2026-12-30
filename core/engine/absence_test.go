package engine

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
)

// What is not found has not always been deleted: the disk may not be mounted,
// a directory may be unreadable, a name may be left out from now on. Taken for
// deletions, these absences would empty the folder on every other device.

// mountPoint is where the disk of a folder is mounted: without it, what is
// found there is an empty directory of another disk.
type mountPoint struct{ fsys.FS }

// useFS gives n's engine another filesystem, as after a restart.
func (n *tnode) useFS(disk fsys.FS) {
	n.f = New(n.f.Config(), disk, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
}

// deletedNames lists the names n's index holds as deleted.
func deletedNames(n *tnode) (out []string) {
	n.t.Helper()
	all, err := n.db.LocalSince(0, 1<<30)
	if err != nil {
		n.t.Fatal(err)
	}
	for _, fi := range all {
		if fi.Deleted {
			out = append(out, fi.Name)
		}
	}
	return out
}

// An external disk that is not there when the daemon starts, or that goes
// away, leaves its mount point, an empty directory: nothing is deduced from
// it, nor written there.
func TestEmptyMountPointIsNotAnEmptiedFolder(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	for _, name := range []string{"photos/1.jpg", "photos/2.jpg", "notes.txt"} {
		b.write(name, "content of "+name)
	}
	syncAll(t, a, b)
	disk, under := b.fs, fsys.NewMemFS("mount point", clock.now)
	place := &mountPoint{under}
	a.write("new.txt", "written while the disk of b was away")
	a.scan()

	for _, restarted := range []bool{false, true} {
		if restarted {
			b.db.Close()
			b.open()
		}
		b.useFS(place)
		if restarted { // first with nothing to receive, then with a new file
			send(t, a, b)
		}
		// What the daemon does at each of its rounds, twice.
		for range 2 {
			for what, do := range map[string]func() error{
				"init":     b.f.Init,
				"scan":     func() error { _, err := b.f.Scan(context.Background()); return err },
				"pull":     func() error { _, err := b.f.Pull(context.Background(), newSource(a)); return err },
				"cleaning": b.f.CleanReserved,
			} {
				if err := do(); !errors.Is(err, ErrRootMissing) {
					t.Errorf("restarted %v, %s without the disk: %v", restarted, what, err)
				}
			}
		}
		if left := under.Snapshot(""); len(left) != 0 {
			t.Errorf("restarted %v: written in the empty mount point: %v", restarted, left)
		}
		if gone := deletedNames(b); len(gone) != 0 {
			t.Errorf("restarted %v: taken for deleted: %q", restarted, gone)
		}
		if st, err := b.f.Status(); err != nil || st.State != StateError || !st.RootMissing {
			t.Errorf("restarted %v: state %s, root missing %v, %v", restarted, st.State, st.RootMissing, err)
		}
	}
	send(t, b, a)
	a.pull(newSource(b))
	for _, name := range []string{"photos/1.jpg", "photos/2.jpg", "notes.txt"} {
		if !a.exists(name) {
			t.Errorf("%s was deleted on the other device", name)
		}
	}

	place.FS = disk
	if err := b.f.Init(); err != nil {
		t.Fatalf("the disk is back: %v", err)
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
	if b.read("new.txt") == "" || len(deletedNames(b)) != 0 {
		t.Fatal("the folder does not go on where it was")
	}
}

// shutFS fails to list some directories and to open some files.
type shutFS struct {
	*fsys.MemFS
	shut map[string]error
}

func (s *shutFS) ReadDir(name string) ([]fs.FileInfo, error) {
	if err := s.shut[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return s.MemFS.ReadDir(name)
}

func (s *shutFS) Open(name string) (fsys.File, error) {
	if err := s.shut[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return s.MemFS.Open(name)
}

// A directory or a file that cannot be read has not been deleted, nor what
// the directory holds; a file really deleted elsewhere is, in the same scan.
func TestUnreadableIsNotDeleted(t *testing.T) {
	for what, tc := range map[string]struct {
		name  string
		err   error
		shown bool // as an error of the folder
	}{
		"a directory without permission":           {"docs/private", fs.ErrPermission, true},
		"a directory on a damaged disk":            {"docs", errors.New("input/output error"), true},
		"a directory gone while it was looked for": {"docs/private", fs.ErrNotExist, false},
		"a file without permission":                {"docs/letter.txt", fs.ErrPermission, true},
	} {
		t.Run(what, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			files := []string{"docs/letter.txt", "docs/private/deep/2.txt", "docs/private/1.txt"}
			for _, name := range append(files, "gone.txt", "zebra.txt") {
				b.write(name, "content of "+name)
			}
			syncAll(t, a, b)
			disk := &shutFS{b.fs, map[string]error{tc.name: tc.err}}
			b.useFS(disk)
			b.fs.UserDo(func() error { return b.fs.Remove("gone.txt") })
			b.write("docs/letter.txt", "changed: to be read again")
			b.scan()
			if got := deletedNames(b); !slices.Equal(got, []string{"gone.txt"}) {
				t.Errorf("taken for deleted: %q", got)
			}
			if tc.shown != slices.ContainsFunc(b.fileErrors(), func(e FileError) bool { return e.Name == tc.name }) {
				t.Errorf("errors shown: %+v", b.fileErrors())
			}
			send(t, b, a)
			a.pull(newSource(b))
			for _, name := range files {
				if !a.exists(name) {
					t.Errorf("%s was deleted on the other device", name)
				}
			}
			if a.exists("gone.txt") {
				t.Error("setup: the file really deleted is still on the other device")
			}

			clear(disk.shut)
			syncAll(t, a, b)
			assertSame(t, a, b)
			if errs := b.fileErrors(); len(errs) != 0 {
				t.Errorf("errors left once everything can be read: %+v", errs)
			}
		})
	}
}

// Leaving a name out on one device deletes it nowhere: neither here nor on
// the others, whatever becomes of it on either side afterwards.
func TestExcludingANameDeletesNothing(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	names := []string{"notes.bak", "old/draft.bak", "old/list.bak"}
	for _, name := range append(names, "notes.txt") {
		a.write(name, "content of "+name)
	}
	syncAll(t, a, b)
	remains := func(n *tnode, when string, names ...string) {
		t.Helper()
		for _, name := range names {
			if !n.exists(name) || n.read(name) != "content of "+name {
				t.Errorf("%s: %s is gone from %s", when, name, path.Base(n.fs.Root()))
			}
		}
	}
	exchange := func() {
		t.Helper()
		for range 2 {
			b.scan()
			send(t, b, a)
			a.scan()
			send(t, a, b)
			a.pull(newSource(b))
			b.pull(newSource(a))
		}
	}

	b.cfg.Ignores = []string{"*.bak"}
	b.db.Close()
	b.open()
	exchange()
	remains(a, "excluded on b", names...)
	remains(b, "excluded on b", names...)

	b.fs.UserDo(func() error { return b.fs.Remove("notes.bak") })
	exchange()
	remains(a, "deleted on b, where it is excluded", names...)

	a.fs.UserDo(func() error { return a.fs.Remove("old/list.bak") })
	a.write("old/draft.bak", "changed on a")
	exchange()
	remains(b, "deleted and changed on a", "old/draft.bak", "old/list.bak")
	if got := trashContents(b); len(got) != 0 {
		t.Errorf("in the trash of b: %q", got)
	}
}

// What the user deleted since the last scan is not put back before a scan
// recorded it: the file is not one that is still to be received.
func TestDeletedSinceTheScanIsNotPutBack(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("list.txt", "one")
	syncAll(t, a, b)
	a.write("list.txt", "one, two")
	a.scan()
	send(t, a, b)
	b.fs.UserDo(func() error { return b.fs.Remove("list.txt") })
	if st := b.pull(newSource(a)); b.exists("list.txt") || st.Deferred != 1 || !b.f.RescanNeeded() {
		t.Fatalf("pull: %+v, tree %v", st, liveTree(b))
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
	if !strings.Contains(b.read("list.txt"), "two") {
		t.Fatal("setup: a change wins over a deletion")
	}
}

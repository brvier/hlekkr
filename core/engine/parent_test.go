package engine

import (
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// mode returns the permissions of name on n's disk, 0 if there is no such name.
func (n *tnode) mode(name string) fs.FileMode {
	n.t.Helper()
	st, err := n.fs.Lstat(name)
	if fsys.IsNotExist(err) {
		return 0
	}
	if err != nil {
		n.t.Fatal(err)
	}
	return st.Mode().Perm()
}

// sendFirst is send for the first entries only: an index comes in parts.
func sendFirst(t *testing.T, a, b *tnode, entries int) {
	t.Helper()
	files, err := a.db.LocalSince(0, entries)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.f.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), nil, files)); err != nil {
		t.Fatal(err)
	}
}

// TestDirectoryComesBeforeWhatItHolds: a directory that its owner has closed
// to the others is made with its own permissions, or not at all, whatever
// happens while it is received with what it holds. Any others would be taken
// for a change made here, and open it on every device.
func TestDirectoryComesBeforeWhatItHolds(t *testing.T) {
	setup := func(t *testing.T) (a, b *tnode) {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		cfg := Config{SyncPermissions: true}
		a, b = newNode(t, "a", clock, cfg), newNode(t, "b", clock, cfg)
		a.write("private/1.txt", "one")
		a.write("private/2.txt", "two")
		a.scan()
		a.fs.Chmod("private", 0o700) // its entry now comes after the two others
		a.scan()
		return a, b
	}
	check := func(t *testing.T, a, b *tnode) {
		t.Helper()
		syncAll(t, a, b)
		assertSame(t, a, b)
		for _, n := range []*tnode{a, b} {
			if got := n.mode("private"); got != 0o700 {
				t.Errorf("the directory has permissions %v in the end", got)
			}
			if n.read("private/1.txt") != "one" || n.read("private/2.txt") != "two" {
				t.Errorf("not all received: %v", liveTree(n))
			}
		}
	}

	t.Run("its entry is on its way", func(t *testing.T) {
		a, b := setup(t)
		sendFirst(t, a, b, 2)
		b.f.SetIndexPending(func() bool { return true })
		if st := b.pull(newSource(a)); st.Deferred != 2 || b.mode("private") != 0 {
			t.Errorf("pull: %+v, directory made with permissions %v", st, b.mode("private"))
		}
		b.f.SetIndexPending(nil)
		b.scan()
		check(t, a, b)
	})
	for _, op := range []string{"lstat", "mkdir", "chmod", "rename"} {
		t.Run(op+" fails", func(t *testing.T) {
			a, b := setup(t)
			send(t, a, b)
			failed := false
			b.failWhen(func(o, name string) error {
				if failed || o != op || name != "private" && name != strings.TrimSuffix(tmpName("private"), ".tmp")+".new" {
					return nil
				}
				failed = true
				return syscall.EIO
			})
			st := b.pull(newSource(a))
			if got := b.mode("private"); !failed || got != 0 && got != 0o700 {
				t.Errorf("pull: %+v, failed: %v, directory made with permissions %v", st, failed, got)
			}
			check(t, a, b)
		})
	}
	t.Run("stopped at any moment", func(t *testing.T) {
		for cut := 1; ; cut++ {
			a, b := setup(t)
			send(t, a, b)
			b.fs.CrashAfter(cut)
			if !crashes(t, func() { b.pull(newSource(a)) }) {
				b.fs.CrashAfter(0)
				if cut < 5 {
					t.Fatalf("over after %d changes", cut)
				}
				return
			}
			b.fs.CrashAfter(0)
			b.db.Close()
			b.open()
			b.scan()
			if got := b.mode("private"); got != 0 && got != 0o700 {
				t.Errorf("cut %d: permissions %v", cut, got)
			}
			check(t, a, b)
		}
	})
	t.Run("just deleted here", func(t *testing.T) {
		a, b := setup(t)
		syncAll(t, a, b)
		b.fs.UserDo(func() error { return b.fs.RemoveAll("private") })
		a.write("private/3.txt", "three")
		a.scan()
		send(t, a, b)
		b.pull(newSource(a))
		if got := b.mode("private"); got != 0 && got != 0o700 {
			t.Errorf("made again with permissions %v", got)
		}
	})
	t.Run("deleted here before the others hear of it", func(t *testing.T) {
		a, b := setup(t)
		syncAll(t, a, b)
		b.fs.UserDo(func() error { return b.fs.RemoveAll("private") })
		b.scan()
		a.write("private/3.txt", "three")
		a.scan()
		send(t, a, b)
		b.pull(newSource(a))
		if got := b.mode("private"); got != 0o700 || b.read("private/3.txt") != "three" {
			t.Errorf("made again with permissions %v: %v", got, liveTree(b))
		}
		syncAll(t, a, b)
		for _, n := range []*tnode{a, b} {
			if got := n.mode("private"); got != 0o700 || n.read("private/3.txt") != "three" {
				t.Errorf("in the end: permissions %v, %v", got, liveTree(n))
			}
		}
	})
	t.Run("nobody knows it", func(t *testing.T) {
		a, b := setup(t)
		sendFirst(t, a, b, 2)
		if st := b.pull(newSource(a)); st.Applied != 2 || b.mode("private") != 0o755 {
			t.Errorf("pull: %+v, permissions %v", st, b.mode("private"))
		}
	})
}

// TestClosedDirectoryStaysClosed: of two directories that two devices have
// each given their permissions, the most closed one wins. Their dates say
// nothing of it: a directory bears the date of the last name it was given.
func TestClosedDirectoryStaysClosed(t *testing.T) {
	cfg := Config{SyncPermissions: true}
	for _, c := range []struct {
		name            string
		older, newer    fs.FileMode
		want            fs.FileMode
		noPermsOnNewest bool
	}{
		{name: "closed by its owner first", older: 0o700, newer: 0o755, want: 0o700},
		{name: "closed by its owner last", older: 0o755, newer: 0o700, want: 0o700},
		{name: "open to the group rather than to everybody", older: 0o750, newer: 0o705, want: 0o750},
		{name: "as open one way as the other", older: 0o500, newer: 0o700, want: 0o700},
		{name: "not known on one side", older: 0o755, newer: 0o755, want: 0o755, noPermsOnNewest: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, cfg), newNode(t, "b", clock, Config{SyncPermissions: !c.noPermsOnNewest})
			a.write("d/from-a.txt", "a")
			a.fs.Chmod("d", c.older)
			clock.tick()
			b.write("d/from-b.txt", "b")
			b.fs.Chmod("d", c.newer)
			syncAll(t, a, b)
			assertSame(t, a, b)
			for _, n := range []*tnode{a, b} {
				if got := n.mode("d"); got != c.want {
					t.Errorf("permissions %v, %v expected", got, c.want)
				}
				if fi, err := n.db.Local("d"); err != nil || fi.Permissions != permOf(c.want) {
					t.Errorf("recorded: %v, %v", fi, err)
				}
			}
		})
	}
	t.Run("made before its entry came", func(t *testing.T) {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a, b := newNode(t, "a", clock, cfg), newNode(t, "b", clock, cfg)
		a.write("private/1.txt", "one")
		a.scan()
		a.fs.Chmod("private", 0o700)
		a.scan()
		// From a device that does not tell where its index ends.
		sendFirst(t, a, b, 1)
		clock.tick()
		b.pull(newSource(a))
		b.scan()
		syncAll(t, a, b)
		if a.mode("private") != 0o700 || b.mode("private") != 0o700 {
			t.Errorf("permissions %v and %v", a.mode("private"), b.mode("private"))
		}
	})
}

// TestDirectoryOpenedAgain: a user who closes a directory by mistake, and opens
// it again before the other device has said that it has the same one, finds it
// open: that is what became of the closed one, not another choice.
func TestDirectoryOpenedAgain(t *testing.T) {
	cfg := Config{SyncPermissions: true}
	for _, c := range []struct {
		name   string
		shared bool // both have exchanged the directory before
		known  bool // it was scanned open before it was closed
		closed fs.FileMode
	}{
		{"already shared", true, true, 0o700},
		{"never exchanged", false, false, 0o700},
		{"never exchanged, scanned open", false, true, 0o700},
		{"never exchanged, hard to read", false, false, 0o300},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, cfg), newNode(t, "b", clock, cfg)
			a.write("docs/a.txt", "a")
			a.fs.Chmod("docs", 0o755)
			if c.shared {
				syncAll(t, a, b)
			} else {
				b.write("docs/b.txt", "b")
				b.fs.Chmod("docs", 0o755)
			}
			if c.known {
				a.scan()
			}
			clock.tick()
			a.fs.Chmod("docs", c.closed)
			a.scan()
			send(t, a, b)
			clock.tick()
			a.fs.Chmod("docs", 0o755)
			a.scan()
			b.scan()
			b.pull(newSource(a))
			syncAll(t, a, b)
			assertSame(t, a, b)
			if a.mode("docs") != 0o755 || b.mode("docs") != 0o755 {
				t.Errorf("permissions %v and %v", a.mode("docs"), b.mode("docs"))
			}
		})
	}
}

// TestClosedDirectoryWithAnOlderVersion: up to 0.14.4 a device settles by the
// date, and may open what this one keeps closed, both under the same version.
// The choice made here gets a later version, which the other device takes.
func TestClosedDirectoryWithAnOlderVersion(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	cfg := Config{SyncPermissions: true}
	a, old := newNode(t, "a", clock, cfg), newNode(t, "old", clock, cfg)
	var settled *pb.Vector
	for n, perm := range map[*tnode]fs.FileMode{a: 0o700, old: 0o755} {
		n.write("private/1.txt", "one")
		n.fs.Chmod("private", perm)
		n.scan()
		fi, err := n.db.Local("private")
		if err != nil {
			t.Fatal(err)
		}
		settled = index.Merge(settled, fi.Version)
	}
	for _, n := range []*tnode{a, old} {
		fi, err := n.db.Local("private")
		if err != nil {
			t.Fatal(err)
		}
		fi.Version = settled
		if err := n.db.Update(func(tx *index.Tx) error { return tx.PutLocal(fi) }); err != nil {
			t.Fatal(err)
		}
	}
	send(t, old, a)
	a.pull(newSource(old))
	fi, err := a.db.Local("private")
	if err != nil || index.Compare(fi.Version, settled) != index.Greater {
		t.Fatalf("settled under %v, which the other device already has (%v)", fi.GetVersion(), err)
	}
	send(t, a, old)
	old.pull(newSource(a))
	if a.mode("private") != 0o700 || old.mode("private") != 0o700 {
		t.Errorf("permissions %v and %v", a.mode("private"), old.mode("private"))
	}
}

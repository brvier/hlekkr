package engine

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// settled fails unless the nodes hold the same tree, without an error nor
// anything left to do.
func settled(t *testing.T, nodes ...*tnode) {
	t.Helper()
	for _, n := range nodes {
		assertSame(t, nodes[0], n)
		st, err := n.f.Status()
		if err != nil || len(st.Errors) != 0 || st.NeedFiles+st.NeedDeletions != 0 {
			t.Fatalf("%s: errors %v, %d needed, %v", n.fs.Root(), st.Errors, st.NeedFiles+st.NeedDeletions, err)
		}
	}
}

// TestDirectoryAgainstFile: a name that one device gives to a directory and
// another to a file or a link stays with the directory, whatever the dates:
// what it holds cannot be put aside. The other one is a conflict copy, and
// what comes later in the directory arrives.
func TestDirectoryAgainstFile(t *testing.T) {
	for _, newest := range []string{"directory", "other"} {
		for _, kind := range []string{"file", "link"} {
			t.Run(kind+", newest: "+newest, func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				other, want := func() { a.write("x", "a file") }, "a file"
				if kind == "link" {
					other, want = func() { clock.tick(); a.fs.Symlink("target", "x") }, "-> target"
				}
				if newest == "directory" {
					other()
				}
				b.write("x/y.txt", "in the directory")
				if newest == "other" {
					other()
				}
				syncAll(t, a, b)
				settled(t, a, b)
				tree := liveTree(a)
				copies := conflictCopies(a)
				if len(copies) != 1 || tree[copies[0]] != want || tree["x/y.txt"] != "in the directory" {
					t.Fatalf("a: %v", tree)
				}
				if origin, _ := ConflictOrigin(copies[0]); origin != "x" {
					t.Fatalf("%s is a copy of %q", copies[0], origin)
				}
				b.write("x/z.txt", "later")
				a.write("x/a.txt", "later")
				syncAll(t, a, b)
				settled(t, a, b)
				if a.read("x/z.txt") != "later" || b.read("x/a.txt") != "later" {
					t.Fatalf("a: %v", liveTree(a))
				}
			})
		}
	}
}

// TestDirectoryReplacedWhileInUse: a device makes a file of a directory
// where another one has just added or changed something. The directory stays
// for that, without what was deleted in it, and the file is a conflict copy.
func TestDirectoryReplacedWhileInUse(t *testing.T) {
	cases := []struct {
		name string
		use  func(b *tnode)
		left map[string]string
	}{
		{"new file", func(b *tnode) { b.write("x/new.txt", "new") }, map[string]string{"x/new.txt": "new"}},
		{"changed file", func(b *tnode) { b.write("x/old.txt", "changed") }, map[string]string{"x/old.txt": "changed"}},
		{"new directory", func(b *tnode) { b.fs.Mkdir("x/empty", 0o755) }, map[string]string{"x/empty": "<dir>"}},
		{"new file below", func(b *tnode) { b.write("x/sub/new.txt", "new") }, map[string]string{"x/sub": "<dir>", "x/sub/new.txt": "new"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			d := newNode(t, "d", clock, Config{})
			a.write("x/old.txt", "old")
			a.write("x/sub/deep.txt", "deep")
			syncAll(t, a, b, d)
			a.fs.RemoveAll("x")
			a.write("x", "now a file")
			a.scan()
			c.use(b)
			syncAll(t, a, b, d)
			settled(t, a, b, d)
			tree := liveTree(a)
			copies := conflictCopies(a)
			if len(copies) != 1 || tree[copies[0]] != "now a file" || tree["x"] != "<dir>" {
				t.Fatalf("a: %v", tree)
			}
			if len(tree) != 2+len(c.left) {
				t.Fatalf("a: %v, want x, its copy and %v", tree, c.left)
			}
			for name, content := range c.left {
				if tree[name] != content {
					t.Fatalf("a: %v, want %v", tree, c.left)
				}
			}
		})
	}
}

// TestDirectoryKeptOnTwoSides: four devices in a row, each one only connected to
// the next. Those in the middle have a directory replaced or deleted, those at
// both ends keep it for what they have just put in it, at the same time. The
// directory comes back for everybody: a side that keeps it has seen what took its
// place, and says that it comes after that.
func TestDirectoryKeptOnTwoSides(t *testing.T) {
	for _, now := range []string{"a file", "a link", "deleted"} {
		t.Run(now, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			var row []*tnode
			for _, name := range []string{"a", "b", "c", "d"} {
				row = append(row, newNode(t, name, clock, Config{}))
			}
			a, b, c, d := row[0], row[1], row[2], row[3]
			twins(t, clock, map[string]string{"x/1.txt": "one", "x/2.txt": "two", "y.txt": "y"}, row...)
			clock.tick()
			b.fs.RemoveAll("x")
			switch now {
			case "a file":
				b.write("x", "now a file")
			case "a link":
				b.fs.Symlink("target", "x")
			}
			syncAll(t, b, c)
			a.write("x/a.txt", "from a")
			d.write("x/d.txt", "from d")
			busy := true
			for round := 0; busy; round++ {
				if round == 12 {
					t.Fatalf("still going round: a %v, b %v", liveTree(a), liveTree(b))
				}
				for _, n := range row {
					n.scan()
				}
				for i := range row[1:] {
					send(t, row[i], row[i+1])
					send(t, row[i+1], row[i])
				}
				busy = false
				for i, n := range row {
					src := newSource(row[max(i-1, 0):min(i+2, len(row))]...)
					st := n.pull(src)
					busy = busy || st.Applied+st.Deferred+st.Failed > 0
				}
			}
			settled(t, row...)
			tree := liveTree(a)
			if tree["x"] != "<dir>" || tree["x/a.txt"] != "from a" || tree["x/d.txt"] != "from d" {
				t.Errorf("what was put in the directory is not there: %v", tree)
			}
			if copies := conflictCopies(a); len(copies) != map[string]int{"a file": 1, "a link": 1}[now] {
				t.Errorf("copies of what took its place: %v", copies)
			}
		})
	}
}

// TestDirectoryWhoseDeletionsAreOnTheirWay: the entry of the file that
// replaces a directory comes before those of what was deleted in it. The
// device that has the file still announces them: they are waited for, and
// the file then takes its place.
func TestDirectoryWhoseDeletionsAreOnTheirWay(t *testing.T) {
	for _, twin := range []bool{false, true} { // the folder was already on both sides
		t.Run(fmt.Sprintf("twin=%v", twin), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			all := Config{MassDeleteRatio: 2} // everything may go
			a, b := newNode(t, "a", clock, all), newNode(t, "b", clock, all)
			files := map[string]string{"x/1.txt": "one", "x/2.txt": "two", "x/sub/3.txt": "three"}
			if twin {
				twins(t, clock, files, a, b)
				send(t, a, b)
			} else {
				for name, content := range files {
					a.write(name, content)
				}
				syncAll(t, a, b)
			}
			_, seq, err := b.db.RemoteState(a.id)
			if err != nil {
				t.Fatal(err)
			}
			a.fs.RemoveAll("x")
			a.write("x", "now a file")
			a.scan()
			changes, err := a.db.LocalSince(seq, 100)
			if err != nil || len(changes) != 5 || changes[0].Name != "x" {
				t.Fatalf("changes: %v, %v", changes, err)
			}
			for i := range changes {
				if _, err := b.f.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), nil, changes[i:i+1])); err != nil {
					t.Fatal(err)
				}
				b.pull(newSource(a))
				if b.scan(); len(conflictCopies(b)) != 0 {
					t.Fatalf("after %d changes: %v", i+1, liveTree(b))
				}
			}
			syncAll(t, a, b)
			settled(t, a, b)
			if tree := liveTree(b); len(tree) != 1 || tree["x"] != "now a file" {
				t.Fatalf("b: %v", tree)
			}
		})
	}
}

// TestDirectoryGoneAsANodeTells: the same, when the device that replaced or
// deleted the directory is gone and only an untrusted node remembers. The
// node also has what was added to the directory: it holds entries, not a
// tree, and will never say that they are gone with it.
func TestDirectoryGoneAsANodeTells(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaced=%v", replaced), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			lost, b := newNode(t, "lost", clock, Config{}), newNode(t, "b", clock, Config{})
			lost.write("x/old.txt", "old")
			syncAll(t, lost, b)
			lost.fs.RemoveAll("x")
			if replaced {
				lost.write("x", "now a file")
			}
			clock.tick()
			lost.scan()
			b.write("x/new.txt", "new")
			b.scan()

			node := identity.ComputeID([]byte("node"), nil)
			var held []*pb.FileInfo
			for _, n := range []*tnode{b, lost} {
				err := n.db.LocalAll(func(fi *pb.FileInfo) error {
					if n == lost || fi.Name == "x/new.txt" {
						fi.Sequence = uint64(len(held) + 1)
						held = append(held, fi)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			sendSealed(t, node, held, b)
			src := newSource()
			src.nodes[node] = lost // what the node holds of it
			for range 3 {
				b.pull(src)
				b.scan()
			}
			settled(t, b)
			want := map[string]string{"x": "<dir>", "x/new.txt": "new"}
			if replaced {
				copies := conflictCopies(b)
				if len(copies) != 1 {
					t.Fatalf("b: %v", liveTree(b))
				}
				want[copies[0]] = "now a file"
			}
			if tree := liveTree(b); fmt.Sprint(tree) != fmt.Sprint(want) {
				t.Fatalf("b: %v, want %v", tree, want)
			}
		})
	}
}

// TestDeletedBelowWhatIsNoDirectory: two devices delete the same file, and
// one of them puts a file or a link in the place of its directory. The
// deletion of the other one has nothing left to do there.
func TestDeletedBelowWhatIsNoDirectory(t *testing.T) {
	for _, disk := range []string{"real", "case-insensitive"} {
		for _, kind := range []string{"file", "link"} {
			t.Run(disk+" disk, "+kind, func(t *testing.T) {
				var a *tnode
				if disk == "real" {
					a, _ = onDisk(t, "a", Config{})
				} else {
					a = newNode(t, "a", &testClock{t: time.Now()}, Config{})
					a.fs.FoldCase()
				}
				b := newNode(t, "b", a.clock, Config{})
				b.write("dir/sub/file.txt", "content")
				b.scan()
				send(t, b, a)
				a.pull(newSource(b))
				b.fs.RemoveAll("dir/sub")
				b.scan()

				fs := a.f.fs
				err := fs.RemoveAll("dir")
				if err == nil && kind == "link" {
					err = fs.Symlink("elsewhere", "dir")
				} else if err == nil {
					var w fsys.File
					if w, err = fs.OpenFile("dir", os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
						err = w.Close()
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				a.scan()
				send(t, b, a)
				a.pull(newSource(b))
				st, err := a.f.Status()
				if err != nil || len(st.Errors) != 0 || st.NeedFiles+st.NeedDeletions != 0 {
					t.Fatalf("errors %v, %d needed, %v", st.Errors, st.NeedFiles+st.NeedDeletions, err)
				}
				if e, err := fs.Lstat("dir"); err != nil || e.IsDir() {
					t.Fatalf("what the user put there is gone: %v, %v", e, err)
				}
			})
		}
	}
}

// TestReceiveOnlyDirectoryInUse: a receive-only device adds nothing to the
// folder: the directory that holds its own file stays, and says why.
func TestReceiveOnlyDirectoryInUse(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, r := newNode(t, "a", clock, Config{}), newNode(t, "r", clock, Config{Type: ReceiveOnly})
	a.write("x/old.txt", "old")
	syncAll(t, a, r)
	r.write("x/mine.txt", "written on r")
	a.fs.RemoveAll("x")
	a.write("x", "now a file")
	for range 5 {
		a.scan()
		r.scan()
		send(t, a, r)
		send(t, r, a)
		r.pull(newSource(a))
		a.pull(newSource(r))
	}
	if tree := liveTree(r); tree["x/mine.txt"] != "written on r" || len(tree) != 2 {
		t.Fatalf("r: %v", tree)
	}
	if errs := r.fileErrors(); len(errs) != 1 || errs[0].Name != "x" || !strings.Contains(errs[0].Message, "mine.txt") {
		t.Fatalf("r: errors %v", errs)
	}
	if tree := liveTree(a); len(tree) != 1 || tree["x"] != "now a file" {
		t.Fatalf("a: %v", tree)
	}
	r.fs.Remove("x/mine.txt")
	for range 2 {
		r.scan()
		r.pull(newSource(a))
	}
	settled(t, a, r)
}

// TestReceiveOnlyDirectoryDeletedElsewhere: a directory the others delete
// stays on a receive-only device for what only that device has in it, as a
// change of its own: no error, nothing left to do, and nothing said to the
// others.
func TestReceiveOnlyDirectoryDeletedElsewhere(t *testing.T) {
	cases := []struct {
		name    string
		before  func(r *tnode) // while the folder still sends
		use     func(r *tnode)
		changes int // that r counts: the two directories, and what it has there
		left    int // once all of it is removed there
	}{
		{"new file", nil, func(r *tnode) { r.write("x/sub/mine.txt", "written on r") }, 3, 0},
		{"changed file", nil, func(r *tnode) { r.write("x/sub/old.txt", "written on r") }, 3, 0},
		{"new directory", nil, func(r *tnode) { r.fs.Mkdir("x/sub/mine", 0o755) }, 3, 0},
		// Announced before, it is no change of the folder, its deletion is.
		{"file nobody received", func(r *tnode) { r.write("x/sub/mine.txt", "written on r") }, func(r *tnode) {}, 2, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			alone := Config{MassDeleteRatio: 2} // the only file may go
			a, r := newNode(t, "a", clock, alone), newNode(t, "r", clock, alone)
			a.write("x/sub/old.txt", "old")
			syncAll(t, a, r)
			if c.before != nil {
				c.before(r)
				r.scan()
			}
			r.reopen(ReceiveOnly)
			c.use(r)
			a.fs.RemoveAll("x")
			clock.tick()
			exchange := func() {
				for range 3 {
					a.scan()
					r.scan()
					send(t, a, r)
					send(t, r, a)
					r.pull(newSource(a))
				}
			}
			exchange()
			if errs := r.fileErrors(); len(errs) != 0 {
				t.Fatalf("r: errors %v", errs)
			}
			for _, e := range r.events {
				if e.Type == EventFileError {
					t.Fatalf("r told an error meanwhile: %+v", e)
				}
			}
			if needs, err := r.db.Needs(); err != nil || len(needs) != 0 {
				t.Fatalf("r still needs %v (%v)", needs, err)
			}
			tree := liveTree(r)
			if len(tree) != 3 || tree["x"] != "<dir>" || tree["x/sub"] != "<dir>" || tree["x/sub/old.txt"] != "" {
				t.Fatalf("r: %v", tree)
			}
			if n := r.localChanges(); n != c.changes {
				t.Fatalf("%d local changes on r, want %d", n, c.changes)
			}
			if st := r.scan(); st.Changed+st.Deleted != 0 {
				t.Fatalf("scan once settled: %+v", st)
			}
			for _, name := range []string{"x", "x/sub"} {
				if fi, _ := r.db.Local(name); !fi.Invalid {
					t.Fatalf("r tells the others of %v", fi)
				}
			}

			// Made again elsewhere, it is theirs again.
			a.write("x/sub/again.txt", "again")
			exchange()
			for _, name := range []string{"x", "x/sub"} {
				if fi, _ := r.db.Local(name); fi.Invalid || !r.exists("x/sub/again.txt") {
					t.Fatalf("r: %v, %v", fi, liveTree(r))
				}
			}
			a.fs.RemoveAll("x")
			clock.tick()
			exchange()
			// Empty and removed here too, it is as the others have it.
			r.fs.UserDo(func() error { return r.fs.RemoveAll("x") })
			exchange()
			settled(t, a, r)
			if n := r.localChanges(); n != c.left {
				t.Fatalf("%d local changes left on r, want %d", n, c.left)
			}
		})
	}
}

// TestWinsDirectory: a live directory beats a file or a link on every
// device, a deleted one does not.
func TestWinsDirectory(t *testing.T) {
	at := func(typ pb.FileType, date int64, deleted bool) *pb.FileInfo {
		return &pb.FileInfo{Name: "x", Type: typ, ModifiedNs: date, Deleted: deleted, ModifiedBy: 1}
	}
	dir, file, link := at(pb.FileType_DIRECTORY, 1, false), at(pb.FileType_FILE, 2, false), at(pb.FileType_SYMLINK, 3, false)
	gone := at(pb.FileType_DIRECTORY, 4, true)
	order := []*pb.FileInfo{dir, link, file, gone}
	for i, x := range order {
		for j, y := range order {
			if i != j && wins(x, y) != (i < j) {
				t.Errorf("wins(%v, %v) = %v", x, y, wins(x, y))
			}
		}
	}
	if slices.ContainsFunc(order, func(x *pb.FileInfo) bool { return wins(x, x) }) {
		t.Error("an entry wins over itself")
	}
}

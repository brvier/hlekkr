package engine

import (
	"cmp"
	"fmt"
	"io/fs"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// reopen restarts n with its folder of another type.
func (n *tnode) reopen(typ FolderType) {
	n.t.Helper()
	n.db.Close()
	n.cfg.Type = typ
	n.open()
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
}

func conflictEvents(nodes ...*tnode) int {
	count := 0
	for _, n := range nodes {
		for _, e := range n.events {
			if e.Type == EventConflict {
				count++
			}
		}
	}
	return count
}

func (n *tnode) localChanges() int {
	n.t.Helper()
	return n.status().ReceiveOnlyChanges
}

// through exchanges what a and b have by way of hub only.
func through(t *testing.T, hub, a, b *tnode) {
	t.Helper()
	src := newSource(a, b, hub)
	for range 8 {
		for _, n := range []*tnode{a, b} {
			n.scan()
			send(t, n, hub)
		}
		hub.pull(src)
		hub.scan()
		for _, n := range []*tnode{a, b} {
			send(t, hub, n)
			n.pull(src)
		}
	}
}

// TestReceiveOnlyLeavesConflictsToTheOthers: two devices that only meet
// through a receive-only one change the same file. They resolve the conflict
// themselves and both keep both versions: were it resolved in between, the
// copy of the losing one would stay on the device that sends nothing.
func TestReceiveOnlyLeavesConflictsToTheOthers(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	r := newNode(t, "r", clock, Config{Type: ReceiveOnly})
	a.write("doc.txt", "base")
	syncAll(t, a, b, r)
	a.write("doc.txt", "edit of a")
	a.scan()
	b.write("doc.txt", "edit of b, newer")
	b.scan()
	send(t, a, r)
	send(t, b, r)
	r.pull(newSource(a, b))
	if got := liveTree(r); len(got) != 1 || got["doc.txt"] != "edit of b, newer" {
		t.Fatalf("r before the others have resolved the conflict: %v", got)
	}
	through(t, r, a, b)
	for _, n := range []*tnode{a, b, r} {
		copies := conflictCopies(n)
		if len(copies) != 1 || n.read("doc.txt") != "edit of b, newer" || n.read(copies[0]) != "edit of a" {
			t.Fatalf("%s: %v", n.fs.Root(), liveTree(n))
		}
	}
	if conflictEvents(a, b) == 0 {
		t.Fatal("no conflict reported by the devices that made it")
	}
	if n := r.localChanges(); n != 0 {
		t.Fatalf("%d local changes on r", n)
	}
}

// TestReceiveOnlyKeepsTheVersionItHolds: a receive-only device has the edit of
// a device that then goes away, and meets another one that changed the same
// file without knowing. Nobody else may have that edit, and nobody is there to
// resolve the conflict: it stays beside the newer one. If its author comes
// back, the copy is the one he makes for everybody.
func TestReceiveOnlyKeepsTheVersionItHolds(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	r := newNode(t, "r", clock, Config{Type: ReceiveOnly})
	a.write("doc.txt", "base")
	syncAll(t, a, b, r)
	for _, n := range []*tnode{a, b} {
		n.write("doc.txt", "edit of "+n.fs.Root())
		n.scan()
		send(t, n, r)
		r.pull(newSource(n))
		r.scan()
	}
	kept := conflictCopies(r)
	if len(kept) != 1 || r.read(kept[0]) != "edit of mem:a" || r.read("doc.txt") != "edit of mem:b" {
		t.Fatalf("r: %v", liveTree(r))
	}
	if r.localChanges() != 1 || conflictEvents(r) != 1 {
		t.Fatalf("%d local changes, %d conflicts told", r.localChanges(), conflictEvents(r))
	}
	syncAll(t, a, b, r)
	for _, n := range []*tnode{a, b, r} {
		tree := liveTree(n)
		if len(tree) != 2 || tree["doc.txt"] != "edit of mem:b" || tree[kept[0]] != "edit of mem:a" {
			t.Fatalf("%s: %v", n.fs.Root(), tree)
		}
	}
	if n := r.localChanges(); n != 0 {
		t.Fatalf("%d local changes once everybody has the copy", n)
	}
}

// TestReceiveOnlyChangeNeverLeaves: what is written on a receive-only device
// stays there, whatever the others do to the file meanwhile, and hides none
// of their versions.
func TestReceiveOnlyChangeNeverLeaves(t *testing.T) {
	for _, late := range []bool{false, true} { // written after b's version, before it
		t.Run(fmt.Sprintf("late=%v", late), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			r := newNode(t, "r", clock, Config{Type: ReceiveOnly})
			a.write("doc.txt", "base")
			syncAll(t, a, b, r)
			if late {
				b.write("doc.txt", "edit of b")
				b.scan()
			}
			a.write("doc.txt", "edit of a")
			a.scan()
			send(t, a, r)
			r.pull(newSource(a))
			r.write("doc.txt", "written on r")
			r.scan()
			if !late {
				b.write("doc.txt", "edit of b")
				b.scan()
			}
			through(t, r, a, b)
			syncAll(t, a, b, r)
			for _, n := range []*tnode{a, b} {
				got := liveTree(n)
				copies := conflictCopies(n)
				if len(got) != 2 || len(copies) != 1 || has(n, "written on r") {
					t.Fatalf("%s: %v, trash %v", n.fs.Root(), got, trashContents(n))
				}
				if both := []string{n.read("doc.txt"), n.read(copies[0])}; !slices.Contains(both, "edit of a") || !slices.Contains(both, "edit of b") {
					t.Fatalf("%s: %v", n.fs.Root(), got)
				}
			}
			tree := liveTree(r)
			if len(tree) != 3 || r.read("doc.txt") != a.read("doc.txt") {
				t.Fatalf("r: %v", tree)
			}
			var own string
			for name, content := range tree {
				if content == "written on r" {
					own = name
				}
			}
			if origin, _ := ConflictOrigin(own); origin != "doc.txt" {
				t.Fatalf("r: its own work is not kept as a conflict copy: %v", tree)
			}
			if n := r.localChanges(); n != 1 {
				t.Fatalf("%d local changes on r, want its copy alone", n)
			}
		})
	}
}

// TestReceiveOnlyWorkIsKept: a file changed or made on a receive-only device
// that the others then change, make or delete is kept beside theirs, which has
// the permissions they give it, with an event; a file whose date or permissions
// alone changed is not.
func TestReceiveOnlyWorkIsKept(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{SyncPermissions: true})
	r := newNode(t, "r", clock, Config{Type: ReceiveOnly, SyncPermissions: true})
	for _, name := range []string{"changed", "deleted", "touched", "touched then deleted", "mode"} {
		a.write(name, "v1 of "+name)
	}
	syncAll(t, a, r)
	r.write("changed", "changed on r")
	r.write("deleted", "deleted by a, changed on r")
	r.write("made", "made on r")
	clock.tick()
	r.fs.Chtimes("touched", clock.now())
	r.fs.Chtimes("touched then deleted", clock.now())
	r.fs.Chmod("mode", 0o755)
	r.scan()
	a.write("changed", "v2")
	a.chmod("changed", 0o600)
	a.write("made", "made by a")
	a.write("touched", "v2 of touched")
	a.write("mode", "v2 of mode")
	a.fs.Remove("deleted")
	a.fs.Remove("touched then deleted")
	syncAll(t, a, r)

	want := liveTree(a)
	got := liveTree(r)
	var kept []string
	for name, content := range got {
		if want[name] != content {
			kept = append(kept, content)
		} else if a.mode(name) != r.mode(name) {
			t.Errorf("%s is %v on r, not %v", name, r.mode(name), a.mode(name))
		}
	}
	slices.Sort(kept)
	if own := []string{"changed on r", "deleted by a, changed on r", "made on r"}; !slices.Equal(kept, own) || len(got) != len(want)+len(own) {
		t.Fatalf("r: %v, want that of a and %q", got, own)
	}
	if n := conflictEvents(r); n != 3 {
		t.Fatalf("%d conflict events on r", n)
	}
	if n := r.localChanges(); n != 3 {
		t.Fatalf("%d local changes on r", n)
	}
	for name := range got {
		if origin, isCopy := ConflictOrigin(name); isCopy {
			if info, err := r.f.Conflict(name); err != nil || info.Author != r.id.Short() {
				t.Fatalf("copy of %s: by %s, %v, want %s", origin, info.Author, err, r.id.Short())
			}
		}
	}
}

// TestNoConflictWithoutACopy: the user removes a file changed there, or a
// file in conflict, just before what the others have replaces it. Nothing is
// left to keep beside it, and no copy is told of.
func TestNoConflictWithoutACopy(t *testing.T) {
	for _, typ := range []FolderType{ReceiveOnly, SendReceive} {
		t.Run(typ.String(), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, r := newNode(t, "a", clock, Config{}), newNode(t, "r", clock, Config{Type: typ})
			a.write("doc.txt", "base")
			syncAll(t, a, r)
			r.write("doc.txt", "written on r")
			r.scan()
			if typ == ReceiveOnly {
				a.fs.Remove("doc.txt")
			} else {
				a.write("doc.txt", "edit of a, newer")
			}
			clock.tick()
			a.scan()
			send(t, a, r)
			// Not scanned yet: the index still says what was there.
			if typ == ReceiveOnly {
				r.fs.UserDo(func() error { return r.fs.Remove("doc.txt") })
			} else {
				r.fs.WriteFile("doc.txt", []byte("edit of a, newer"), clock.now())
			}
			r.pull(newSource(a))
			if n := conflictEvents(r); n != 0 || len(conflictCopies(r)) != 0 {
				t.Fatalf("%d conflicts told of, copies %v", n, conflictCopies(r))
			}
			syncAll(t, a, r)
			assertSame(t, a, r)
		})
	}
}

// TestReceiveOnlyChangeUndone: a file put back as the others have it is no
// longer a local change, nor is one made and removed there; one still
// different is, but by its permissions alone.
func TestReceiveOnlyChangeUndone(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{SyncPermissions: true})
	r := newNode(t, "r", clock, Config{Type: ReceiveOnly, SyncPermissions: true})
	a.write("edited", "v1")
	a.write("removed", "v1")
	a.write("mode", "v1")
	syncAll(t, a, r)
	r.write("edited", "changed")
	r.write("made", "made")
	r.fs.Remove("removed")
	r.fs.Chmod("mode", 0o700)
	syncAll(t, a, r)
	if n := r.localChanges(); n != 3 {
		t.Fatalf("%d local changes, want 3", n)
	}

	r.write("edited", "v1")
	r.write("removed", "v1")
	r.fs.Remove("made")
	syncAll(t, a, r)
	if n := r.localChanges(); n != 0 {
		t.Fatalf("%d local changes once everything is as before", n)
	}
	st, _ := r.fs.Lstat("mode")
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("permissions set on r were taken back: %v", st.Mode())
	}
	assertSame(t, a, r)
	for _, name := range []string{"edited", "removed", "mode"} {
		la, _ := a.db.Local(name)
		lr, _ := r.db.Local(name)
		if lr.Invalid || !sameEntry(la, lr) {
			t.Fatalf("%s: a %v, r %v", name, la, lr)
		}
	}
	if len(conflictCopies(r)) != 0 {
		t.Fatalf("r: %v", liveTree(r))
	}
}

// theirs fails unless the files of r are what a has: under its version, with
// the permissions and the date that a gives them, and no change of r.
func (r *tnode) theirs(when string, a *tnode, names ...string) {
	r.t.Helper()
	if n := r.localChanges(); n != 0 {
		r.t.Errorf("%s: %d local changes", when, n)
	}
	for _, name := range names {
		la, lr := a.entry(name), r.entry(name)
		if lr.Invalid || !index.VectorEqual(la.Version, lr.Version) || !sameEntry(la, lr) {
			r.t.Errorf("%s: %s: a %v, r %v", when, name, la, lr)
		}
	}
}

// TestReceiveOnlyPermissions: the permissions that a file or a directory is
// given in a receive-only folder stay there, and are no change of it: the
// others go on counting on this device for that file. The next version brings
// its own. They only go out once the folder sends.
func TestReceiveOnlyPermissions(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{SyncPermissions: true})
	r := newNode(t, "r", clock, Config{Type: ReceiveOnly, SyncPermissions: true})
	photo := newNode(t, "phone", clock, Config{}) // says none
	a.write("photos/one.jpg", "one")
	a.write("notes.txt", "v1")
	photo.write("photos/two.jpg", "two")
	syncAll(t, a, photo, r)
	names := []string{"photos", "photos/one.jpg", "photos/two.jpg", "notes.txt"}
	r.theirs("at first", a, names...)

	seq := r.db.Sequence()
	given := map[string]fs.FileMode{"photos": 0o700, "photos/one.jpg": 0o600, "photos/two.jpg": 0o640, "notes.txt": 0o400}
	stay := func(when string) {
		t.Helper()
		for name, mode := range given {
			if got := r.mode(name); got != mode {
				t.Errorf("%s: %s is %v, not %v", when, name, got, mode)
			}
		}
	}
	for name, mode := range given {
		r.chmod(name, mode)
	}
	syncAll(t, a, photo, r)
	stay("once given")
	r.theirs("once given", a, names...)
	if now := r.db.Sequence(); now != seq {
		t.Errorf("%d entries changed", now-seq)
	}
	r.restart(func(*Config) {})
	syncAll(t, a, photo, r)
	stay("after a restart")
	r.theirs("after a restart", a, names...)

	a.write("notes.txt", "v2")
	syncAll(t, a, photo, r)
	given["notes.txt"] = a.mode("notes.txt")
	if got := r.read("notes.txt"); got != "v2" {
		t.Errorf("notes.txt holds %q", got)
	}
	stay("with a new version")
	r.theirs("with a new version", a, names...)

	r.reopen(SendReceive)
	syncAll(t, a, photo, r)
	stay("once the folder sends")
	for name, mode := range given {
		if got := a.mode(name); got != mode && name != "photos/two.jpg" {
			t.Errorf("once the folder sends, %s is %v on a, not %v", name, got, mode)
		}
	}
	noConflictCopy(t, a, photo, r)
}

// TestReceiveOnlyPutBack: what a receive-only folder holds of a file is what
// the others have again once its content is, whatever its date, which is put
// back, and its permissions, which stay.
func TestReceiveOnlyPutBack(t *testing.T) {
	for name, earlier := range map[string]bool{"changed by this version": false, "flagged by an earlier one": true} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a := newNode(t, "a", clock, Config{SyncPermissions: true})
			r := newNode(t, "r", clock, Config{Type: ReceiveOnly, SyncPermissions: true})
			files := []string{"content", "changed", "date", "mode", "date and mode"}
			for _, name := range files {
				a.write(name, "v1 of "+name)
			}
			a.mkdir("directory")
			names := append([]string{"directory"}, files...)
			syncAll(t, a, r)

			// settle has r follow a, and checks that it leaves the permissions.
			settle := func(changes int) {
				t.Helper()
				before := map[string]fs.FileMode{}
				for _, name := range names {
					before[name] = r.mode(name)
				}
				syncAll(t, a, r)
				if n := r.localChanges(); n != changes {
					t.Errorf("%d local changes, not %d", n, changes)
				}
				for name, mode := range before {
					if got := r.mode(name); got != mode {
						t.Errorf("%s was %v, and is %v", name, mode, got)
					}
				}
			}
			r.write("content", "changed on r")
			r.write("changed", "changed on r")
			for _, name := range []string{"date", "date and mode"} {
				clock.tick()
				r.fs.Chtimes(name, clock.now())
			}
			for _, name := range []string{"content", "mode", "date and mode", "directory"} {
				r.chmod(name, 0o700)
			}
			if earlier {
				// It records whatever differs as a change of the folder, and
				// never looks at it again.
				r.scan()
				var flagged []*pb.FileInfo
				for _, name := range names {
					fi := proto.Clone(r.entry(name)).(*pb.FileInfo)
					st, err := r.fs.Lstat(name)
					if err != nil {
						t.Fatal(err)
					}
					fi.Invalid, fi.Permissions, fi.ModifiedNs = true, permOf(st.Mode()), modified(st)
					flagged = append(flagged, fi)
				}
				if err := r.db.Update(func(tx *index.Tx) error {
					for _, fi := range flagged {
						if err := cmp.Or(tx.PutLocal(fi), tx.SetNeed(fi.Name, nil)); err != nil {
							return err
						}
					}
					return tx.SetMeta(settingsMeta, nil)
				}); err != nil {
					t.Fatal(err)
				}
				r.restart(func(*Config) {})
			}
			settle(2)
			r.write("content", "v1 of content")
			r.chmod("content", 0o600)
			settle(1)
			if got := r.read("changed"); got != "changed on r" {
				t.Errorf("what was changed there holds %q", got)
			}
			r.write("changed", "v1 of changed")
			settle(0)
			r.theirs("put back", a, names...)
			for _, name := range files {
				sa, _ := a.fs.Lstat(name)
				sr, _ := r.fs.Lstat(name)
				if !sa.ModTime().Equal(sr.ModTime()) {
					t.Errorf("%s has the date %v, not %v", name, sr.ModTime(), sa.ModTime())
				}
			}
			assertSame(t, a, r)
			noConflictCopy(t, a, r)
		})
	}
}

// TestFolderNoLongerReceiveOnly: once the folder sends, what was changed in
// it is sent; what was deleted in it comes back, in doubt.
func TestFolderNoLongerReceiveOnly(t *testing.T) {
	for _, typ := range []FolderType{SendReceive, SendOnly} {
		t.Run(typ.String(), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a := newNode(t, "a", clock, Config{SyncPermissions: true})
			r := newNode(t, "r", clock, Config{Type: ReceiveOnly, SyncPermissions: true})
			for _, name := range []string{"same", "edited", "mode", "removed", "edited then removed"} {
				a.write(name, "v1")
			}
			syncAll(t, a, r)
			r.write("edited", "edited on r")
			r.write("edited then removed", "edited on r")
			r.write("made/inside", "made on r")
			r.write("made then removed", "made on r")
			r.fs.Chmod("mode", 0o755)
			r.fs.Remove("removed")
			r.scan()
			if n := r.localChanges(); n != 6 { // the directory counts too, permissions do not
				t.Fatalf("%d local changes", n)
			}
			r.reopen(typ)
			r.fs.Remove("edited then removed")
			r.fs.Remove("made then removed")
			clock.tick()
			syncAll(t, a, r)

			if n := r.localChanges(); n != 0 {
				t.Fatalf("%d local changes left in a folder that sends", n)
			}
			if a.read("edited") != "edited on r" || a.read("made/inside") != "made on r" || a.exists("made then removed") {
				t.Fatalf("a: %v", liveTree(a))
			}
			if st, _ := a.fs.Lstat("mode"); st.Mode().Perm() != 0o755 {
				t.Fatalf("a: mode is %v", st.Mode())
			}
			// Never spread as deletions.
			if a.read("removed") != "v1" || a.read("edited then removed") != "v1" {
				t.Fatalf("a: %v", liveTree(a))
			}
			if typ == SendReceive {
				assertSame(t, a, r)
			}
			if st := r.scan(); st.Changed+st.Deleted != 0 {
				t.Fatalf("scan once settled: %+v", st)
			}
			noConflictCopy(t, a, r)
		})
	}
}

// TestFolderBecomesReceiveOnly: a change made while the folder was still
// sending, and that no other device has, is kept when theirs wins.
func TestFolderBecomesReceiveOnly(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, r := newNode(t, "a", clock, Config{}), newNode(t, "r", clock, Config{})
	a.write("doc.txt", "base")
	syncAll(t, a, r)
	r.write("doc.txt", "edit of r")
	r.scan()
	r.reopen(ReceiveOnly)
	a.write("doc.txt", "edit of a, newer")
	a.scan()
	send(t, a, r)
	r.pull(newSource(a))
	r.scan()
	copies := conflictCopies(r)
	if len(copies) != 1 || r.read("doc.txt") != "edit of a, newer" || r.read(copies[0]) != "edit of r" {
		t.Fatalf("r: %v", liveTree(r))
	}
}

// TestFoldersBecomeReceiveOnly: two devices change the same file, then their
// folders only receive. They agree on one version: neither goes on taking the
// one that the other has just given up.
func TestFoldersBecomeReceiveOnly(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("doc.txt", "base")
	syncAll(t, a, b)
	a.write("doc.txt", "edit of a")
	b.write("doc.txt", "edit of b, newer")
	for _, n := range []*tnode{a, b} {
		n.clock.tick()
		if err := n.fs.Mkdir("dir", 0o755); err != nil {
			t.Fatal(err)
		}
		n.scan()
		n.reopen(ReceiveOnly)
	}
	syncAll(t, a, b)
	copies := conflictCopies(a)
	if len(copies) != 1 || a.read(copies[0]) != "edit of a" || a.read("doc.txt") != "edit of b, newer" {
		t.Fatalf("a: %v", liveTree(a))
	}
	if tree := liveTree(b); len(tree) != 2 || tree["doc.txt"] != "edit of b, newer" {
		t.Fatalf("b: %v", tree)
	}
}

// sendSealed gives n what an untrusted node holds.
func sendSealed(t *testing.T, node identity.DeviceID, held []*pb.FileInfo, n *tnode) {
	t.Helper()
	var refs []index.SealedRef
	for _, fi := range held {
		refs = append(refs, index.SealedRef{Name: fi.Name, KeyID: []byte("key"), Version: fi.Version})
	}
	batch := index.NewBatch([]byte("index of the node"), nil, held)
	if _, err := n.f.ApplyRemoteSealed(node, batch, refs, nil); err != nil {
		t.Fatal(err)
	}
}

// TestReceiveOnlyFollowsAnUntrustedNode: a folder that only receives, and
// meets the others by way of an untrusted node, has a version it made while it
// still sent, too late: the node has another one, and keeps it. Nobody will
// ever settle that conflict: the folder follows the node, whichever version is
// the newest, and keeps its own beside.
func TestReceiveOnlyFollowsAnUntrustedNode(t *testing.T) {
	edit := func(n *tnode) { n.write("doc.txt", "edit of "+n.fs.Root()) }
	remove := func(n *tnode) {
		if err := n.fs.Remove("doc.txt"); err != nil {
			n.t.Fatal(err)
		}
		n.clock.tick()
	}
	for _, c := range []struct {
		name         string
		theirs, mine func(*tnode)
		doc, kept    string
	}{
		{"both edited", edit, edit, "edit of mem:a", "edit of mem:r"},
		{"deleted there", remove, edit, "", "edit of mem:r"},
		{"deleted here", edit, remove, "edit of mem:a", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			alone := Config{MassDeleteRatio: 2} // the only file may go
			a, r := newNode(t, "a", clock, alone), newNode(t, "r", clock, alone)
			node := identity.ComputeID([]byte("node"), nil)
			src := newSource()
			src.nodes[node] = a // what the node holds of it
			receive := func() {
				held, err := a.db.LocalSince(0, 10)
				if err != nil {
					t.Fatal(err)
				}
				sendSealed(t, node, held, r)
				r.pull(src)
				r.scan()
			}
			a.write("doc.txt", "base")
			a.scan()
			receive()
			c.theirs(a)
			a.scan()
			c.mine(r)
			r.scan()
			r.reopen(ReceiveOnly)
			receive()
			want := map[string]string{}
			if c.doc != "" {
				want["doc.txt"] = c.doc
			}
			if copies := conflictCopies(r); c.kept != "" {
				if len(copies) != 1 || r.localChanges() != 1 || conflictEvents(r) != 1 {
					t.Fatalf("r: %v, %d local changes, %d conflicts told", liveTree(r), r.localChanges(), conflictEvents(r))
				}
				want[copies[0]] = c.kept
			}
			if tree := liveTree(r); fmt.Sprint(tree) != fmt.Sprint(want) {
				t.Fatalf("r: %v, want %v", tree, want)
			}
			if st := r.pull(src); st != (PullStats{}) {
				t.Fatalf("not settled: %+v", st)
			}
		})
	}
}
